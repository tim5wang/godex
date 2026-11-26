package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/gmem/recall"
	"github.com/tim5wang/gmem/sqlite"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/scope"
	"github.com/tim5wang/godex/internal/platform/retrieval"
	"github.com/tim5wang/godex/internal/services/memorymigration"
)

func TestDurableRuntimeRecallParity(t *testing.T) {
	var data corpus
	if err := json.Unmarshal(corpusJSON, &data); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	owner := memory.Owner{TenantID: "eval", UserID: "owner"}
	for name, manager := range map[string]*memory.Manager{
		"personal": memory.PersonalManager(base, owner),
		"session":  memory.BoundSessionManager(base, owner, "eval-node", "eval-session"),
	} {
		t.Run(name, func(t *testing.T) {
			legacy := memory.NewScopedManager(base, manager.Scope())
			for _, raw := range data.Records {
				r := evalRecordDefaults(raw)
				if r.Desktop != "primary" || r.Status == "observed" || r.Status == "verification_blocked" {
					continue
				}
				var deadline time.Time
				if r.Expired {
					deadline = time.Unix(1, 0)
				}
				entry, err := legacy.Remember(memory.SaveInput{Title: r.Title, Summary: r.Content, Content: r.Content,
					Type: evalMemoryType(r.Kind), Source: "fixture://" + r.ID, ExpiresAt: deadline})
				if err != nil {
					t.Fatal(err)
				}
				if r.Status == "archived" || r.Status == "superseded" || r.Status == "rejected" {
					if _, err := legacy.Archive(memory.ForgetInput{File: entry.File}); err != nil {
						t.Fatal(err)
					}
				}
			}
			evaluate := func() [][]memory.RelevantMemory {
				t.Helper()
				results := make([][]memory.RelevantMemory, 0, len(data.Queries))
				for _, q := range data.Queries {
					rows, err := manager.FindRelevant(q.Text, 5)
					if err != nil {
						t.Fatal(err)
					}
					results = append(results, rows)
				}
				return results
			}
			before := evaluate()
			op := uuid.New()
			if _, err := manager.CutoverDurable(t.Context(), op); err != nil {
				t.Fatal(err)
			}
			for i, after := range evaluate() {
				if !reflect.DeepEqual(before[i], after) {
					t.Fatalf("query %q after cutover = %+v, before = %+v", data.Queries[i].ID, after, before[i])
				}
			}
			if _, err := manager.RollbackDurable(op); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestShadowEvaluationPreservesEvidenceAndIsolation(t *testing.T) {
	entities, err := os.ReadFile("testdata/entity-corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		raw     []byte
		engines []string
	}{
		{"frozen", corpusJSON, []string{"desktop", "personal", "session"}},
		{"aliases", entities, []string{"desktop"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := evaluateReport("shadow-test", test.raw, true, true, true)
			if err != nil {
				t.Fatal(err)
			}
			s := r.Shadow
			if !s.SnapshotUnchanged || !s.LegacyStateUnchanged || s.IsolationChecks != 2 || s.QueriesWithModelCalls != 0 {
				t.Fatalf("shadow state: %+v", s)
			}
			for _, engine := range test.engines {
				m := r.Metrics[engine+"/gmem/all"]
				l := r.Metrics[engine+"/all"]
				if m.Queries == 0 || m.Queries != l.Queries || m.Forbidden != 0 || s.EvidenceErrors[engine] != 0 {
					t.Fatalf("%s unsafe or incomplete comparison: metrics=%+v shadow=%+v", engine, m, s)
				}
				if s.DatabaseBytes[engine+"/gmem"] == 0 || s.DatabaseBytes[engine+"/legacy"] == 0 {
					t.Fatalf("%s missing database measure", engine)
				}
				for i, row := range r.Results[engine+"/gmem"] {
					legacy := r.Results[engine][i]
					if pairedQuery(legacy) != pairedQuery(row) || len(row.Evidence) != len(row.Retrieved) {
						t.Fatalf("%s query or evidence mismatch: %+v", engine, row)
					}
				}
				rankedName := engine + "/gmem-ranked"
				ranked := r.Metrics[rankedName+"/all"]
				if ranked.Queries != l.Queries || ranked.Forbidden != 0 || s.EvidenceErrors[rankedName] != 0 {
					t.Fatalf("%s unsafe or incomplete comparison: metrics=%+v shadow=%+v", rankedName, ranked, s)
				}
			}
			if test.name == "frozen" && r.CorpusSHA != g01CorpusSHA {
				t.Fatal("frozen G01 corpus changed")
			}
			if test.name == "aliases" {
				for _, row := range r.Results["desktop/gmem"] {
					switch row.Query {
					case "记忆台账", "memory_registry", "find_references", "查找引用入口":
						for _, id := range row.Expected {
							if !slices.Contains(row.Retrieved, id) {
								t.Errorf("reviewed alias %q missed %q: %v", row.Query, id, row.Retrieved)
							}
						}
					case "common_tool", "private_remote_alias":
						if len(row.Retrieved) != 0 {
							t.Errorf("ambiguous or foreign alias %q returned %v", row.Query, row.Retrieved)
						}
					}
				}
				for _, row := range r.Results["desktop/gmem-ranked"] {
					switch row.Query {
					case "AE2 wc_attention_actions snooze":
						child := slices.Index(row.Retrieved, "child")
						if child < 0 || !slices.Contains(row.Retrieved, "root") || slices.Contains(row.Retrieved, "grandchild") {
							t.Fatalf("one-hop ranking returned %v", row.Retrieved)
						}
						signal := row.Signals[child].(retrieval.Signals)
						if len(signal.Related) != 1 || signal.Related[0].RelationID == "" ||
							signal.Related[0].FactID == "" || signal.Related[0].FactVersion != row.Evidence[child].SourceVersion {
							t.Fatalf("one-hop proof = %+v, evidence = %+v", signal.Related, row.Evidence[child])
						}
					case "common_tool", "private_remote_alias":
						if len(row.Retrieved) != 0 {
							t.Errorf("ranked ambiguous or foreign alias %q returned %v", row.Query, row.Retrieved)
						}
					}
				}
			}
		})
	}
}

func TestShadowRankedIntentKeepsDistinctEvidence(t *testing.T) {
	raw, err := os.ReadFile("testdata/intent-corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := evaluateReport("intent-test", raw, true, true, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, engine := range []string{"desktop", "personal", "session"} {
		name := engine + "/gmem-ranked"
		for _, row := range r.Results[name] {
			want := slices.Clone(row.Expected)
			got := slices.Clone(row.Retrieved)
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s query %q = %v, want %v", name, row.Query, got, want)
			}
		}
		if m := r.Metrics[name+"/all"]; m.Queries != 12 || m.Recall != 1 || m.NoResultAccuracy != 1 {
			t.Fatalf("%s metrics: %+v", name, m)
		}
	}
}

func TestShadowReadsRevisionsFromSeparateSnapshots(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	source := filepath.Join(base, "source")
	session := memory.NewScopedManager(filepath.Join(source, "memory"), scope.Session("revision"))
	saved, err := session.Remember(memory.SaveInput{
		Title: "revision", Summary: "revision", Type: memory.TypeUser, Source: "fixture://r1", Content: "lexicalbeforefixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(source)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	spec := memorymigration.PartitionSpec{Kind: "session", ID: "revision", TenantID: "tenant", OwnerID: "owner"}
	at := time.Now().UTC().Truncate(time.Second)
	input := memorymigration.Manifest{WorkspaceID: shadowWorkspace, FrozenAt: at, MemoryRoot: "memory", Partitions: []memorymigration.PartitionSpec{spec}}
	capture := func() string {
		t.Helper()
		if err := writeFixtureJSON(filepath.Join(source, "manifest.json"), input); err != nil {
			t.Fatal(err)
		}
		plan, err := memorymigration.BuildPlan(ctx, root, "manifest.json")
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(base, "shadow")
		if err := memorymigration.Import(ctx, source, target, plan); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(target, plan.Report.MappingHash)
	}
	first := capture()
	expires := at.Add(2 * time.Second)
	if _, err := session.Update(memory.UpdateInput{
		Match: memory.ForgetInput{File: saved.File}, Title: saved.Title, Summary: saved.Summary, Type: saved.Type,
		Source: "fixture://r2", Content: "lexicalafterfixture", ExpiresAt: &expires,
	}); err != nil {
		t.Fatal(err)
	}
	input.FrozenAt = at.Add(time.Second)
	second := capture()
	if first == second {
		t.Fatal("updated source reused the previous mapping")
	}
	for _, test := range []struct {
		dir, query string
		at         time.Time
		want       int
	}{
		{first, "lexicalbeforefixture", at, 1},
		{first, "lexicalafterfixture", at, 0},
		{second, "lexicalbeforefixture", input.FrozenAt, 0},
		{second, "lexicalafterfixture", input.FrozenAt, 1},
		{second, "lexicalafterfixture", expires, 0},
	} {
		err := readShadowPartition(ctx, test.dir, spec, func(db *sqlite.DB, key string) error {
			r := recall.New(db.Ports(), recall.Config{}, nil)
			items, err := recallSnapshot(ctx, r, store.ScopeAgent, test.at, test.query)
			if err != nil {
				return err
			}
			if len(items) != test.want {
				t.Fatalf("snapshot query %q at %v got %d, want %d", test.query, test.at, len(items), test.want)
			}
			for _, item := range items {
				if item.Memory.ID != memorymigration.MemoryID(key, saved.ID) {
					t.Fatalf("source revision changed memory identity: %v", item.Memory.ID)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
