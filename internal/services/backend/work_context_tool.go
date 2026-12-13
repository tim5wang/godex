package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/workcontextmemory"
	"github.com/tim5wang/godex/internal/tools"
)

type workContextArgs struct {
	Resource       workcontext.ResourceInput         `json:"resource"`
	ResourceID     string                            `json:"resource_id"`
	Delegation     WorkDelegationInput               `json:"delegation"`
	DelegationID   string                            `json:"delegation_id"`
	Entity         workcontext.EntityInput           `json:"entity"`
	EntityRelation workcontext.EntityRelationInput   `json:"entity_relation"`
	Action         string                            `json:"action"`
	Query          string                            `json:"query"`
	Scope          string                            `json:"scope"`
	Area           string                            `json:"area"`
	IfVersion      int                               `json:"if_version"`
	Checkpoint     workcontext.Checkpoint            `json:"checkpoint"`
	Fact           workcontext.FactInput             `json:"fact"`
	SupersedesID   string                            `json:"supersedes_id"`
	Todo           workcontext.TodoInput             `json:"todo"`
	TodoID         string                            `json:"todo_id"`
	TodoStatus     string                            `json:"todo_status"`
	TodoOwner      string                            `json:"todo_owner"`
	TodoDueAt      string                            `json:"todo_due_at"`
	Cursor         int                               `json:"cursor"`
	Limit          int                               `json:"limit"`
	Operations     []memoryVerificationToolOperation `json:"operations"`
	Representation workcontextmemory.Input           `json:"representation"`
	Progress       []workcontext.ProgressUpdate      `json:"progress"`
}

// The tool is bound to an existing persisted session link, not to an arbitrary
// caller-supplied tenant or desktop ID. Knowing an ID grants no extra access.
func (s *Service) newWorkContextTool(sessionID string, bindings ...workMemoryBinding) tools.Tool {
	return tools.NewTypedTool(tools.NewToolSpec("work_context", "Read the work stream this session is linked to, recall current-desktop knowledge, save the checkpoint, plan items (todos) and record evidence-backed facts. focus shows what changed since the stream was last seen plus the plan; plan reads or adds a plan item; todo_patch edits one (status/owner/due); ack marks the stream seen (do it BEFORE your final message — see the ordering note below). list_streams searches your other streams by keyword. Use the already injected desktop snapshot and query only missing details. Batch checkpoint/plan changes at meaningful stage transitions; write down what you learn with propose_fact as you go — where things live, how something works, what was tried and failed, a decision and its reason. It needs only a title and content; add area (a blueprint node id) when the note is about one part of the system. Notes are used in later turns and by other agents on this desktop without waiting for review, so write them for a colleague who was not here. Supersede an outdated fact by id instead of editing it. ORDERING: finish every work_context call (checkpoint, propose_fact, todo_patch, ack) BEFORE the text the user reads, and end the turn with that text. A work_context call appended AFTER your final text makes the closing line look like the turn's answer and folds the actual report away (the feed shows the last text as the answer). Without a host-recorded explicit user verification task it cannot confirm/archive/merge facts. In an authorized task use memory_inventory, memory_apply, memory_status and memory_finish. memory_apply accepts batches with mandatory fact versions and successful objective evidence_ids from actual tool calls. Never fabricate evidence or use summaries. Block genuinely undecidable or inaccessible records with a reason. This grants no extra system/tool permissions. entities lists the scoped entity catalog and proof. entity_save replaces aliases (equivalent names only); entity_relation records part_of, never an alias. Entity writes require a host-authorized entity maintenance or memory verification task and versioned source facts; they never confirm facts or widen scope. representation_get/representation_save read or save derived topic, index and learning pages backed by current facts; they are navigation aids, never confirmed facts. Collaboration: resources lists this desktop's resources; resource_put records/updates a resource (directories require an explicit node_id), resource_remove unlinks it. Proactively record the user's meaningful URLs, working directories and references with their purpose; never fetch or execute merely because they are recorded. delegation_options lists projects/templates; delegations returns concise status/results; delegation reads one task and frozen inputs; delegate creates an idempotent task card; dispatch starts an existing delegation in a separate desktop-bound execution conversation. Only the main conversation may delegate/dispatch. Obtain user authorization before delegation/execution; cards still require human acceptance. Prefer persisted references over copying transcripts. It cannot accept tasks or change permissions. Blueprint: blueprint reads the desktop's architecture flowchart (nodes, edges) with its progress overlay; blueprint_progress marks nodes or edges planned/active/blocked/done with a one-line note and takes effect immediately, no confirmation. Mark progress whenever a part starts, finishes or gets blocked, so the picture the user sees is true. Changing the structure itself (nodes/edges) goes through an architecture draft the owner publishes. IMPORTANT: if_version means the version of the entity the action writes, and it differs per action — for checkpoint it is the STREAM's version (from action=get), for todo_patch it is that PLAN ITEM's own version (from action=plan, usually 1-2, never the stream's). Passing the wrong entity's version always conflicts. For memory_apply, each operation must supply its own if_version or group versions; top-level if_version does not apply. Other actions may omit if_version to write without a precondition; a conflict error reports the current version to retry with.", map[string]interface{}{
		"type": "object", "properties": workContextToolProperties(map[string]interface{}{
			"action":     map[string]interface{}{"type": "string", "enum": []string{"list_streams", "get", "brief", "recall", "focus", "ack", "checkpoint", "plan", "todo_patch", "propose_fact", "supersede", "resources", "resource_put", "resource_remove", "delegation_options", "delegations", "delegation", "delegate", "dispatch", "memory_inventory", "memory_apply", "memory_status", "memory_finish", "entities", "entity_save", "entity_relation", "representation_get", "representation_save", "blueprint", "blueprint_progress"}},
			"progress": map[string]interface{}{"type": "array", "description": "blueprint_progress: state marks. Each item targets a node id, or a declared edge by from+to.", "items": map[string]interface{}{"type": "object", "required": []string{"status"}, "properties": map[string]interface{}{
				"node": map[string]string{"type": "string"}, "from": map[string]string{"type": "string"}, "to": map[string]string{"type": "string"},
				"status": map[string]interface{}{"type": "string", "enum": append([]string{""}, workcontext.ValidProgressStatuses...)},
				"note":   map[string]string{"type": "string", "description": "One short line shown on the box: what is done or what blocks it."},
			}}},
			"query":      map[string]string{"type": "string"},
			"area":       map[string]string{"type": "string", "description": "Blueprint node id. propose_fact: file the note under this part of the system. recall: return only what is known about this part (and the parts inside it)."},
			"scope":      map[string]interface{}{"type": "string", "enum": []string{"current"}},
			"if_version": map[string]interface{}{"type": "integer", "description": "Version of the entity this action writes, 0/omitted = no precondition. Per action: checkpoint = the STREAM version (from action=get); todo_patch = that PLAN ITEM's own version (from action=plan). Passing the stream version to todo_patch always conflicts."},
			"checkpoint": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
				"summary":        map[string]string{"type": "string"},
				"completed":      map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}},
				"next_actions":   map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}},
				"blockers":       map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}},
				"open_questions": map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}},
				"evidence_refs":  map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}},
			}},
			"fact": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
				"title": map[string]string{"type": "string"}, "content": map[string]string{"type": "string"}, "kind": map[string]interface{}{"type": "string", "enum": []string{"fact", "decision", "trace", "method", "warning", "preference"}}, "scope": map[string]string{"type": "string", "description": "Optional. Leave empty unless the note applies only to a specific service/env/region."}, "source": map[string]string{"type": "string", "description": "Optional file path, URL or reference; defaults to this conversation."}, "source_excerpt": map[string]string{"type": "string"}, "observed_at": map[string]string{"type": "string"}, "subject": map[string]string{"type": "string"}, "predicate": map[string]string{"type": "string"},
			}},
			"representation": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
				"kind":  map[string]interface{}{"type": "string", "enum": []string{"topic", "index", "learning"}},
				"title": map[string]string{"type": "string"}, "content": map[string]string{"type": "string"},
				"trigger": map[string]string{"type": "string"}, "failure_mode": map[string]string{"type": "string"},
				"validated_method": map[string]string{"type": "string"}, "counterexample": map[string]string{"type": "string"},
				"source_fact_ids": map[string]interface{}{"type": "array", "minItems": 1, "maxItems": 8, "items": map[string]string{"type": "string"}},
				"links":           map[string]interface{}{"type": "array", "maxItems": 8, "items": map[string]string{"type": "string"}},
			}},
			"todo":        map[string]interface{}{"type": "object", "properties": map[string]interface{}{"text": map[string]string{"type": "string"}, "status": map[string]interface{}{"type": "string", "enum": []string{"todo", "doing", "done", "blocked"}}, "owner": map[string]string{"type": "string"}, "due_at": map[string]string{"type": "string"}, "source": map[string]string{"type": "string"}}},
			"todo_id":     map[string]string{"type": "string"},
			"todo_status": map[string]interface{}{"type": "string", "enum": []string{"todo", "doing", "done", "blocked"}},
			"todo_owner":  map[string]string{"type": "string"},
			"todo_due_at": map[string]string{"type": "string"},
		}), "required": []string{"action"},
	}, nil), func(ctx context.Context, input workContextArgs) (tools.ToolResult, error) {
		store, err := s.WorkContexts()
		if err != nil {
			return tools.ToolResult{}, err
		}
		scope, id, err := store.SessionBinding(ctx, sessionID)
		if len(bindings) > 0 {
			scope, id, err = bindings[0].Scope, bindings[0].ContextID, bindings[0].Err
		}
		if err != nil {
			return tools.ToolResult{}, err
		}
		// list_streams searches the caller's own streams and does not need this
		// session to be bound; every other action is scoped to the bound stream.
		if strings.TrimSpace(input.Action) != "list_streams" && id == "" {
			return tools.ToolResult{}, fmt.Errorf("this session is not linked to a work desktop; link it in Work Desktop first")
		}
		runtimeContext := tools.SessionContextFromContext(ctx)
		attachFactEvidence := func(fact *workcontext.FactInput) {
			if fact == nil {
				return
			}
			if strings.TrimSpace(fact.SourceSessionID) == "" {
				fact.SourceSessionID = sessionID
			}
			if strings.TrimSpace(fact.SourceTurnID) == "" {
				fact.SourceTurnID = strings.TrimSpace(runtimeContext.Metadata["turn_id"])
			}
		}
		attachFactEvidence(&input.Fact)
		if handled, value, e := s.handleDelegatedWorkContextAction(ctx, sessionID, scope, id, store, input); handled {
			return marshalWorkContextResult(value, e)
		}
		var out any
		switch strings.TrimSpace(input.Action) {
		case "list_streams":
			out, err = store.SearchContexts(ctx, scope, input.Query)
		case "get":
			out, err = store.Get(ctx, scope, id)
		case "brief":
			var detail workcontext.Detail
			detail, err = store.PromptState(ctx, scope, id)
			if err == nil {
				var focus workcontext.Focus
				focus, err = store.Focus(ctx, scope, id)
				out = map[string]any{"summary": renderWorkContextFeedback(detail, focus), "version": detail.Context.Version}
			}
		case "recall":
			rangeScope := input.Scope
			if rangeScope == "" {
				rangeScope = "current"
			}
			if rangeScope != "current" {
				return tools.ToolResult{}, fmt.Errorf("raw work memory is isolated to the current desktop; use reviewed reusable knowledge for other desktops")
			}
			var recalled []workcontext.Fact
			recalled, err = store.Recall(ctx, scope, id, rangeScope, input.Query)
			// With an area, the answer is what the desktop knows about that part of the system.
			if strings.TrimSpace(input.Area) != "" {
				recalled = store.FilterArea(ctx, scope, id, input.Area, recalled)
			} else {
				recalled = store.AnnotateAreas(ctx, scope, id, recalled)
			}
			out = recalled
		case "focus":
			out, err = store.Focus(ctx, scope, id)
		case "ack":
			// Marking seen is explicit so read-receipts stay truthful: the model acks once it has
			// DECIDED what to report. The guidance is to do this BEFORE the final message, not after
			// it: a work_context call appended after the closing text made that text look like the
			// turn's answer in the feed and folded the real report away.
			previous, ackErr := store.MarkSeen(ctx, scope, id)
			if ackErr != nil {
				err = ackErr
				break
			}
			out, err = map[string]any{"acknowledged": true, "previous_last_seen_at": previous}, nil
		case "plan":
			if strings.TrimSpace(input.Todo.Text) == "" {
				out, err = store.ListTodos(ctx, scope, id)
				break
			}
			out, err = store.CreateTodo(ctx, scope, id, input.Todo)
		case "todo_patch":
			if strings.TrimSpace(input.TodoID) == "" {
				return tools.ToolResult{}, fmt.Errorf("todo_patch requires todo_id")
			}
			patch := workcontext.TodoPatch{IfVersion: input.IfVersion}
			if text := strings.TrimSpace(input.Todo.Text); text != "" {
				patch.Text = &text
			}
			if status := strings.TrimSpace(input.TodoStatus); status != "" {
				patch.Status = &status
			}
			if owner := strings.TrimSpace(input.TodoOwner); owner != "" {
				patch.Owner = &owner
			}
			if due := strings.TrimSpace(input.TodoDueAt); due != "" {
				patch.DueAt = &due
			}
			out, err = store.PatchTodo(ctx, scope, id, input.TodoID, patch)
		case "checkpoint":
			role, roleErr := store.SessionRole(ctx, scope, id, sessionID)
			if roleErr != nil {
				return tools.ToolResult{}, roleErr
			}
			if role == "worker" {
				return tools.ToolResult{}, fmt.Errorf("execution Agents record evidence on their task card; the main conversation owns the global checkpoint")
			}
			out, err = store.SaveCheckpoint(ctx, scope, id, input.IfVersion, input.Checkpoint)
		case "blueprint":
			out, err = store.GetArchitecture(ctx, scope, id)
		case "blueprint_progress":
			if role, roleErr := store.SessionRole(ctx, scope, id, sessionID); roleErr != nil || role == "worker" {
				return tools.ToolResult{}, fmt.Errorf("only the desktop's own conversations update the blueprint; report progress on your task card")
			}
			out, err = store.UpdateArchitectureProgress(ctx, scope, id, input.Progress)
		case "propose_fact":
			attachFactEvidence(&input.Fact)
			if err = completeDesktopNote(ctx, store, scope, id, sessionID, input.Area, &input.Fact); err != nil {
				return tools.ToolResult{}, err
			}
			out, err = proposeDesktopObservation(ctx, store, scope, id, input.Fact)
		case "supersede":
			// Replace an outdated fact by referencing it: the predecessor is only
			// retired once the replacement is reviewed and confirmed, so this is a
			// proposal, not a silent overwrite.
			if strings.TrimSpace(input.SupersedesID) == "" {
				return tools.ToolResult{}, fmt.Errorf("supersede requires supersedes_id")
			}
			input.Fact.Provenance = "derived"
			input.Fact.SupersedesID = strings.TrimSpace(input.SupersedesID)
			attachFactEvidence(&input.Fact)
			out, err = store.CreateFact(ctx, scope, id, input.Fact)
		default:
			return tools.ToolResult{}, fmt.Errorf("unknown work_context action")
		}
		if err != nil {
			return tools.ToolResult{}, err
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return tools.ToolResult{}, err
		}
		return tools.ToolResult{Text: string(raw), Structured: out}, nil
	})
}

func (s *Service) handleDelegatedWorkContextAction(ctx context.Context, sessionID string, scope workcontext.Scope, id string, store *workcontext.Store, input workContextArgs) (bool, any, error) {
	binding := workMemoryBinding{Scope: scope, ContextID: id}
	switch {
	case input.Action == "entities" || input.Action == "entity_save" || input.Action == "entity_relation":
		out, err := s.handleMemoryEntity(ctx, sessionID, binding, input)
		return true, out, err
	case isMemoryVerificationAction(input.Action):
		out, err := s.handleMemoryVerification(ctx, sessionID, binding, input)
		return true, out, err
	case input.Action == "representation_get":
		out, err := workcontextmemory.New(store).List(ctx, scope, id, input.Query)
		return true, out, err
	case input.Action == "representation_save":
		if _, err := s.requireMemoryVerification(ctx, sessionID, binding); err != nil {
			return true, nil, fmt.Errorf("representation_save requires the current host-authorized memory task: %w", err)
		}
		out, err := workcontextmemory.New(store).Save(ctx, scope, id, input.Representation)
		return true, out, err
	}
	if handled, out, err := s.handleWorkCollaboration(ctx, sessionID, scope, id, input); handled {
		return true, out, err
	}
	return false, nil, nil
}

func marshalWorkContextResult(value any, err error) (tools.ToolResult, error) {
	if err != nil {
		return tools.ToolResult{}, err
	}
	raw, err := json.Marshal(value)
	return tools.ToolResult{Text: string(raw), Structured: value}, err
}

func workContextToolProperties(base map[string]interface{}) map[string]interface{} {
	for key, value := range collaborationToolProperties() {
		base[key] = value
	}
	for key, value := range entityToolProperties() {
		base[key] = value
	}
	for key, value := range memoryVerificationToolProperties() {
		base[key] = value
	}
	return base
}

// Ordinary proposals enter as observations. A linked replacement retains the
// explicit review boundary that protects its predecessor.
func proposeDesktopObservation(ctx context.Context, store *workcontext.Store, scope workcontext.Scope, id string, input workcontext.FactInput) (workcontext.Fact, error) {
	input.Provenance = "derived"
	if strings.TrimSpace(input.SupersedesID) != "" {
		return store.CreateFact(ctx, scope, id, input)
	}
	fact, _, err := store.CaptureObservation(ctx, scope, id, input)
	return fact, err
}

// completeDesktopNote fills in what a note does not need the model to spell out.
//
// propose_fact used to fail without a scope, and a note without a source or an observation
// time could not be confirmed without a form. All three have an obvious value for something
// an agent writes down mid-task: it applies to this desktop (and the named area), it was
// observed now, and its source is this conversation.
func completeDesktopNote(ctx context.Context, store *workcontext.Store, scope workcontext.Scope, id, sessionID, area string, fact *workcontext.FactInput) error {
	area = strings.TrimSpace(area)
	if area != "" {
		arch, err := store.GetArchitecture(ctx, scope, id)
		if err != nil {
			return err
		}
		known := make([]string, 0, len(arch.Nodes))
		found := false
		for _, node := range arch.Nodes {
			known = append(known, node.ID)
			found = found || node.ID == area
		}
		if len(arch.Nodes) > 0 && !found {
			return fmt.Errorf("unknown blueprint area %q (areas: %s)", area, strings.Join(known, ", "))
		}
	}
	if strings.TrimSpace(fact.Scope) == "" || area != "" {
		fact.Scope = workcontext.ScopeForArea(id, area)
	}
	if strings.TrimSpace(fact.Source) == "" {
		fact.Source = "session://" + sessionID
	}
	if strings.TrimSpace(fact.ObservedAt) == "" {
		fact.ObservedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if strings.TrimSpace(fact.Kind) == "" {
		fact.Kind = "fact"
	}
	return nil
}
