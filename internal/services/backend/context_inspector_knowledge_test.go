package backend

import (
	"context"
	"testing"

	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/services/workcontextmemory"
)

// TestContextInspectorPreviewsKnowledgePages covers the gap that made derived
// pages invisible in the UI: the injected page IDs only ever travelled in the
// capture-only ContextSources field, so the Inspector could not show them.
func TestContextInspectorPreviewsKnowledgePages(t *testing.T) {
	s := newTestService(newTestConfig(t), &stubCaller{})
	defer s.CloseWorkContexts()
	c := createDesktopTest(t, s, "knowledge pages")
	f := confirmedDesktopFact(t, s, c.ID)
	session := linkDesktopTest(t, s, c.ID, "knowledge pages")
	store, _ := s.WorkContexts()
	if _, err := workcontextmemory.New(store).Save(context.Background(), desktopTestScope(), c.ID, workcontextmemory.Input{
		Kind: "learning", Title: "Verification lesson", Content: "Run make test before release",
		Trigger: "before a release", ValidatedMethod: "run make test",
		SourceFactIDs: []string{f.ID},
	}); err != nil {
		t.Fatal(err)
	}
	session.agent.AddMessage("How should I verify a release?")

	preview, err := s.ContextInspector(desktopOwnerContext(), session.id)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.KnowledgePages) != 1 {
		t.Fatalf("expected the matched page to be previewed, got %+v", preview.KnowledgePages)
	}
	page := preview.KnowledgePages[0]
	if page.Title != "Verification lesson" || page.Kind != "learning" || page.ValidatedMethod != "run make test" {
		t.Fatalf("page fields lost: %+v", page)
	}
	if len(page.SourceFactIDs) != 1 || page.SourceFactIDs[0] != f.ID {
		t.Fatalf("page must keep its provenance: %+v", page)
	}
	// A preview must not count as an injection: reading the Inspector cannot
	// promote a page or change what the next turn would send.
	if page.LastReferencedAt != "" {
		t.Fatalf("inspector preview recorded usage: %+v", page)
	}
}

// TestContextInspectorKnowledgePagesStayQueryMatchedAndIsolated pins the two
// boundaries: an unrelated query must not leak pages, and another owner must not
// see the desktop at all.
func TestContextInspectorKnowledgePagesStayQueryMatchedAndIsolated(t *testing.T) {
	s := newTestService(newTestConfig(t), &stubCaller{})
	defer s.CloseWorkContexts()
	c := createDesktopTest(t, s, "knowledge isolation")
	f := confirmedDesktopFact(t, s, c.ID)
	session := linkDesktopTest(t, s, c.ID, "knowledge isolation")
	store, _ := s.WorkContexts()
	if _, err := workcontextmemory.New(store).Save(context.Background(), desktopTestScope(), c.ID, workcontextmemory.Input{
		Kind: "topic", Title: "Release runbook", Content: "Shipping steps",
		SourceFactIDs: []string{f.ID},
	}); err != nil {
		t.Fatal(err)
	}

	session.agent.AddMessage("what is the weather today")
	preview, err := s.ContextInspector(desktopOwnerContext(), session.id)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.KnowledgePages) != 0 {
		t.Fatalf("unrelated query injected pages: %+v", preview.KnowledgePages)
	}

	other := memory.WithOwner(context.Background(), memory.Owner{TenantID: "tenant", UserID: "bob"})
	if _, err := s.ContextInspector(other, session.id); err == nil {
		t.Fatal("inspector crossed session owners")
	}
}
