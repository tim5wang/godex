package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/tim5wang/gmem/recall"
	"github.com/tim5wang/gmem/sqlite"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/scope"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/retrieval"
	"github.com/tim5wang/godex/internal/services/memorymigration"
	"github.com/tim5wang/godex/internal/services/workcontextmemory"
)

const shadowWorkspace = "recall-evaluation"
const isolationQuery = "scopeisolationfixturemarker"
const g01CorpusSHA = "220378819a22508d5125d23e65b0e5b4274d9f180070433a95a90704ac45779d"

type shadowSource struct {
	ID      string `json:"id"`
	Source  string `json:"source"`
	Version int    `json:"version"`
	Scope   string `json:"scope"`
	Status  string `json:"status"`
}

func writeFixtureJSON(path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func evaluateShadow(ctx context.Context, fixture evaluationFixture, out *report) error {
	source := filepath.Join(fixture.Dir, "source")
	base := filepath.Join(source, "memory")
	owner := fixture.Scope.OwnerID
	tenant := fixture.Scope.TenantID
	session := memory.NewScopedManager(base, scope.Session("evaluation"))
	otherSession := memory.NewScopedManager(base, scope.Session("isolated"))
	entries, err := fixture.Personal.List()
	if err != nil {
		return err
	}
	if err := os.CopyFS(session.Dir(), os.DirFS(fixture.Personal.Dir())); err != nil {
		return err
	}
	if _, err := otherSession.Remember(memory.SaveInput{
		Title: isolationQuery, Summary: isolationQuery, Content: isolationQuery,
		Type: memory.TypeUser, Source: "fixture://isolated-session",
	}); err != nil {
		return err
	}

	facts := make(map[string]shadowSource)
	for _, desktop := range []workcontext.Context{fixture.Primary, fixture.Other} {
		rows, err := fixture.Desktop.Facts(ctx, fixture.Scope, desktop.ID)
		if err != nil {
			return err
		}
		for _, f := range rows {
			facts[f.ID] = shadowSource{ID: f.ID, Source: f.Source, Version: f.Version, Scope: f.Scope, Status: f.Status}
		}
		detail := memorymigration.DesktopSnapshot{Context: desktop, Facts: rows}
		for cursor := 0; cursor >= 0; {
			page, err := workcontextmemory.New(fixture.Desktop).Entities(ctx, fixture.Scope, desktop.ID, "", cursor, 100)
			if err != nil {
				return err
			}
			detail.Entities = append(detail.Entities, page.Items...)
			cursor = page.NextCursor
		}
		detail.EntityRelations, err = fixture.Desktop.ListEntityRelations(ctx, fixture.Scope, desktop.ID)
		if err != nil {
			return err
		}
		if err := writeFixtureJSON(filepath.Join(source, desktop.ID+".json"), detail); err != nil {
			return err
		}
	}
	personal := make(map[string]shadowSource, len(entries))
	for _, e := range entries {
		status := e.Status
		if status == "" {
			status = memory.StatusActive
		}
		personal[e.ID] = shadowSource{ID: e.ID, Source: e.Source, Status: string(status)}
	}
	// The read time is a fixed value for the entire side-by-side shadow pass.
	at := time.Now().UTC()
	specs := []memorymigration.PartitionSpec{
		{Kind: "desktop", TenantID: tenant, OwnerID: owner, ID: fixture.Primary.ID, FactsFile: fixture.Primary.ID + ".json"},
		{Kind: "personal", TenantID: tenant, OwnerID: owner},
		{Kind: "session", TenantID: tenant, OwnerID: owner, ID: "evaluation"},
		{Kind: "desktop", TenantID: tenant, OwnerID: owner, ID: fixture.Other.ID, FactsFile: fixture.Other.ID + ".json"},
		{Kind: "session", TenantID: tenant, OwnerID: owner, ID: "isolated"},
	}
	input := memorymigration.Manifest{WorkspaceID: shadowWorkspace, FrozenAt: at, MemoryRoot: "memory", Partitions: specs}
	if err := writeFixtureJSON(filepath.Join(source, "manifest.json"), input); err != nil {
		return err
	}
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	plan, err := memorymigration.BuildPlan(ctx, root, "manifest.json")
	if err != nil {
		return err
	}
	shadowDir := filepath.Join(fixture.Dir, "shadow")
	if err := memorymigration.Import(ctx, source, shadowDir, plan); err != nil {
		return err
	}
	target := filepath.Join(shadowDir, plan.Report.MappingHash)
	initialDream, err := fixture.Desktop.MemoryState(ctx, fixture.Scope, fixture.Primary.ID)
	if err != nil {
		return err
	}
	initialRevision := fixture.Desktop.MemoryRevision(ctx, fixture.Scope)
	out.Shadow = &shadowReport{
		DatabaseBytes: make(map[string]int64), EvidenceErrors: make(map[string]int),
		QualityPassed: make(map[string]bool), SnapshotUnchanged: true,
	}
	out.Shadow.DatabaseBytes["desktop/legacy"], err = sqliteSize(filepath.Join(fixture.Dir, "desktop.sqlite"))
	if err != nil {
		return err
	}
	// A session projection may have the same input as the personal fixture, but
	// evaluates the actual session directory and only opens that partition.
	if len(out.Results["personal"]) > 0 {
		for _, q := range out.Results["personal"] {
			row := result{Query: q.Query, Split: q.Split, Expected: q.Expected, Retrieved: []string{}, Plan: q.Plan}
			query := pairedQuery(row)
			if _, err := session.FindRelevant(query, 5); err != nil {
				return err
			}
			start := time.Now()
			memories, err := session.FindRelevant(query, 5)
			if err != nil {
				return err
			}
			for _, m := range memories {
				row.Retrieved = append(row.Retrieved, fixture.MemoryIDs[m.ID])
				row.Tokens += utf8.RuneCountInString(m.Title+m.Content) / 2
			}
			row.MS = elapsedMS(start)
			out.Results["session"] = append(out.Results["session"], row)
		}
		for name, manager := range map[string]*memory.Manager{"personal": fixture.Personal, "session": session} {
			size, err := sqliteSize(filepath.Join(manager.Dir(), memory.SidecarDBFileName))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			out.Shadow.DatabaseBytes[name+"/legacy"] = size
		}
		for _, split := range []string{"development", "holdout", "all"} {
			out.Metrics["session/"+split] = summarize(out.Results["session"], split, fixture.Forbidden)
		}
	}

	for _, engine := range []struct {
		name     string
		spec     memorymigration.PartitionSpec
		scope    store.Scope
		ids      map[string]string
		evidence map[string]shadowSource
	}{
		{"desktop", specs[0], store.ScopeProject, fixture.FactIDs, facts},
		{"personal", specs[1], store.ScopeUser, fixture.MemoryIDs, personal},
		{"session", specs[2], store.ScopeAgent, fixture.MemoryIDs, personal},
	} {
		if len(out.Results[engine.name]) == 0 {
			continue
		}
		name := engine.name + "/gmem"
		rankedName := engine.name + "/gmem-ranked"
		out.Shadow.EvidenceErrors[engine.name] = 0
		out.Shadow.EvidenceErrors[rankedName] = 0
		err := readShadowPartition(ctx, target, engine.spec, func(db *sqlite.DB, key string) error {
			recaller := recall.New(db.Ports(), recall.Config{}, nil)
			var catalog retrieval.Catalog
			if fixture.WithCatalog {
				var err error
				catalog, err = memorymigration.ReadCatalog(ctx, db.Store(), key, engine.scope, at)
				if err != nil {
					return err
				}
			}
			reader := shadowReader{store: db.Store(), scope: engine.scope, key: key, at: at, labels: engine.ids, expected: engine.evidence}
			for _, control := range out.Results[engine.name] {
				row := result{Query: control.Query, Expected: control.Expected, Split: control.Split, Plan: control.Plan, Retrieved: []string{}}
				ranked := row
				start := time.Now()
				query := pairedQuery(control)
				found, err := recallWindow(ctx, recaller, engine.scope, at, query, shadowCandidateLimit)
				if err != nil {
					return err
				}
				candidates := make([]shadowCandidate, 0, len(found))
				for i, item := range found {
					candidate, err := reader.read(ctx, item.Memory)
					if err != nil {
						return err
					}
					candidates = append(candidates, candidate)
					if i < 5 {
						appendShadowResult(&row, candidate)
						if !candidate.evidence.Valid {
							out.Shadow.EvidenceErrors[engine.name]++
						}
					}
					if i+1 == min(5, len(found)) {
						row.MS = elapsedMS(start)
					}
				}
				if len(found) == 0 {
					row.MS = elapsedMS(start)
				}
				out.Results[name] = append(out.Results[name], row)
				matches, invalid, err := reader.rank(ctx, query, catalog, candidates)
				if err != nil {
					return err
				}
				out.Shadow.EvidenceErrors[rankedName] += invalid
				for _, match := range matches {
					appendShadowResult(&ranked, match.candidate)
					ranked.Signals = append(ranked.Signals, match.signals)
				}
				ranked.MS = elapsedMS(start)
				out.Results[rankedName] = append(out.Results[rankedName], ranked)
			}
			return nil
		})
		if err != nil {
			return err
		}
		key := memorymigration.PartitionKey(shadowWorkspace, engine.spec)
		out.Shadow.DatabaseBytes[name], err = sqliteSize(filepath.Join(target, key+".sqlite"))
		if err != nil {
			return err
		}
		for _, selection := range []struct{ name, evidence string }{{name, engine.name}, {rankedName, rankedName}} {
			for _, split := range []string{"development", "holdout", "all"} {
				got := summarize(out.Results[selection.name], split, fixture.Forbidden)
				out.Metrics[selection.name+"/"+split] = got
				if got.Queries == 0 {
					continue
				}
				want := out.Metrics[engine.name+"/"+split]
				if out.CorpusSHA == g01CorpusSHA && split == "holdout" {
					want.Recall = 1
					want.NoResultAccuracy = 1
					want.Precision = max(want.Precision, 16.0/17)
					minimumMRR := 1.0
					if engine.name == "desktop" {
						minimumMRR = 31.0 / 32
					}
					want.MRR = max(want.MRR, minimumMRR)
				}
				out.Shadow.QualityPassed[selection.name+"/"+split] = got.Forbidden == 0 &&
					out.Shadow.EvidenceErrors[selection.evidence] == 0 && got.Recall >= want.Recall &&
					got.Precision >= want.Precision && got.MRR >= want.MRR && got.NoResultAccuracy >= want.NoResultAccuracy
			}
		}
	}
	out.Shadow.IsolationChecks, err = checkShadowIsolation(ctx, target, specs[2], specs[4], at)
	if err != nil {
		return err
	}
	finalPlan, err := memorymigration.BuildPlan(ctx, root, "manifest.json")
	if err != nil {
		return err
	}
	finalDream, err := fixture.Desktop.MemoryState(ctx, fixture.Scope, fixture.Primary.ID)
	if err != nil {
		return err
	}
	out.Shadow.LegacyStateUnchanged = finalPlan.Report.MappingHash == plan.Report.MappingHash &&
		finalDream == initialDream && fixture.Desktop.MemoryRevision(ctx, fixture.Scope) == initialRevision
	if !out.Shadow.LegacyStateUnchanged {
		return errors.New("shadow evaluation changed legacy memory or Dream state")
	}
	return nil
}

func pairedQuery(row result) string {
	if row.Plan != nil {
		return row.Plan.Query
	}
	return row.Query
}

func elapsedMS(start time.Time) float64 {
	return float64(time.Since(start).Microseconds()) / 1000
}

func sqliteSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	total := info.Size()
	if wal, err := os.Stat(path + "-wal"); err == nil {
		total += wal.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	return total, nil
}

func recallSnapshot(ctx context.Context, r *recall.Recaller, scope store.Scope, at time.Time, query string) ([]recall.RecallItem, error) {
	return recallWindow(ctx, r, scope, at, query, 5)
}

func recallWindow(ctx context.Context, r *recall.Recaller, scope store.Scope, at time.Time, query string, limit int) ([]recall.RecallItem, error) {
	if query == "" {
		return nil, nil
	}
	stamp := at.Unix()
	res, err := r.Recall(ctx, recall.RecallRequest{
		Query: query, Scope: scope, AsOf: &stamp, Budget: recall.Budget{PerLane: shadowCandidateLimit, Final: limit},
		Lanes: []recall.LaneName{recall.LaneLexical},
	})
	return res.Items, err
}

func appendShadowResult(row *result, candidate shadowCandidate) {
	row.Evidence = append(row.Evidence, candidate.evidence)
	row.Retrieved = append(row.Retrieved, candidate.evidence.ID)
	row.Tokens += utf8.RuneCountInString(candidate.body) / 2
}

func readShadowPartition(ctx context.Context, dir string, spec memorymigration.PartitionSpec, read func(*sqlite.DB, string) error) error {
	key := memorymigration.PartitionKey(shadowWorkspace, spec)
	path := filepath.Join(dir, key+".sqlite")
	before, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	escaped := (&url.URL{Path: path}).EscapedPath()
	db, err := sqlite.Open(ctx, sqlite.Config{Path: escaped})
	if err != nil {
		return err
	}
	if err := errors.Join(read(db, key), db.Close()); err != nil {
		return err
	}
	after, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(before, after) {
		return fmt.Errorf("shadow reads changed partition %s", key)
	}
	if _, err := os.Stat(path + "-wal"); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("unexpected WAL after shadow close for partition %s: %v", key, err)
	}
	return nil
}

func checkShadowIsolation(ctx context.Context, dir string, primary, isolated memorymigration.PartitionSpec, at time.Time) (int, error) {
	checks := []struct {
		spec memorymigration.PartitionSpec
		hits int
	}{{primary, 0}, {isolated, 1}}
	for i, check := range checks {
		if err := readShadowPartition(ctx, dir, check.spec, func(db *sqlite.DB, key string) error {
			r := recall.New(db.Ports(), recall.Config{}, nil)
			found, err := recallSnapshot(ctx, r, store.ScopeAgent, at, isolationQuery)
			if err != nil {
				return err
			}
			if len(found) != check.hits {
				return fmt.Errorf("session isolation control %s got %d hits, want %d", key, len(found), check.hits)
			}
			return nil
		}); err != nil {
			return i, err
		}
	}
	return len(checks), nil
}
