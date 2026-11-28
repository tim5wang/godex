package workcontextmemory

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

func TestRepresentationsRequireScopedFactsAndPersist(t *testing.T) {
	ctx := context.Background()
	base, err := workcontext.Open(filepath.Join(t.TempDir(), "work.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	desk, err := base.Create(ctx, scope, workcontext.ContextInput{Title: "desk"})
	if err != nil {
		t.Fatal(err)
	}
	fact, err := base.CreateFact(ctx, scope, desk.ID, workcontext.FactInput{Title: "source", Content: "verified", Kind: "fact", Scope: `{"env":"test"}`, Source: "fixture://source", ObservedAt: "2026-01-01T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	store := New(base)
	rep, err := store.Save(ctx, scope, desk.ID, Input{Kind: "topic", Title: "Topic", Content: "Derived synthesis", SourceFactIDs: []string{fact.ID}})
	if err != nil {
		t.Fatal(err)
	}
	recalled, err := store.Recall(ctx, scope, desk.ID, "derived synthesis", 2)
	if err != nil || len(recalled) != 1 || recalled[0].ID != rep.ID {
		t.Fatalf("recall: %+v %v", recalled, err)
	}
	items, err := store.List(ctx, scope, desk.ID, "Topic")
	if err != nil || len(items) != 1 || items[0].ID != rep.ID {
		t.Fatalf("list: %+v %v", items, err)
	}
	if err := store.RecordUsage(ctx, scope, desk.ID, []string{rep.ID}); err != nil {
		t.Fatal(err)
	}
	items, err = store.List(ctx, scope, desk.ID, "Topic")
	if err != nil || items[0].LastReferencedAt == "" {
		t.Fatalf("usage telemetry: %+v %v", items, err)
	}
	foreign := workcontext.Scope{TenantID: "tenant", OwnerID: "other"}
	if _, err := store.List(ctx, foreign, desk.ID, ""); err != workcontext.ErrNotFound {
		t.Fatalf("owner isolation failed: %v", err)
	}
	if err := store.RecordUsage(ctx, foreign, desk.ID, []string{rep.ID}); err != workcontext.ErrNotFound {
		t.Fatalf("foreign usage write: %v", err)
	}
	if _, err := store.Save(ctx, scope, desk.ID, Input{Kind: "learning", Title: "Run tests", Content: "Release procedure", SourceFactIDs: []string{fact.ID}}); err != ErrInvalid {
		t.Fatalf("learning without trigger/method: %v", err)
	}
	lesson, err := store.Save(ctx, scope, desk.ID, Input{
		Kind: "learning", Title: "Run tests", Content: "Release procedure",
		Trigger: "before publishing GoDex", FailureMode: "release from an untested tree",
		ValidatedMethod: "run typecheck and the backend suite", Counterexample: "docs-only change still needs link validation",
		SourceFactIDs: []string{fact.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	recalled, err = store.Recall(ctx, scope, desk.ID, "untested typecheck", 2)
	if err != nil || len(recalled) != 1 || recalled[0].ID != lesson.ID || recalled[0].ValidatedMethod == "" {
		t.Fatalf("learning recall: %+v %v", recalled, err)
	}
}

func TestConceptRecencyCountsCreationAndContentChanges(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	since := now.AddDate(0, 0, -30)
	old := since.Add(-time.Second).UTC().Format(time.RFC3339Nano)
	facts := map[string]workcontext.Fact{
		"created":   {ID: "created", Version: 1, CreatedAt: since.UTC().Format(time.RFC3339Nano)},
		"edited":    {ID: "edited", Version: 3, CreatedAt: old, Content: "correction"},
		"locked":    {ID: "locked", Version: 2, CreatedAt: old, Content: "same", Frozen: true},
		"rechecked": {ID: "rechecked", Version: 2, CreatedAt: old, Content: "same", VerifiedAt: now.UTC().Format(time.RFC3339Nano)},
		"untouched": {ID: "untouched", Version: 1, CreatedAt: old},
	}
	records := []workcontext.MemoryVerificationRecord{
		{CreatedAt: now.UTC().Format(time.RFC3339Nano), Entries: []workcontext.VerificationEntry{{Changes: []workcontext.VerificationChange{
			{Before: &workcontext.Fact{ID: "edited", Version: 1, Content: "old text"}, After: workcontext.Fact{ID: "edited", Version: 2, Content: "correction"}},
			{Before: &workcontext.Fact{ID: "locked", Version: 1, Content: "same"}, After: facts["locked"]},
			{Before: &workcontext.Fact{ID: "rechecked", Version: 1, Content: "same"}, After: facts["rechecked"]},
			{Before: &workcontext.Fact{ID: "untouched", Version: 1}, After: workcontext.Fact{ID: "untouched", Version: 2, Content: "not in this snapshot"}},
		}}}},
	}
	got := recentlyChangedFacts(facts, records, since, now)
	if len(got) != 2 || !got["created"] || !got["edited"] {
		t.Fatalf("recent facts = %v", got)
	}
}
