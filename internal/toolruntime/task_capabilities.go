package toolruntime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/tim5wang/godex/internal/contracts/protocol"
)

const taskCapabilitiesTool = "task_capabilities"

// TaskCapabilitySummary is safe to retain in a turn record. The active
// selections and their execution authority live only in TaskCapabilities.
type TaskCapabilitySummary struct {
	Resource         string                     `json:"resource"`
	PolicyVersion    string                     `json:"policy_version"`
	Authorization    string                     `json:"authorization"`
	Allowed          []string                   `json:"allowed,omitempty"`
	CallLimit        int                        `json:"call_limit"`
	CallsStarted     int                        `json:"calls_started"`
	Selected         []string                   `json:"selected,omitempty"`
	Active           []string                   `json:"active,omitempty"`
	RevokedActions   []string                   `json:"revoked_actions,omitempty"`
	ActionHolds      map[string]string          `json:"action_holds,omitempty"`
	State            string                     `json:"state"`
	Receipts         []TaskCapabilityReceipt    `json:"receipts,omitempty"`
	LastApprovalWait TaskCapabilityApprovalWait `json:"last_approval_wait,omitzero"`
}

// TaskCapabilityApprovalWait identifies the most recent approval pause.
// It remains historical when the permission is resolved or the task resumes.
type TaskCapabilityApprovalWait struct {
	Tool      string `json:"tool"`
	Action    string `json:"action,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

// TaskCapabilityReceipt records admission and outcome without storing tool input or output.
type TaskCapabilityReceipt struct {
	Action    string `json:"action"`
	Status    string `json:"status"`
	CallUnits int    `json:"call_units,omitempty"`
	Ref       string `json:"ref,omitempty"`

	Delivery protocol.DeliveryRef `json:"delivery,omitzero"`
}

func (s TaskCapabilitySummary) IsOpen() bool { return s.State == "open" }

func (s TaskCapabilitySummary) IsActionRevoked(name string) bool {
	return s.State == "revoked" || slices.Contains(s.RevokedActions, name)
}

// ScopeRevoked reports whether the whole task was explicitly revoked. A normal
// release is closed for execution but may still be resumed in the same turn or
// continue a Step conversation's selected read actions.
func (s TaskCapabilitySummary) ScopeRevoked() bool { return s.State == "revoked" }

func (s TaskCapabilitySummary) IsOpenAction(name string) bool {
	return s.IsOpen() && !s.IsActionRevoked(name)
}

func (s TaskCapabilitySummary) HasCompletedReceipt(action, ref string) bool {
	return slices.ContainsFunc(s.Receipts, func(receipt TaskCapabilityReceipt) bool {
		return receipt.Action == action && receipt.Status == "completed" && receipt.Ref == ref
	})
}

func (s TaskCapabilitySummary) HasUncertainReceipt(action string) bool {
	return slices.ContainsFunc(s.Receipts, func(receipt TaskCapabilityReceipt) bool {
		return receipt.Action == action && (receipt.Status == "started" || receipt.Status == "unknown")
	})
}

func (s TaskCapabilitySummary) BudgetRemaining() bool {
	return s.CallsStarted < s.CallLimit
}

func (s TaskCapabilitySummary) Clone() TaskCapabilitySummary {
	s.Allowed = slices.Clone(s.Allowed)
	s.Selected = slices.Clone(s.Selected)
	s.Active = slices.Clone(s.Active)
	s.RevokedActions = slices.Clone(s.RevokedActions)
	s.ActionHolds = maps.Clone(s.ActionHolds)
	s.Receipts = slices.Clone(s.Receipts)
	return s
}

// RevokeAction retains the denial alongside the accounting for this task.
// Selected also identifies known actions in older summaries without Allowed.
func (s *TaskCapabilitySummary) RevokeAction(name string) bool {
	if slices.Contains(s.RevokedActions, name) {
		return true
	}
	if !slices.Contains(s.Allowed, name) && !slices.Contains(s.Selected, name) {
		return false
	}
	s.RevokedActions = append(s.RevokedActions, name)
	sort.Strings(s.RevokedActions)
	s.Active = slices.DeleteFunc(s.Active, func(action string) bool { return action == name })
	return true
}

type taskSelection struct {
	generation uint64
	projected  bool
}

// TaskCapabilities holds host-supplied actions for one run. An action cannot
// be acquired through the ordinary session catalog or bundle operations.
type TaskCapabilities struct {
	actions    map[string]Tool
	names      []string
	authorize  func(context.Context, string) bool
	control    Tool
	checkpoint func() error
	// Some read actions must discard results when their grant is revoked
	// during execution, even though the action was admitted earlier.
	discardRevokedResults map[string]bool
	// Registered actions reuse the current handler's declarations and permission
	// chain. Their scope is the complete tool surface for the run.
	registered map[string]uint64

	mu         sync.Mutex
	summary    TaskCapabilitySummary
	selected   map[string]taskSelection
	generation uint64
}

// Resume restores accounting for the same scope. Selections require a new
// discovery and projection. The caller supplies the current authorization.
func (s *TaskCapabilities) Resume(previous TaskCapabilitySummary) bool {
	if previous.Resource != s.summary.Resource || previous.PolicyVersion != s.summary.PolicyVersion ||
		previous.Authorization != s.summary.Authorization || previous.ScopeRevoked() ||
		previous.CallLimit <= 0 || previous.CallsStarted < 0 || previous.CallsStarted > previous.CallLimit {
		return false
	}
	s.summary.CallLimit = min(previous.CallLimit, s.summary.CallLimit)
	s.summary.CallsStarted = previous.CallsStarted
	s.summary.Selected = slices.Clone(previous.Selected)
	s.summary.RevokedActions = slices.Clone(previous.RevokedActions)
	s.summary.Receipts = slices.Clone(previous.Receipts)
	s.summary.LastApprovalWait = previous.LastApprovalWait
	for i := range s.summary.Receipts {
		if s.summary.Receipts[i].Status == "started" {
			s.summary.Receipts[i].Status = "unknown"
		}
	}
	return true
}

// SetCheckpoint installs the host's durable receipt writer before execution.
func (s *TaskCapabilities) SetCheckpoint(checkpoint func() error) { s.checkpoint = checkpoint }

// DiscardResultOnRevocation opts an action into a final check at receipt commit.
// Set it before opening the scope.
func (s *TaskCapabilities) DiscardResultOnRevocation(name string) {
	if s.discardRevokedResults == nil {
		s.discardRevokedResults = make(map[string]bool)
	}
	s.discardRevokedResults[name] = true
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
	scope.summary.Allowed = slices.Clone(scope.names)
	scope.control = scope.controlTool()
	return scope
}

// NewReadOnlyTaskCapabilities restricts a run to selected, already-active
// registered read tools. Replacing, draining or deactivating a registration
// invalidates its authority for this run.
func (h *ToolHandler) NewReadOnlyTaskCapabilities(resource, policyVersion, authorization string, limit int, names []string, authorize func(context.Context) bool) *TaskCapabilities {
	registered := make(map[string]uint64)
	var actions []Tool
	h.mu.RLock()
	for _, name := range names {
		if tool := h.tools[name]; tool != nil && h.owners[name] == "" && tool.Spec().ParallelReadOnly && h.activeRegistrationLocked(name, h.generations[name]) {
			registered[name] = h.generations[name]
			actions = append(actions, tool)
		}
	}
	h.mu.RUnlock()
	scope := NewTaskCapabilities(resource, policyVersion, authorization, limit, func(ctx context.Context, name string) bool {
		if h.taskCapabilities(ctx) == nil || ctx.Err() != nil || len(registered) == 0 || !authorize(ctx) {
			return false
		}
		if name == taskCapabilitiesTool {
			return true
		}
		h.mu.RLock()
		defer h.mu.RUnlock()
		return h.activeRegistrationLocked(name, registered[name])
	}, actions...)
	scope.registered = registered
	return scope
}

func (h *ToolHandler) activeRegistrationLocked(name string, generation uint64) bool {
	_, active := h.activeTools[name]
	_, draining := h.draining[name]
	return active && !draining && generation != 0 && h.generations[name] == generation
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

func (h *ToolHandler) RestrictsToTaskCapabilities(ctx context.Context) bool {
	scope := h.taskCapabilities(ctx)
	return scope != nil && scope.registered != nil
}

func (h *ToolHandler) prepareTaskResult(ctx context.Context, scope *TaskCapabilities, tool Tool, args map[string]any, requireReadOnly bool, requireProgram bool) (func(context.Context) (ToolResult, error), error) {
	name := tool.Name()
	h.mu.RLock()
	collision := h.tools[name] != nil && scope.registered[name] == 0
	before := slices.Clone(h.before)
	after := slices.Clone(h.after)
	h.mu.RUnlock()
	if collision {
		return nil, fmt.Errorf("task capability %q conflicts with a registered tool", name)
	}
	if requireReadOnly && !tool.Spec().ParallelReadOnly {
		return nil, fmt.Errorf("tool %q is not declared safe for parallel reads", name)
	}
	if err := checkCallEligibility(tool.Spec(), requireProgram); err != nil {
		return nil, err
	}
	generation, _, err := scope.acquire(ctx, name, 0, false)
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
		_, receipt, err := scope.acquire(runCtx, name, generation, prepareErr == nil)
		if err != nil {
			return ToolResult{}, err
		}
		if receipt >= 0 {
			return scope.executeAction(runCtx, receipt, execute)
		}
		return execute(runCtx)
	}, prepareErr
}

func (s *TaskCapabilities) executeAction(ctx context.Context, receipt int, execute func(context.Context) (ToolResult, error)) (ToolResult, error) {
	if err := s.checkpointReceipts(); err != nil {
		s.finishReceipt(receipt, "skipped", ToolResult{})
		return ToolResult{}, err
	}
	if err := ctx.Err(); err != nil {
		s.finishReceipt(receipt, "skipped", ToolResult{})
		return ToolResult{}, errors.Join(err, s.checkpointReceipts())
	}
	result, err := execute(ctx)
	status := "completed"
	if err != nil {
		status = "failed"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		status = "unknown"
	}
	if !s.finishReceipt(receipt, status, result) {
		return ToolResult{}, errors.Join(fmt.Errorf("task capability was revoked before delivery"), s.checkpointReceipts())
	}
	return result, errors.Join(err, s.checkpointReceipts())
}

// TaskCapabilityReceiptRef is metadata supplied by the registered action.
const TaskCapabilityReceiptRef = "task_capability_receipt_ref"

// TaskCapabilityReceiptDelivery carries a typed DeliveryRef from the registered action.
const TaskCapabilityReceiptDelivery = "task_capability_receipt_delivery"

func (s *TaskCapabilities) checkpointReceipts() error {
	if s.checkpoint != nil {
		if err := s.checkpoint(); err != nil {
			return fmt.Errorf("persist task capability receipt: %w", err)
		}
	}
	return nil
}

func (s *TaskCapabilities) finishReceipt(index int, status string, result ToolResult) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	receipt := &s.summary.Receipts[index]
	if status == "completed" && s.discardRevokedResults[receipt.Action] &&
		(s.summary.State != "open" || s.summary.IsActionRevoked(receipt.Action)) {
		receipt.Status = "failed"
		return false
	}
	receipt.Status = status
	receipt.Ref, _ = result.Metadata[TaskCapabilityReceiptRef].(string)
	if delivery, ok := result.Metadata[TaskCapabilityReceiptDelivery].(protocol.DeliveryRef); ok && status == "completed" &&
		delivery.Kind != "" && delivery.ResourceID != "" && delivery.ID != "" {
		receipt.Delivery = delivery
		if receipt.Ref == "" {
			receipt.Ref = delivery.ID
		}
	}
	return true
}

func (s *TaskCapabilities) Snapshot() TaskCapabilitySummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *TaskCapabilities) snapshotLocked() TaskCapabilitySummary {
	summary := s.summary.Clone()
	if summary.BudgetRemaining() {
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
func (s *TaskCapabilities) Revoke() { s.close("revoked", TaskCapabilityApprovalWait{}) }

// RevokeAction disallows future admissions without closing the other actions.
func (s *TaskCapabilities) RevokeAction(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.summary.RevokeAction(name) {
		return false
	}
	delete(s.selected, name)
	return true
}

// HoldAction withholds an otherwise authorized action for this run. The host
// supplies the reason from current state, including on a resumed task.
func (s *TaskCapabilities) HoldAction(name, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.actions[name] == nil || reason == "" {
		return
	}
	if s.summary.ActionHolds == nil {
		s.summary.ActionHolds = make(map[string]string)
	}
	s.summary.ActionHolds[name] = reason
	delete(s.selected, name)
}

func (s *TaskCapabilities) Release() { s.close("released", TaskCapabilityApprovalWait{}) }

func (s *TaskCapabilities) Pause(pending ErrPermissionPending) {
	s.close("waiting_approval", TaskCapabilityApprovalWait{
		Tool:      strings.TrimSpace(pending.Tool),
		Action:    strings.TrimSpace(pending.Action),
		RequestID: pending.PendingPermissionRequestID(),
	})
}

func (s *TaskCapabilities) close(state string, wait TaskCapabilityApprovalWait) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wait != (TaskCapabilityApprovalWait{}) {
		s.summary.LastApprovalWait = wait
	}
	if s.summary.State == "open" {
		s.summary.State = state
		clear(s.selected)
		for i := range s.summary.Receipts {
			if s.summary.Receipts[i].Status == "started" {
				s.summary.Receipts[i].Status = "unknown"
			}
		}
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
	if !s.summary.IsOpen() {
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
	if !s.summary.IsOpen() {
		return nil
	}
	schemas := []protocol.ToolSchema{s.control.Spec().ToolSchema()}
	if !s.summary.BudgetRemaining() {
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

func (s *TaskCapabilities) acquire(ctx context.Context, name string, generation uint64, start bool) (uint64, int, error) {
	if err := ctx.Err(); err != nil {
		return 0, -1, err
	}
	if !s.authorize(ctx, name) {
		return 0, -1, fmt.Errorf("task capability %q is unavailable in this turn", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.summary.IsOpen() {
		return 0, -1, fmt.Errorf("task capabilities are %s", s.summary.State)
	}
	if name == taskCapabilitiesTool {
		return 0, -1, nil
	}
	if s.summary.IsActionRevoked(name) {
		return 0, -1, fmt.Errorf("task capability %q was revoked", name)
	}
	if reason := s.summary.ActionHolds[name]; reason != "" {
		return 0, -1, fmt.Errorf("task capability %q is on hold: %s", name, reason)
	}
	selected := s.selected[name]
	if !selected.projected || (generation != 0 && selected.generation != generation) {
		return 0, -1, fmt.Errorf("task capability %q needs selection and a new model request", name)
	}
	if !s.summary.BudgetRemaining() {
		return 0, -1, fmt.Errorf("task capability call limit reached")
	}
	if start {
		s.summary.CallsStarted++
		s.summary.Receipts = append(s.summary.Receipts, TaskCapabilityReceipt{Action: name, Status: "started", CallUnits: 1})
		return selected.generation, len(s.summary.Receipts) - 1, nil
	}
	return selected.generation, -1, nil
}

type taskCapabilityArgs struct {
	Action string `json:"action"`
	Name   string `json:"name"`
}

func (s *TaskCapabilities) controlTool() Tool {
	spec := NewToolSpec(taskCapabilitiesTool, "Discover permitted actions for the current task. Check this before enabling bundles for the same work. List short descriptions, select a needed action to load its schema in the next request, release it when finished, or inspect task limits and selection status.", map[string]any{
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
		return s.list(ctx)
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
		if slices.Contains(s.summary.RevokedActions, args.Name) {
			return ToolResult{}, fmt.Errorf("task capability %q was revoked", args.Name)
		}
		if reason := s.summary.ActionHolds[args.Name]; reason != "" {
			return ToolResult{}, fmt.Errorf("task capability %q is on hold: %s", args.Name, reason)
		}
		if !s.summary.BudgetRemaining() {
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
	summary := s.snapshotLocked()
	summary.LastApprovalWait = TaskCapabilityApprovalWait{}
	return ToolResult{Structured: summary}, nil
}

func (s *TaskCapabilities) list(ctx context.Context) (ToolResult, error) {
	var authorized []string
	for _, name := range s.names {
		if s.authorize(ctx, name) {
			authorized = append(authorized, name)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.summary.State != "open" {
		return ToolResult{}, fmt.Errorf("task capabilities are %s", s.summary.State)
	}
	var available []map[string]string
	for _, name := range authorized {
		if !slices.Contains(s.summary.RevokedActions, name) && s.summary.ActionHolds[name] == "" {
			available = append(available, map[string]string{"name": name, "description": s.actions[name].Description()})
			if len(available) == 8 {
				break
			}
		}
	}
	return ToolResult{Structured: map[string]any{"actions": available}}, nil
}
