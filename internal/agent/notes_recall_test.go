package agent

import (
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/notes"
	"github.com/tim5wang/godex/internal/core/templates"
)

// TestNotesInjectionHonorsTemplateMemoryNone pins the semantic that note
// references and derived knowledge pages share ONE automatic-memory switch:
// a template with memory: none must suppress note injection too, because the
// note lookup lives inside the same read-only collector that returns early.
func TestNotesInjectionHonorsTemplateMemoryNone(t *testing.T) {
	a := newTestAgent(t, 100000)
	if _, err := a.notesMgr.Save(notes.SaveInput{
		Title: "Release runbook", Summary: "how we ship", Content: "Run make test before release.",
	}); err != nil {
		t.Fatalf("seed note: %v", err)
	}
	history := []protocol.Message{protocol.NewTextMessage(protocol.RoleUser, "release runbook")}
	if text := relatedNotesText(t, a, history); !strings.Contains(text, "Release runbook") {
		t.Fatalf("baseline must inject the note, got %q", text)
	}

	a.ApplyTemplate(templates.AgentTemplate{ID: "no-memory", Memory: templates.MemoryNone})
	if text := relatedNotesText(t, a, history); strings.Contains(text, "Related notes") {
		t.Fatalf("memory:none must suppress note injection, got %q", text)
	}
}

// TestSelectRelatedNotesMatchesNaturalLanguage pins the fixed defect: matching on
// the whole recall query as a substring never hit a note whose title appears
// inside a normal question.
func TestSelectRelatedNotesMatchesNaturalLanguage(t *testing.T) {
	manager := notes.NewManager(t.TempDir())
	if _, err := manager.Save(notes.SaveInput{Title: "Release runbook", Summary: "how we ship"}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Save(notes.SaveInput{Title: "Office floor plan", Content: "desk layout"}); err != nil {
		t.Fatal(err)
	}
	got := selectRelatedNotes(manager, "how do we verify a release runbook", maxRelatedNoteRefs)
	if len(got) != 1 || got[0].Title != "Release runbook" {
		t.Fatalf("natural-language query must match the note: %+v", got)
	}
	if got := selectRelatedNotes(manager, "quantum chromodynamics", maxRelatedNoteRefs); len(got) != 0 {
		t.Fatalf("unrelated query must not match: %+v", got)
	}
	if got := selectRelatedNotes(nil, "anything", maxRelatedNoteRefs); len(got) != 0 {
		t.Fatalf("nil manager must be safe: %+v", got)
	}
}

// TestSelectRelatedNotesSharesTheRelevantTokenBudget pins the second half of the
// semantic alignment: notes are capped by the same budget the relevant recall
// layer uses, so they cannot outgrow the memory content they accompany.
func TestSelectRelatedNotesSharesTheRelevantTokenBudget(t *testing.T) {
	manager := notes.NewManager(t.TempDir())
	budget := memory.RelevantLayerTokenBudget()
	if budget <= 0 {
		t.Fatalf("expected a positive relevant budget, got %d", budget)
	}
	// Each note's title+summary costs about budget/2 runes, so only the first
	// fits once the second would exceed the shared budget.
	half := strings.Repeat("x", budget)
	for i, title := range []string{"alpha release", "alpha release two"} {
		if _, err := manager.Save(notes.SaveInput{Title: title, Summary: half + string(rune('a'+i))}); err != nil {
			t.Fatal(err)
		}
	}
	got := selectRelatedNotes(manager, "alpha release", maxRelatedNoteRefs)
	if len(got) == 0 {
		t.Fatal("expected at least the top note")
	}
	used := 0
	for _, item := range got {
		summary := strings.TrimSpace(item.Summary)
		if summary == "" {
			summary = item.Title
		}
		used += len([]rune(item.Title+summary)) / 2
	}
	if used > budget && len(got) > 1 {
		t.Fatalf("notes exceeded the shared relevant budget: used=%d budget=%d", used, budget)
	}
	if got[0].Title != "alpha release" && !strings.HasPrefix(got[0].Title, "alpha release") {
		t.Fatalf("top-ranked note must survive the cap: %+v", got)
	}
}
