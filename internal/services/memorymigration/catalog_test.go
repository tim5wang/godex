//go:build gmem_probe

package memorymigration

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/tim5wang/gmem/sqlite"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

func TestCatalogProjectsOnlyCurrentSameScopeOneHopProofs(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	const desktopID = "fixture-desktop"
	var detail DesktopSnapshot
	facts := map[string]workcontext.Fact{}
	add := func(id, name, scope string) {
		f := workcontext.Fact{
			ID: id, ContextID: desktopID, Scope: scope, Source: "fixture://" + id,
			Version: 2, SourceRevision: "r2", Status: "confirmed",
		}
		facts[id] = f
		detail.Entities = append(detail.Entities, workcontext.MemoryEntity{
			ID: id, Name: name, Kind: "module", Applicability: scope, Active: true,
			Evidence: []workcontext.EntityEvidence{{FactID: id, Source: f.Source, Version: f.Version, SourceRevision: f.SourceRevision}},
		})
	}
	add("hub", "QuxModule", "desk")
	add("child", "JournalWorker", "desk")
	add("grandchild", "JournalShards", "desk")
	add("restricted", "PrivateWorker", "restricted")
	add("stale", "OldWorker", "desk")
	add("expired", "ExpiredWorker", "desk")
	f := facts["expired"]
	f.ValidUntil = at.Format(time.RFC3339)
	facts[f.ID] = f
	edge := func(from, to string, version int) {
		detail.EntityRelations = append(detail.EntityRelations, workcontext.EntityRelation{
			ID: from + "-" + to, FromID: from, ToID: to, FactID: from, FactVersion: version, Kind: "part_of", Active: true, Version: 1,
		})
	}
	edge("child", "hub", 2)
	edge("grandchild", "child", 2)
	edge("restricted", "hub", 2)
	edge("stale", "hub", 1)
	edge("expired", "hub", 2)
	catalog := snapshotCatalog(detail, facts, nil, at)
	if catalog == nil || len(catalog.Relations) != 2 {
		t.Fatalf("projected edges: %+v", catalog)
	}
	key := "fixture-catalog"
	part := migrationPartition{Report: partitionReport{Key: key, Scope: store.ScopeProject}, Catalog: catalog}
	file := filepath.Join(t.TempDir(), "fixture.sqlite")
	if err := writePartition(ctx, file, at, part, "fixture"); err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Open(ctx, sqlite.Config{Path: file})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, err := ReadCatalog(ctx, db.Store(), key, store.ScopeProject, at)
	if err != nil || !slices.Equal(got.RelatedEvidenceIDs("QuxModule journal"), []string{"child"}) {
		t.Fatalf("direct proof ids = %v, error = %v", got.RelatedEvidenceIDs("QuxModule journal"), err)
	}
	if shifted, err := ReadCatalog(ctx, db.Store(), key, store.ScopeProject, at.Add(time.Second)); err != nil ||
		len(shifted.RelatedEvidenceIDs("QuxModule journal")) != 0 {
		t.Fatalf("catalog outside its freeze point: %+v, %v", shifted, err)
	}
	if _, err := ReadCatalog(ctx, db.Store(), key, store.ScopeUser, at); err == nil {
		t.Fatal("cross-scope catalog was accepted")
	}
}
