package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/domain/todo"
	"github.com/tim5wang/godex/internal/platform/localstore"
)

func TestTodoWriteToolReplacesEntireList(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	if _, err := manager.Add("old item", "old item"); err != nil {
		t.Fatalf("seed todo: %v", err)
	}

	tool := NewTodoWriteTool(manager)
	if tool.Name() != "todo_write" {
		t.Fatalf("expected snake_case tool name, got %q", tool.Name())
	}
	result, err := tool.Execute(context.Background(), map[string]interface{}{
		"items": []interface{}{
			map[string]interface{}{"content": "first", "status": "completed", "active_form": "first"},
			map[string]interface{}{"content": "second", "status": "in_progress", "active_form": "working second"},
		},
	})
	if err != nil {
		t.Fatalf("todo write execute: %v", err)
	}

	items := manager.List()
	if len(items) != 2 {
		t.Fatalf("expected 2 todos after replace, got %d", len(items))
	}
	if items[0].ID != 1 || items[1].ID != 2 {
		t.Fatalf("expected sequential ids after replace, got %+v", items)
	}
	if items[0].Status != todo.StatusCompleted || items[1].Status != todo.StatusInProgress {
		t.Fatalf("unexpected statuses after replace: %+v", items)
	}
	if strings.Contains(result, "old item") {
		t.Fatalf("expected old todo to be replaced, got %q", result)
	}
	if !strings.Contains(result, "[x] first") || !strings.Contains(result, "[>] second <- working second") {
		t.Fatalf("expected rendered replacement todos, got %q", result)
	}
}

func TestTodoWriteToolAcceptsTodosAlias(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	tool := NewTodoWriteTool(manager)

	result, err := tool.Execute(context.Background(), map[string]interface{}{
		"todos": []interface{}{
			map[string]interface{}{"content": "alias item", "status": "in_progress", "active_form": "Working alias item"},
		},
	})
	if err != nil {
		t.Fatalf("todo write execute with todos alias: %v", err)
	}
	if !strings.Contains(result, "[>] alias item <- Working alias item") {
		t.Fatalf("expected alias todo to render, got %q", result)
	}
}

func TestTodoWriteToolAcceptsJSONStringArray(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	tool := NewTodoWriteTool(manager)

	result, err := tool.Execute(context.Background(), map[string]interface{}{
		"items": `[{"content":"json item","status":"pending","active_form":"Adding json item"}]`,
	})
	if err != nil {
		t.Fatalf("todo write execute with JSON string array: %v", err)
	}
	if !strings.Contains(result, "[ ] json item") {
		t.Fatalf("expected JSON string todo to render, got %q", result)
	}
}

// --- incremental ops ---------------------------------------------------------

func seedTodos(t *testing.T, manager *todo.Manager, contents ...string) {
	t.Helper()
	items := make([]todo.Item, 0, len(contents))
	for _, content := range contents {
		items = append(items, todo.Item{
			Content:    content,
			Status:     todo.StatusPending,
			ActiveForm: content,
		})
	}
	if _, err := manager.Replace(items); err != nil {
		t.Fatalf("seed todos: %v", err)
	}
}

// TestTodoWriteOpsChangesStatusWithoutResendingContent is the core acceptance
// case: flipping one entry must not require restating the other entries.
func TestTodoWriteOpsChangesStatusWithoutResendingContent(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	seedTodos(t, manager, "first", "second", "third")
	tool := NewTodoWriteTool(manager)

	result, err := tool.Execute(context.Background(), map[string]interface{}{
		"ops": []interface{}{
			map[string]interface{}{"index": 1, "status": "completed"},
			map[string]interface{}{"index": 2, "status": "in_progress"},
		},
	})
	if err != nil {
		t.Fatalf("todo write ops: %v", err)
	}

	items := manager.List()
	if len(items) != 3 {
		t.Fatalf("expected 3 items after status ops, got %d", len(items))
	}
	if items[0].Status != todo.StatusCompleted || items[1].Status != todo.StatusInProgress || items[2].Status != todo.StatusPending {
		t.Fatalf("unexpected statuses after ops: %+v", items)
	}
	// Content must survive an op that never mentioned it.
	if items[0].Content != "first" || items[1].Content != "second" || items[2].Content != "third" {
		t.Fatalf("content must be preserved by status-only ops, got %+v", items)
	}
	if !strings.Contains(result, "1. [x] first") || !strings.Contains(result, "2. [>] second <- second") {
		t.Fatalf("expected indexed render after ops, got %q", result)
	}
}

func TestTodoWriteOpsAppendsWithIndexZeroAndOmittedIndex(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	seedTodos(t, manager, "first")
	tool := NewTodoWriteTool(manager)

	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"ops": []interface{}{
			map[string]interface{}{"index": 0, "content": "appended explicit zero", "active_form": "appending"},
		},
	}); err != nil {
		t.Fatalf("append with index 0: %v", err)
	}
	// An omitted index must mean append, not "patch item 1".
	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"ops": []interface{}{
			map[string]interface{}{"content": "appended omitted index"},
		},
	}); err != nil {
		t.Fatalf("append with omitted index: %v", err)
	}

	items := manager.List()
	if len(items) != 3 {
		t.Fatalf("expected 3 items after two appends, got %d (%+v)", len(items), items)
	}
	if items[1].Content != "appended explicit zero" || items[2].Content != "appended omitted index" {
		t.Fatalf("unexpected append order: %+v", items)
	}
	// ActiveForm defaults to content, matching the full-list path.
	if items[2].ActiveForm != "appended omitted index" {
		t.Fatalf("expected active_form to default to content, got %q", items[2].ActiveForm)
	}
	if items[1].ActiveForm != "appending" {
		t.Fatalf("expected explicit active_form to win, got %q", items[1].ActiveForm)
	}
	// Renumbering keeps ID in sync with the printed position.
	for i, item := range items {
		if item.ID != i+1 {
			t.Fatalf("expected id==position after append, item %d has id %d", i, item.ID)
		}
	}
}

func TestTodoWriteOpsRemovesItemAndRenumbers(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	seedTodos(t, manager, "keep one", "drop me", "keep three")
	tool := NewTodoWriteTool(manager)

	result, err := tool.Execute(context.Background(), map[string]interface{}{
		"ops": []interface{}{
			map[string]interface{}{"index": 2, "remove": true},
		},
	})
	if err != nil {
		t.Fatalf("remove op: %v", err)
	}

	items := manager.List()
	if len(items) != 2 {
		t.Fatalf("expected 2 items after removal, got %d (%+v)", len(items), items)
	}
	if items[0].Content != "keep one" || items[1].Content != "keep three" {
		t.Fatalf("unexpected surviving items: %+v", items)
	}
	if items[0].ID != 1 || items[1].ID != 2 {
		t.Fatalf("expected renumbering after removal, got %+v", items)
	}
	if strings.Contains(result, "drop me") {
		t.Fatalf("removed item must not be rendered, got %q", result)
	}
	if !strings.Contains(result, "2. [ ] keep three") {
		t.Fatalf("expected keep three at position 2, got %q", result)
	}
}

func TestTodoWriteOpsEditsContentAndActiveForm(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	seedTodos(t, manager, "old text")
	tool := NewTodoWriteTool(manager)

	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"ops": []interface{}{
			map[string]interface{}{"index": 1, "content": "new text", "active_form": "editing text"},
		},
	}); err != nil {
		t.Fatalf("content edit op: %v", err)
	}

	items := manager.List()
	if len(items) != 1 || items[0].Content != "new text" || items[0].ActiveForm != "editing text" {
		t.Fatalf("expected content and active_form to be updated, got %+v", items)
	}
}

// TestTodoWriteOpsAbortsWholeCallOnOutOfRangeIndex asserts atomicity: a bad
// index in the middle of a batch must leave the list exactly as it was.
func TestTodoWriteOpsAbortsWholeCallOnOutOfRangeIndex(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	seedTodos(t, manager, "alpha", "beta")
	tool := NewTodoWriteTool(manager)

	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"ops": []interface{}{
			map[string]interface{}{"index": 1, "status": "completed"},
			map[string]interface{}{"index": 9, "status": "completed"},
		},
	})
	if err == nil {
		t.Fatalf("expected out-of-range index to abort the call")
	}
	if !strings.Contains(err.Error(), "out of range") {
		t.Fatalf("expected out-of-range diagnostic, got %v", err)
	}

	items := manager.List()
	if items[0].Status != todo.StatusPending || items[1].Status != todo.StatusPending {
		t.Fatalf("expected list untouched after aborted batch, got %+v", items)
	}
}

func TestTodoWriteRejectsItemsAndOpsTogether(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	seedTodos(t, manager, "alpha")
	tool := NewTodoWriteTool(manager)

	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"items": []interface{}{
			map[string]interface{}{"content": "replaced", "status": "pending", "active_form": "replaced"},
		},
		"ops": []interface{}{
			map[string]interface{}{"index": 1, "status": "completed"},
		},
	})
	if err == nil {
		t.Fatalf("expected a mixed items+ops call to be rejected")
	}
	if !strings.Contains(err.Error(), "not both") {
		t.Fatalf("expected not-both diagnostic, got %v", err)
	}
	// The call must not have applied either form.
	if items := manager.List(); len(items) != 1 || items[0].Content != "alpha" || items[0].Status != todo.StatusPending {
		t.Fatalf("expected list untouched after rejected mixed call, got %+v", items)
	}
}

func TestTodoWriteOpsEmptyForms(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	seedTodos(t, manager, "alpha")
	tool := NewTodoWriteTool(manager)

	// ops: [] falls through to the full-list path, which has no items.
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"ops": []interface{}{}}); err == nil {
		t.Fatalf("expected empty ops to be rejected")
	}
	// Removing the last item leaves an empty but valid list.
	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"ops": []interface{}{map[string]interface{}{"index": 1, "remove": true}},
	}); err != nil {
		t.Fatalf("removing the last item: %v", err)
	}
	if got := len(manager.List()); got != 0 {
		t.Fatalf("expected empty list after removing the only item, got %d", got)
	}
	if got := manager.Render(); got != "No todos." {
		t.Fatalf("expected empty render, got %q", got)
	}
	// An empty list can then be rebuilt incrementally.
	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"ops": []interface{}{map[string]interface{}{"content": "rebuilt"}},
	}); err != nil {
		t.Fatalf("append onto an empty list: %v", err)
	}
	if items := manager.List(); len(items) != 1 || items[0].ID != 1 {
		t.Fatalf("expected a single renumbered item, got %+v", items)
	}
}

func TestTodoWriteOpsConstraintErrors(t *testing.T) {
	cases := []struct {
		name    string
		ops     []interface{}
		wantErr string
	}{
		{
			name: "two in_progress",
			ops: []interface{}{
				map[string]interface{}{"index": 1, "status": "in_progress"},
				map[string]interface{}{"index": 2, "status": "in_progress"},
			},
			wantErr: "only one in_progress allowed",
		},
		{
			name:    "invalid status",
			ops:     []interface{}{map[string]interface{}{"index": 1, "status": "blocked"}},
			wantErr: "invalid status",
		},
		{
			name:    "negative index",
			ops:     []interface{}{map[string]interface{}{"index": -1, "status": "completed"}},
			wantErr: "index must be >= 0",
		},
		{
			name:    "op with no fields",
			ops:     []interface{}{map[string]interface{}{"index": 1}},
			wantErr: "needs status, content, active_form or remove",
		},
		{
			name:    "remove without index",
			ops:     []interface{}{map[string]interface{}{"remove": true}},
			wantErr: "remove needs an index",
		},
		{
			name:    "append without content",
			ops:     []interface{}{map[string]interface{}{"index": 0, "status": "pending"}},
			wantErr: "append needs content",
		},
		{
			name:    "blank content on append",
			ops:     []interface{}{map[string]interface{}{"content": "   "}},
			wantErr: "content required",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manager := localstore.NewTodoManager(t.TempDir())
			seedTodos(t, manager, "alpha", "beta")
			tool := NewTodoWriteTool(manager)
			_, err := tool.Execute(context.Background(), map[string]interface{}{"ops": tc.ops})
			if err == nil {
				t.Fatalf("expected an error for %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected %q in error, got %v", tc.wantErr, err)
			}
			if items := manager.List(); len(items) != 2 {
				t.Fatalf("expected list untouched after rejected op, got %+v", items)
			}
		})
	}
}

func TestTodoWriteOpsRejectsAppendPastMax(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	seedTodos(t, manager, "a", "b", "c")
	tool := NewTodoWriteTool(manager)

	ops := make([]interface{}, 0, 18)
	for i := 0; i < 18; i++ {
		ops = append(ops, map[string]interface{}{"content": "extra"})
	}
	_, err := tool.Execute(context.Background(), map[string]interface{}{"ops": ops})
	if err == nil {
		t.Fatalf("expected the append batch to exceed the item ceiling")
	}
	if !strings.Contains(err.Error(), "max 20 todos allowed") {
		t.Fatalf("expected max-items diagnostic, got %v", err)
	}
	if items := manager.List(); len(items) != 3 {
		t.Fatalf("expected list untouched, got %d items", len(items))
	}
}

func TestTodoWriteOpsRejectsTooManyOps(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	seedTodos(t, manager, "alpha")
	tool := NewTodoWriteTool(manager)

	ops := make([]interface{}, 0, 21)
	for i := 0; i < 21; i++ {
		ops = append(ops, map[string]interface{}{"index": 1, "status": "pending"})
	}
	_, err := tool.Execute(context.Background(), map[string]interface{}{"ops": ops})
	if err == nil || !strings.Contains(err.Error(), "max 20 ops per call") {
		t.Fatalf("expected max-ops diagnostic, got %v", err)
	}
}

// TestTodoWriteDescriptionDocumentsBothForms guard-rails the prompt contract:
// the tool only helps if the model is told which form to reach for.
func TestTodoWriteDescriptionDocumentsBothForms(t *testing.T) {
	manager := localstore.NewTodoManager(t.TempDir())
	tool := NewTodoWriteTool(manager)
	description := tool.Description()
	// Case-insensitive: the guard is that both forms are documented, not how
	// the sentence is capitalized.
	lowered := strings.ToLower(description)
	for _, want := range []string{"ops", "items", "never both", "index", "remove", "append"} {
		if !strings.Contains(lowered, want) {
			t.Fatalf("expected description to mention %q, got %q", want, description)
		}
	}
	schema := tool.Spec().InputSchema
	properties, ok := schema["properties"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected schema properties, got %#v", schema["properties"])
	}
	if _, ok := properties["ops"]; !ok {
		t.Fatalf("expected ops in schema, got %#v", properties)
	}
	if _, ok := properties["items"]; !ok {
		t.Fatalf("expected items to stay in schema for backward compatibility, got %#v", properties)
	}
}
