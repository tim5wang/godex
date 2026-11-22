//go:build gmem_probe

package memorymigration

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/tim5wang/gmem/recall"
	"github.com/tim5wang/gmem/sqlite"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/retrieval"
)

var ErrShadowBudget = errors.New("desktop recall snapshot exceeds pilot budget")

// DesktopShadowComparison contains only aggregate signals from one paired query.
type DesktopShadowComparison struct {
	Legacy, Shadow, Shared int
	SameOrder              bool
	Projection, Recall     time.Duration
}

// CompareDesktopRecall projects the exact eligible snapshot used by the live
// path into a fresh in-memory gmem database. Only the legacy result is served.
func CompareDesktopRecall(ctx context.Context, query string, obs workcontext.RecallObservation, legacy []workcontext.Fact) (DesktopShadowComparison, error) {
	const window, top = 20, 5
	result := DesktopShadowComparison{}
	if len(obs.Facts) > 100 || len(obs.Catalog.Entities) > 128 || len(obs.Catalog.Relations) > 128 {
		return result, ErrShadowBudget
	}
	start := time.Now()
	part := migrationPartition{Report: partitionReport{Key: "desktop-shadow", Scope: store.ScopeProject}}
	byMemoryID := make(map[string]workcontext.Fact, len(obs.Facts))
	documents := make(map[string]retrieval.Document, len(obs.Facts))
	totalBytes := 0
	for _, fact := range obs.Facts {
		record, err := desktopRecord(fact, obs.At)
		if err != nil {
			return result, err
		}
		totalBytes += len(record.Source) + len(record.Body)
		if totalBytes > 256<<10 {
			return result, ErrShadowBudget
		}
		if record.State != "current" {
			continue
		}
		part.Records = append(part.Records, record)
		byMemoryID[MemoryID(part.Report.Key, fact.ID)] = fact
		documents[fact.ID] = fact.RecallDocument()
	}
	db, err := sqlite.Open(ctx, sqlite.Config{})
	if err != nil {
		return result, err
	}
	defer db.Close()
	if err := writeProjection(ctx, db, obs.At, part, "live desktop shadow"); err != nil {
		return result, err
	}
	result.Projection = time.Since(start)
	start = time.Now()
	at := obs.At.Unix()
	r := recall.New(db.Ports(), recall.Config{}, nil)
	found, err := r.Recall(ctx, recall.RecallRequest{
		Query: query, Scope: store.ScopeProject, AsOf: &at,
		Budget: recall.Budget{PerLane: window, Final: window}, Lanes: []recall.LaneName{recall.LaneLexical},
	})
	if err != nil {
		return result, err
	}
	selected := make([]retrieval.Document, 0, window*2)
	seen := make(map[string]bool)
	add := func(id string) {
		if doc, ok := documents[id]; ok && !seen[id] {
			selected = append(selected, doc)
			seen[id] = true
		}
	}
	for _, hit := range found.Items {
		fact, ok := byMemoryID[hit.Memory.ID]
		if !ok || hit.Memory.Scope != store.ScopeProject || hit.Memory.Version != 1 || hit.Memory.Content != fact.Content {
			return result, errors.New("shadow recall returned an invalid projection")
		}
		add(fact.ID)
	}
	related := obs.Catalog.RelatedEvidenceIDs(query)
	for _, id := range related[:min(window, len(related))] {
		add(id)
	}
	matches := retrieval.RankWithCatalog(query, selected, top, obs.Catalog)
	result.Recall = time.Since(start)
	legacyIDs := make([]string, 0, top)
	for _, fact := range legacy[:min(top, len(legacy))] {
		legacyIDs = append(legacyIDs, fact.ID)
	}
	shadowIDs := make([]string, 0, len(matches))
	for _, match := range matches {
		shadowIDs = append(shadowIDs, match.ID)
		if slices.Contains(legacyIDs, match.ID) {
			result.Shared++
		}
	}
	result.Legacy, result.Shadow = len(legacyIDs), len(shadowIDs)
	result.SameOrder = slices.Equal(legacyIDs, shadowIDs)
	return result, nil
}
