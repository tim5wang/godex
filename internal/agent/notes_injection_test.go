package agent

import (
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/notes"
)

// TestDesktopSessionSeesRelatedNotes pins the fix for the exclusion that hid
// notes from every work-desktop session: the note lookup used to require an
// empty memoryScopeKey, but desktop-bound sessions use a "desktop:" scope.
func TestDesktopSessionSeesRelatedNotes(t *testing.T) {
	a := newTestAgent(t, 100000)
	if _, err := a.notesMgr.Save(notes.SaveInput{
		Title: "Release runbook", Summary: "how we ship", Content: "Run make test before release.",
	}); err != nil {
		t.Fatalf("seed note: %v", err)
	}

	history := []protocol.Message{protocol.NewTextMessage(protocol.RoleUser, "how do we verify a release runbook")}
	if noteText := relatedNotesText(t, a, history); !strings.Contains(noteText, "Related notes") {
		t.Fatalf("note must be visible without a desktop binding, got %q", noteText)
	}

	// A desktop-bound session previously got nothing here.
	a.mu.Lock()
	a.memoryScopeKey = "desktop:tenant:owner:context:memory:strategy"
	a.mu.Unlock()
	noteText := relatedNotesText(t, a, history)
	if !strings.Contains(noteText, "Related notes") || !strings.Contains(noteText, "Release runbook") {
		t.Fatalf("desktop session must still see related notes, got %q", noteText)
	}
}

// TestDeskSessionNotesSkipUnrelatedQueries keeps the note lookup query-matched:
// notes are not dumped into every turn.
func TestDeskSessionNotesSkipUnrelatedQueries(t *testing.T) {
	a := newTestAgent(t, 100000)
	if _, err := a.notesMgr.Save(notes.SaveInput{
		Title: "Release runbook", Content: "Run make test before release.",
	}); err != nil {
		t.Fatalf("seed note: %v", err)
	}
	a.mu.Lock()
	a.memoryScopeKey = "desktop:tenant:owner:context:memory:strategy"
	a.mu.Unlock()
	history := []protocol.Message{protocol.NewTextMessage(protocol.RoleUser, "what is the weather today")}
	if noteText := relatedNotesText(t, a, history); strings.Contains(noteText, "Release runbook") {
		t.Fatalf("unrelated query must not inject a note, got %q", noteText)
	}
}

// TestNotesInjectionSurvivesEmptyMemoryLayer covers the early return that used
// to skip the note lookup whenever identity/core/relevant were all empty.
func TestNotesInjectionSurvivesEmptyMemoryLayer(t *testing.T) {
	a := newTestAgent(t, 100000)
	if _, err := a.notesMgr.Save(notes.SaveInput{
		Title: "Deploy checklist", Summary: "shipping steps", Content: "Deploy checklist body",
	}); err != nil {
		t.Fatalf("seed note: %v", err)
	}
	history := []protocol.Message{protocol.NewTextMessage(protocol.RoleUser, "deploy checklist")}
	messages, layers, err := a.collectMemoryMessagesReadOnly(history)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(layers.Identity)+len(layers.Core)+len(layers.Relevant) != 0 {
		t.Skipf("fixture unexpectedly produced memory layers: %+v", layers)
	}
	if len(messages) == 0 || !strings.Contains(protocol.MessageText(messages[0]), "Deploy checklist") {
		t.Fatalf("note must survive an empty memory layer, got %+v", messages)
	}
}

// relatedNotesText returns the note reference fragment from memory recall.
func relatedNotesText(t *testing.T, a *Agent, history []protocol.Message) string {
	t.Helper()
	messages, _, err := a.collectMemoryMessagesReadOnly(history)
	if err != nil {
		t.Fatalf("collect memory messages: %v", err)
	}
	text := ""
	for _, msg := range messages {
		text += protocol.MessageText(msg)
	}
	return text
}
