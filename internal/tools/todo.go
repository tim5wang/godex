package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/domain/todo"
)

type todoWriteItem struct {
	Content    string `json:"content"`
	Status     string `json:"status"`
	ActiveForm string `json:"active_form"`
}

// todoWriteOp is one incremental mutation. Content, Status and ActiveForm
// are pointers so an op can change only what moved: the whole point of the
// incremental form is that a 20-item list no longer has to be resent to flip
// one entry's status.
type todoWriteOp struct {
	// Index is the 1-based position as printed by the last todo list. Omitted
	// or 0 appends a new entry at the end instead of patching an existing one.
	Index      int     `json:"index"`
	Content    *string `json:"content"`
	Status     *string `json:"status"`
	ActiveForm *string `json:"active_form"`
	Remove     bool    `json:"remove"`
}

type todoWriteArgs struct {
	// Items keeps the original full-replace semantics; Ops is the incremental
	// form. They are mutually exclusive: a call carrying both is rejected
	// rather than silently honouring one, because the two disagreeing is a
	// caller bug worth surfacing.
	Items []todoWriteItem `json:"items"`
	Ops   []todoWriteOp   `json:"ops"`
}

type todoListArgs struct{}

// NewTodoWriteTool creates a new todo write tool.
func NewTodoWriteTool(mgr *todo.Manager) Tool {
	return NewTypedTool(NewToolSpec("todo_write", "Multi-step work when a todo list helps; skip simple answers, analysis-only requests, tool-forbidden turns. Update at stage changes, batch completions, not every sub-step; at most one in_progress; mark completed work done. items [{content,status,active_form}] = full list (create/reorder). ops patches: index = item position, 0/omitted appends, remove:true deletes, only changed. Never both.", map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"items": map[string]interface{}{
				"type": "array",
				"items": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"content":     map[string]string{"type": "string"},
						"status":      map[string]interface{}{"type": "string", "enum": []string{"pending", "in_progress", "completed"}},
						"active_form": map[string]string{"type": "string"},
					},
					"required": []string{"content", "status", "active_form"},
				},
			},
			"ops": map[string]interface{}{
				"type": "array",
				// Deliberately thin. The tool spec is resent on every model request
				// while ops only pay off on todo_write calls, so each declared
				// property trades ~2900 requests of context for ~570 calls of
				// savings. Field names live in the description instead; the
				// validation below is the real gate because the runtime never
				// enforces tool input schemas.
				"items": map[string]interface{}{"type": "object"},
			},
		},
	}, map[string]string{"todos": "items"}), func(ctx context.Context, args todoWriteArgs) (ToolResult, error) {
		_ = ctx
		if len(args.Items) > 0 && len(args.Ops) > 0 {
			// Reject a mixed call rather than silently preferring one form: a
			// caller whose items and ops disagree would otherwise get a list it
			// never asked for, with no signal that half its intent was dropped.
			return ToolResult{}, fmt.Errorf("pass either items (full list) or ops (incremental), not both")
		}
		if len(args.Ops) > 0 {
			updated, err := applyTodoOps(mgr, args.Ops)
			if err != nil {
				return ToolResult{}, err
			}
			return ToolResult{Text: renderTodos(updated)}, nil
		}
		if len(args.Items) == 0 {
			return ToolResult{}, fmt.Errorf("missing items argument")
		}
		if len(args.Items) > 20 {
			return ToolResult{}, fmt.Errorf("max 20 todos allowed")
		}

		now := time.Now()
		items := make([]todo.Item, 0, len(args.Items))
		inProgressCount := 0
		for i, item := range args.Items {
			content := strings.TrimSpace(item.Content)
			if content == "" {
				return ToolResult{}, fmt.Errorf("item %d: content required", i)
			}

			statusStr := item.Status
			if statusStr == "" {
				statusStr = string(todo.StatusPending)
			}
			status := todo.Status(statusStr)
			if status != todo.StatusPending && status != todo.StatusInProgress && status != todo.StatusCompleted {
				return ToolResult{}, fmt.Errorf("item %d: invalid status '%s'", i, statusStr)
			}

			activeText := item.ActiveForm
			if activeText == "" {
				activeText = content
			}
			if status == todo.StatusInProgress {
				inProgressCount++
			}

			items = append(items, todo.Item{
				Content:    content,
				Status:     status,
				ActiveForm: activeText,
				CreatedAt:  now,
				UpdatedAt:  now,
			})
		}
		if inProgressCount > 1 {
			return ToolResult{}, fmt.Errorf("only one in_progress allowed")
		}

		replaced, err := mgr.Replace(items)
		if err != nil {
			return ToolResult{}, err
		}
		return ToolResult{Text: renderTodos(replaced)}, nil
	})
}

// applyTodoOps validates incremental ops and hands them to the domain
// manager, which applies the whole batch atomically. Validation lives here so
// the model gets a message naming the offending op, and so an out-of-range
// index aborts the call before anything is persisted.
func applyTodoOps(mgr *todo.Manager, raw []todoWriteOp) ([]todo.Item, error) {
	if len(raw) > todo.MaxItems {
		return nil, fmt.Errorf("max %d ops per call", todo.MaxItems)
	}
	ops := make([]todo.Op, 0, len(raw))
	for i, op := range raw {
		if op.Index < 0 {
			return nil, fmt.Errorf("op %d: index must be >= 0 (0 appends)", i)
		}
		var status *todo.Status
		if op.Status != nil {
			candidate := todo.Status(*op.Status)
			switch candidate {
			case todo.StatusPending, todo.StatusInProgress, todo.StatusCompleted, todo.StatusDeleted:
				status = &candidate
			default:
				return nil, fmt.Errorf("op %d: invalid status '%s'", i, *op.Status)
			}
		}
		if op.Remove {
			if op.Index == 0 {
				return nil, fmt.Errorf("op %d: remove needs an index", i)
			}
			deleted := todo.StatusDeleted
			status = &deleted
		}
		if op.Index > 0 && status == nil && op.Content == nil && op.ActiveForm == nil {
			return nil, fmt.Errorf("op %d: needs status, content, active_form or remove", i)
		}
		ops = append(ops, todo.Op{
			Index:      op.Index,
			Content:    op.Content,
			Status:     status,
			ActiveForm: op.ActiveForm,
		})
	}
	return mgr.ApplyOps(ops)
}

// NewTodoListTool creates a new todo list tool.
func NewTodoListTool(mgr *todo.Manager) Tool {
	return NewTypedTool(NewToolSpec("todo_list", "List all todo items", map[string]interface{}{
		"type":       "object",
		"properties": map[string]interface{}{},
	}, nil), func(ctx context.Context, args todoListArgs) (ToolResult, error) {
		_ = ctx
		return ToolResult{Text: mgr.Render()}, nil
	})
}

func renderTodos(items []todo.Item) string {
	if len(items) == 0 {
		return "No todos."
	}
	lines := make([]string, 0, len(items)+1)
	done := 0
	for i, item := range items {
		status := "[?]"
		switch item.Status {
		case todo.StatusCompleted:
			status = "[x]"
			done++
		case todo.StatusInProgress:
			status = "[>]"
		case todo.StatusPending:
			status = "[ ]"
		}
		suffix := ""
		if item.Status == todo.StatusInProgress {
			suffix = " <- " + item.ActiveForm
		}
		// 1-based position prefix: it is the index the model passes back in
		// ops, so the handle must be visible in the rendered list.
		lines = append(lines, fmt.Sprintf("%d. %s %s%s", i+1, status, item.Content, suffix))
	}
	lines = append(lines, fmt.Sprintf("\n(%d/%d completed)", done, len(items)))
	return strings.Join(lines, "\n")
}
