package workcontextmemory

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

// seedRepresentationDesk creates a desktop with one fact so pages can cite it.
func seedRepresentationDesk(t *testing.T) (context.Context, *workcontext.Store, workcontext.Scope, string, func()) {
	t.Helper()
	ctx := context.Background()
	base, err := workcontext.Open(filepath.Join(t.TempDir(), "work.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	desk, err := base.Create(ctx, scope, workcontext.ContextInput{Title: "desk"})
	if err != nil {
		base.Close()
		t.Fatal(err)
	}
	return ctx, base, scope, desk.ID, func() { base.Close() }
}

func seedRepresentationFact(t *testing.T, ctx context.Context, base *workcontext.Store, scope workcontext.Scope, deskID string) workcontext.Fact {
	t.Helper()
	fact, err := base.CreateFact(ctx, scope, deskID, workcontext.FactInput{
		Title: "source", Content: "verified", Kind: "fact",
		Scope: `{"env":"test"}`, Source: "fixture://source", ObservedAt: "2026-01-01T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	return fact
}

func TestRecallRanksPagesByRelevanceNotSubstringCount(t *testing.T) {
	ctx, base, scope, deskID, done := seedRepresentationDesk(t)
	defer done()
	store := New(base)
	fact := seedRepresentationFact(t, ctx, base, scope, deskID)
	save := func(kind, title, content string, links []string) Representation {
		t.Helper()
		page, err := store.Save(ctx, scope, deskID, Input{Kind: kind, Title: title, Content: content, SourceFactIDs: []string{fact.ID}, Links: links})
		if err != nil {
			t.Fatalf("save %q: %v", title, err)
		}
		return page
	}
	// The focused page mentions the topic in its title and body; the noisy page
	// repeats the same words many times without being about the topic.
	focused := save("topic", "Release rollback procedure", "Rollback steps for the release pipeline.", nil)
	save("topic", "Unrelated dashboard", "release release release dashboard widget rollback rollback notes unrelated filler", nil)
	save("topic", "Office floor plan", "Desk layout and seating arrangement.", nil)

	recalled, err := store.Recall(ctx, scope, deskID, "release rollback procedure", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(recalled) == 0 || recalled[0].ID != focused.ID {
		t.Fatalf("expected focused page first, got %+v", recalled)
	}
	for _, page := range recalled {
		if page.Title == "Office floor plan" {
			t.Fatalf("unrelated page must not be recalled: %+v", recalled)
		}
	}
}

func TestRecallMatchesChineseQueryAndReturnsNothingWithoutTerms(t *testing.T) {
	ctx, base, scope, deskID, done := seedRepresentationDesk(t)
	defer done()
	store := New(base)
	fact := seedRepresentationFact(t, ctx, base, scope, deskID)
	page, err := store.Save(ctx, scope, deskID, Input{Kind: "topic", Title: "发布流程", Content: "发布前必须跑完整测试套件", SourceFactIDs: []string{fact.ID}})
	if err != nil {
		t.Fatal(err)
	}
	recalled, err := store.Recall(ctx, scope, deskID, "发布流程", 3)
	if err != nil || len(recalled) != 1 || recalled[0].ID != page.ID {
		t.Fatalf("chinese recall: %+v %v", recalled, err)
	}
	if recalled, err := store.Recall(ctx, scope, deskID, "", 3); err != nil || len(recalled) != 0 {
		t.Fatalf("empty query must not auto-load pages: %+v %v", recalled, err)
	}
	if recalled, err := store.Recall(ctx, scope, deskID, "quantum chromodynamics lattice", 3); err != nil || len(recalled) != 0 {
		t.Fatalf("no-answer query must stay empty: %+v %v", recalled, err)
	}
}

func TestRenderPagesAddsOneHopNavigationWithoutSiblingProse(t *testing.T) {
	pages := []Representation{
		{ID: "a", Kind: "topic", Title: "Release runbook", Content: "top page body", SourceFactIDs: []string{"f1"},
			Links: []string{"  Rollback Steps  ", "Missing Page", "Release Runbook", "Storage Layout"}},
		{ID: "b", Kind: "topic", Title: "Rollback Steps", Content: "SIBLING PROSE MUST NOT LEAK", SourceFactIDs: []string{"f2"}},
		{ID: "c", Kind: "topic", Title: "Storage Layout", Content: "other sibling prose", SourceFactIDs: []string{"f3"}},
	}
	rendered := renderPages(pages[:1], pages)
	if !strings.Contains(rendered, "-> related pages: Rollback Steps, Storage Layout") {
		t.Fatalf("expected resolved sibling titles, got %q", rendered)
	}
	if strings.Contains(rendered, "SIBLING PROSE MUST NOT LEAK") || strings.Contains(rendered, "other sibling prose") {
		t.Fatalf("sibling prose must not be copied: %q", rendered)
	}
	if strings.Contains(rendered, "Missing Page") {
		t.Fatalf("unresolved link must be skipped: %q", rendered)
	}
	if strings.Count(rendered, "Release runbook") != 1 {
		t.Fatalf("self link must not duplicate the selected page: %q", rendered)
	}
	// A selected page never appears as its own navigation target.
	rendered = renderPages(pages[:2], pages)
	if strings.Contains(rendered, "related pages: Rollback Steps") {
		t.Fatalf("selected sibling must not be navigated to again: %q", rendered)
	}
}

func TestSelectPromptPagesAttributesExactlyTheRenderedPages(t *testing.T) {
	ctx, base, scope, deskID, done := seedRepresentationDesk(t)
	defer done()
	store := New(base)
	fact := seedRepresentationFact(t, ctx, base, scope, deskID)
	page, err := store.Save(ctx, scope, deskID, Input{Kind: "topic", Title: "Deploy pipeline", Content: "Deploy pipeline overview", SourceFactIDs: []string{fact.ID}})
	if err != nil {
		t.Fatal(err)
	}
	resolved := SelectPromptPages(ctx, base, scope, deskID, "deploy pipeline", 2)
	if len(resolved.Pages) != 1 || len(resolved.Source.MemoryIDs) != 1 || resolved.Source.MemoryIDs[0] != page.ID {
		t.Fatalf("attribution must list the rendered page: %+v", resolved)
	}
	if !strings.Contains(resolved.Text, "Deploy pipeline overview") {
		t.Fatalf("text must carry the rendered page: %q", resolved.Text)
	}
	if resolved.Source.EstimatedTokens == 0 {
		t.Fatalf("attribution must estimate injected bytes: %+v", resolved.Source)
	}
	// Page prose never enters capture-only attribution.
	if strings.Contains(strings.Join(resolved.Source.MemoryIDs, ","), "Deploy pipeline overview") {
		t.Fatalf("attribution leaked page prose: %+v", resolved.Source)
	}
	empty := SelectPromptPages(ctx, base, scope, deskID, "no such topic here", 2)
	if len(empty.Pages) != 0 || empty.Text != "" || len(empty.Source.MemoryIDs) != 0 {
		t.Fatalf("no match must inject nothing: %+v", empty)
	}
}
