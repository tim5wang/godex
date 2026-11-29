package workcontextmemory

import (
	"strings"
	"testing"
	"time"
)

// TestRenderPagesBacklinksResolveIncomingLinks covers the navigation direction
// that links cannot express: a page that never declares a link still shows the
// siblings that point at it.
func TestRenderPagesBacklinksResolveIncomingLinks(t *testing.T) {
	pages := []Representation{
		{ID: "a", Kind: "topic", Title: "Release runbook", Content: "top body", SourceFactIDs: []string{"f1"}},
		{ID: "b", Kind: "topic", Title: "Rollback Steps", Content: "sibling body", SourceFactIDs: []string{"f2"},
			Links: []string{"Release runbook"}},
	}
	rendered := renderPages(pages[:1], pages)
	if !strings.Contains(rendered, "<- referenced by: Rollback Steps") {
		t.Fatalf("expected backlink from linking sibling, got %q", rendered)
	}
	if strings.Contains(rendered, "sibling body") {
		t.Fatalf("backlink must not copy sibling prose: %q", rendered)
	}
	// A page linking to itself must not become its own backlink.
	self := []Representation{{ID: "s", Kind: "topic", Title: "Self", Content: "x", SourceFactIDs: []string{"f"}, Links: []string{"Self"}}}
	if rendered := renderPages(self, self); strings.Contains(rendered, "referenced by") {
		t.Fatalf("self link must not produce a backlink: %q", rendered)
	}
}

// TestRenderPagesDeduplicatesAndCapsNavigation keeps the prompt fragment small
// even when pages are densely cross-linked.
func TestRenderPagesDeduplicatesAndCapsNavigation(t *testing.T) {
	pool := []Representation{
		{ID: "a", Kind: "topic", Title: "A", Content: "a", SourceFactIDs: []string{"f"},
			Links: []string{"B", "B", " C ", "D", "E"}},
		{ID: "b", Kind: "topic", Title: "B", Content: "b", SourceFactIDs: []string{"f"}},
		{ID: "c", Kind: "topic", Title: "C", Content: "c", SourceFactIDs: []string{"f"}},
		{ID: "d", Kind: "topic", Title: "D", Content: "d", SourceFactIDs: []string{"f"}},
		{ID: "e", Kind: "topic", Title: "E", Content: "e", SourceFactIDs: []string{"f"}},
	}
	rendered := renderPages(pool[:1], pool)
	if strings.Count(rendered, "B") > 2 {
		t.Fatalf("duplicate link rendered more than once: %q", rendered)
	}
	if !strings.Contains(rendered, "-> related pages: B, C") {
		t.Fatalf("expected first two distinct links in order, got %q", rendered)
	}
	if strings.Contains(rendered, "-> related pages: B, C, D") {
		t.Fatalf("navigation must stay capped at %d titles: %q", maxRenderedLinks, rendered)
	}
}

// TestBudgetGrantsExtraPageOnlyForRecentUse pins the replacement for a
// confirmed-state promotion path: recency of use, never a trust label.
func TestBudgetGrantsExtraPageOnlyForRecentUse(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	fresh := []Representation{{ID: "a", LastReferencedAt: now.Add(-time.Hour).UTC().Format(time.RFC3339Nano)}}
	stale := []Representation{{ID: "b", LastReferencedAt: now.Add(-30 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)}}
	never := []Representation{{ID: "c"}}
	if got := (PromptPageBudget{}).withRecentUsageBonus(fresh, now).MaxPages; got != defaultKnowledgePageMaxPages+1 {
		t.Fatalf("recent use should earn one extra slot, got %d", got)
	}
	for name, items := range map[string][]Representation{"stale": stale, "never": never} {
		if got := (PromptPageBudget{}).withRecentUsageBonus(items, now).MaxPages; got != defaultKnowledgePageMaxPages {
			t.Fatalf("%s usage must keep the default cap, got %d", name, got)
		}
	}
	// An explicit caller cap is respected rather than widened.
	if got := (PromptPageBudget{MaxPages: 1}).withRecentUsageBonus(fresh, now).MaxPages; got != 1 {
		t.Fatalf("explicit cap must not be widened, got %d", got)
	}
}

// TestCapPageTokensKeepsTopPageUnderPressure asserts a long top-ranked page is
// never starved out by the byte budget.
func TestCapPageTokensKeepsTopPageUnderPressure(t *testing.T) {
	huge := Representation{ID: "a", Title: strings.Repeat("x", 4000), Content: "body"}
	small := Representation{ID: "b", Title: "b", Content: "small"}
	got := capPageTokens([]Representation{huge, small}, 10)
	if len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("top page must survive the byte cap, got %+v", got)
	}
	if got := capPageTokens([]Representation{small, small}, 0); len(got) != 2 {
		t.Fatalf("no byte cap must keep every page, got %+v", got)
	}
}
