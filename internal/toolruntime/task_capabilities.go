package toolruntime

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"

	"github.com/tim5wang/godex/internal/contracts/protocol"
)

const taskCapabilitiesTool = "task_capabilities"

// TaskCapabilitySummary is safe to retain in a turn record. The active
// selections and their execution authority live only in TaskCapabilities.
type TaskCapabilitySummary struct {
	Resource      string   `json:"resource"`
	PolicyVersion string   `json:"policy_version"`
	Authorization string   `json:"authorization"`
	CallLimit     int      `json:"call_limit"`
	CallsStarted  int      `json:"calls_started"`
	Selected      []string `json:"selected,omitempty"`
	Active        []string `json:"active,omitempty"`
	State         string   `json:"state"`
}

func (s TaskCapabilitySummary) Clone() TaskCapabilitySummary {
	s.Selected = slices.Clone(s.Selected)
	s.Active = slices.Clone(s.Active)
	return s
}

type taskSelection struct {
	generation uint64
	projected  bool
}

// TaskCapabilities holds host-supplied actions for one run. An action cannot
// be acquired through the ordinary session catalog or bundle operations.
type TaskCapabilities struct {
	actions   map[string]Tool
	names     []string
	authorize func(context.Context, string) bool
	control   Tool

	mu         sync.Mutex
	summary    TaskCapabilitySummary
	selected   map[string]taskSelection
	generation uint64
}

func NewTaskCapabilities(resource, policyVersion, authorization string, limit int, authorize func(context.Context, string) bool, actions ...Tool) *TaskCapabilities {
	scope := &TaskCapabilities{
		actions: make(map[string]Tool), selected: make(map[string]taskSelection), authorize: authorize,
		summary: TaskCapabilitySummary{Resource: resource, PolicyVersion: policyVersion, Authorization: authorization, CallLimit: limit, State: "open"},
	}
	for _, tool := range actions {
		if tool.Name() != taskCapabilitiesTool {
			scope.actions[tool.Name()] = tool
		}
	}
	for name := range scope.actions {
		scope.names = append(scope.names, name)
	}
	sort.Strings(scope.names)
	scope.control = scope.controlTool()
	return scope
}

type taskCapabilityBinding struct {
	handler *ToolHandler
	scope   *TaskCapabilities
}

type taskCapabilityKey struct{}

func (h *ToolHandler) WithTaskCapabilities(ctx context.Context, scope *TaskCapabilities) context.Context {
	return context.WithValue(ctx, taskCapabilityKey{}, taskCapabilityBinding{handler: h, scope: scope})
}

func (h *ToolHandler) taskCapabilities(ctx context.Context) *TaskCapabilities {
	binding, _ := ctx.Value(taskCapabilityKey{}).(taskCapabilityBinding)
	if binding.handler != h {
		return nil
	}
	return binding.scope
}

func (h *ToolHandler) prepareTaskResult(ctx context.Context, scope *TaskCapabilities, tool Tool, args map[string]any, requireReadOnly bool) (func(context.Context) (ToolResult, error), error) {
	name := tool.Name()
	h.mu.RLock()
	collision := h.tools[name] != nil
	before := slices.Clone(h.before)
	after := slices.Clone(h.after)
	h.mu.RUnlock()
	if collision {
		return nil, fmt.Errorf("task capability %q conflicts with a registered tool", name)
	}
	if requireReadOnly && !tool.Spec().ParallelReadOnly {
		return nil, fmt.Errorf("tool %q is not declared safe for parallel reads", name)
	}
	generation, err := scope.acquire(ctx, name, 0, false)
	if err != nil {
		return nil, err
	}
	execute, prepareErr := prepareRegisteredTool(ctx, tool, args, before, after)
	if execute == nil {
		return nil, prepareErr
	}
	return func(runCtx context.Context) (ToolResult, error) {
		if h.taskCapabilities(runCtx) != scope {
			return ToolResult{}, fmt.Errorf("task capability %q belongs to another run", name)
		}
		if _, err := scope.acquire(runCtx, name, generation, prepareErr == nil); err != nil {
			return ToolResult{}, err
		}
		return execute(runCtx)
	}, prepareErr
}

func (s *TaskCapabilities) Snapshot() TaskCapabilitySummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *TaskCapabilities) snapshotLocked() TaskCapabilitySummary {
	summary := s.summary.Clone()
	if summary.CallsStarted < summary.CallLimit {
		for _, name := range s.names {
			if s.selected[name].projected {
				summary.Active = append(summary.Active, name)
			}
		}
	}
	return summary
}

// Revoke closes the scope for the remainder of the run. A tool invocation
// that already acquired execution can finish under its own cancellation rules.
func (s *TaskCapabilities) Revoke() { s.close("revoked") }

func (s *TaskCapabilities) Release() { s.close("released") }

func (s *TaskCapabilities) close(state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.summary.State == "open" {
		s.summary.State = state
		clear(s.selected)
	}
}

func (s *TaskCapabilities) tool(name string) Tool {
	if name == taskCapabilitiesTool {
		return s.control
	}
	return s.actions[name]
}

func (s *TaskCapabilities) projectedSchemas(ctx context.Context) []protocol.ToolSchema {
	if !s.authorize(ctx, taskCapabilitiesTool) {
		return nil
	}
	s.mu.Lock()
	if s.summary.State != "open" {
		s.mu.Unlock()
		return nil
	}
	selection := maps.Clone(s.selected)
	s.mu.Unlock()

	allowed := make(map[string]bool, len(selection))
	for name := range selection {
		allowed[name] = s.authorize(ctx, name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.summary.State != "open" {
		return nil
	}
	schemas := []protocol.ToolSchema{s.control.Spec().ToolSchema()}
	if s.summary.CallsStarted >= s.summary.CallLimit {
		return schemas
	}
	for _, name := range s.names {
		if selected, ok := s.selected[name]; ok {
			selected.projected = allowed[name] && selected.generation == selection[name].generation
			s.selected[name] = selected
			if selected.projected {
				schemas = append(schemas, s.actions[name].Spec().ToolSchema())
			}
		}
	}
	return schemas
}

func (s *TaskCapabilities) acquire(ctx context.Context, name string, generation uint64, start bool) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if !s.authorize(ctx, name) {
		return 0, fmt.Errorf("task capability %q is unavailable in this turn", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.summary.State != "open" {
		return 0, fmt.Errorf("task capabilities are %s", s.summary.State)
	}
	if name == taskCapabilitiesTool {
		return 0, nil
	}
	selected := s.selected[name]
	if !selected.projected || (generation != 0 && selected.generation != generation) {
		return 0, fmt.Errorf("task capability %q needs selection and a new model request", name)
	}
	if s.summary.CallsStarted >= s.summary.CallLimit {
		return 0, fmt.Errorf("task capability call limit reached")
	}
	if start {
		s.summary.CallsStarted++
	}
	return selected.generation, nil
}

type taskCapabilityArgs struct {
	Action string `json:"action"`
	Name   string `json:"name"`
}

func (s *TaskCapabilities) controlTool() Tool {
	spec := NewToolSpec(taskCapabilitiesTool, "Discover specialized actions for the current task. List short descriptions, select a needed action to load its schema in the next request, release it when finished, or inspect task limits and selection status.", map[string]any{
		"type": "object", "required": []string{"action"},
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []string{"list", "select", "release", "status"}},
			"name":   map[string]any{"type": "string", "description": "Action ID for select or release."},
		},
	}, nil)
	return NewTypedTool(spec, s.controlCall)
}

func (s *TaskCapabilities) controlCall(ctx context.Context, args taskCapabilityArgs) (ToolResult, error) {
	if args.Action == "list" {
		var available []map[string]string
		for _, name := range s.names {
			if s.authorize(ctx, name) {
				available = append(available, map[string]string{"name": name, "description": s.actions[name].Description()})
				if len(available) == 8 {
					break
				}
			}
		}
		return ToolResult{Structured: map[string]any{"actions": available}}, nil
	}
	if args.Action == "select" && (s.actions[args.Name] == nil || !s.authorize(ctx, args.Name)) {
		return ToolResult{}, fmt.Errorf("task capability %q is unavailable in this turn", args.Name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.summary.State != "open" {
		return ToolResult{}, fmt.Errorf("task capabilities are %s", s.summary.State)
	}
	switch args.Action {
	case "select":
		if s.summary.CallsStarted >= s.summary.CallLimit {
			return ToolResult{}, fmt.Errorf("task capability call limit reached")
		}
		if _, exists := s.selected[args.Name]; !exists {
			s.generation++
			s.selected[args.Name] = taskSelection{generation: s.generation}
		}
		if !slices.Contains(s.summary.Selected, args.Name) {
			s.summary.Selected = append(s.summary.Selected, args.Name)
		}
	case "release":
		delete(s.selected, args.Name)
	case "status":
	default:
		return ToolResult{}, fmt.Errorf("unknown task capability control %q", args.Action)
	}
	return ToolResult{Structured: s.snapshotLocked()}, nil
}
