package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/core/notes"
)

func newNoteTestTool(t *testing.T) (Tool, *notes.Manager) {
	t.Helper()
	manager := notes.NewManager(t.TempDir())
	return NewNoteTool(manager), manager
}

// runNote executes the tool the way the runtime does and returns the visible text.
func runNote(t *testing.T, tool Tool, args map[string]interface{}) string {
	t.Helper()
	out, err := tool.Execute(context.Background(), args)
	if err != nil {
		t.Fatalf("execute %+v: %v", args, err)
	}
	return out
}

// TestNoteToolWritesTheSharedNotesDirectory asserts the agent edits the same
// Markdown files the Notes workbench reads, so nothing is stored twice.
func TestNoteToolWritesTheSharedNotesDirectory(t *testing.T) {
	tool, manager := newNoteTestTool(t)
	runNote(t, tool, map[string]interface{}{
		"action": "save", "title": "Release runbook", "summary": "how we ship",
		"tags": []interface{}{"ops"}, "content": "# Release\n\nRun make test.",
	})

	// The manager, not the tool, owns the on-disk format.
	items, err := manager.List(notes.SearchOptions{Query: "release"})
	if err != nil || len(items) != 1 {
		t.Fatalf("manager did not see the agent note: %+v %v", items, err)
	}
	if items[0].Title != "Release runbook" || !strings.Contains(items[0].Content, "make test") {
		t.Fatalf("note content lost: %+v", items[0])
	}
	if len(items[0].Tags) != 1 || items[0].Tags[0] != "ops" {
		t.Fatalf("note tags lost: %+v", items[0])
	}
}

// TestNoteToolAppendKeepsExistingBody pins append semantics: it must extend the
// current note rather than replace it.
func TestNoteToolAppendKeepsExistingBody(t *testing.T) {
	tool, manager := newNoteTestTool(t)
	runNote(t, tool, map[string]interface{}{"action": "save", "title": "Decisions", "content": "first decision"})
	items, err := manager.List(notes.SearchOptions{})
	if err != nil || len(items) != 1 {
		t.Fatalf("seed note: %+v %v", items, err)
	}
	id := items[0].ID
	runNote(t, tool, map[string]interface{}{"action": "append", "id": id, "content": "second decision"})

	current, err := manager.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(current.Content, "first decision") || !strings.Contains(current.Content, "second decision") {
		t.Fatalf("append must keep the original body: %q", current.Content)
	}
	if strings.Count(current.Content, "second decision") != 1 {
		t.Fatalf("append duplicated content: %q", current.Content)
	}
}

// TestNoteToolListCapsAndSearches keeps the tool output bounded.
func TestNoteToolListCapsAndSearches(t *testing.T) {
	tool, _ := newNoteTestTool(t)
	for _, title := range []string{"alpha one", "alpha two", "beta one"} {
		runNote(t, tool, map[string]interface{}{"action": "save", "title": title, "content": "body of " + title})
	}
	limited := runNote(t, tool, map[string]interface{}{"action": "list", "query": "alpha", "limit": 1})
	if !strings.Contains(limited, `"count":2`) || !strings.Contains(limited, `"returned":1`) {
		t.Fatalf("list must report match count and returned count: %s", limited)
	}
	if strings.Contains(limited, "beta one") {
		t.Fatalf("query must filter unrelated notes: %s", limited)
	}
	huge := runNote(t, tool, map[string]interface{}{"action": "list", "limit": 100000})
	if !strings.Contains(huge, `"returned":3`) {
		t.Fatalf("expected all three notes, got %s", huge)
	}
}

// TestNoteToolRejectsIncompleteMutations keeps failures explicit rather than
// silently creating empty notes.
func TestNoteToolRejectsIncompleteMutations(t *testing.T) {
	tool, _ := newNoteTestTool(t)
	cases := []map[string]interface{}{
		{"action": "get"},
		{"action": "append", "content": "no id"},
		{"action": "append", "id": "x"},
		{"action": "save", "content": "no title"},
		{"action": "save", "title": "no body"},
		{"action": "delete"},
		{"action": "explode"},
	}
	for _, args := range cases {
		if _, err := tool.Execute(context.Background(), args); err == nil {
			t.Fatalf("expected %+v to be rejected", args)
		}
	}
}

// TestNoteToolNilStoreFailsLoudly covers a session built without note storage.
func TestNoteToolNilStoreFailsLoudly(t *testing.T) {
	tool := NewNoteTool(nil)
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"action": "list"}); err == nil {
		t.Fatal("expected an error without note storage")
	}
}
