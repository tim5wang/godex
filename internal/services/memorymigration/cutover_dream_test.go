package memorymigration

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/gmem/recall"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/workcontextmemory"
)

func TestDesktopCutoverDreamRecovery(t *testing.T) {
	for _, action := range []string{"restart and revert", "restart and revert with deadline", "restart and resolve", "rollback", "rollback with pending evidence"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "work-contexts.sqlite")
			legacy, err := workcontext.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer legacy.Close()
			scope := workcontext.Scope{TenantID: "team", OwnerID: "alice"}
			desk, err := legacy.Create(ctx, scope, workcontext.ContextInput{Title: "Dream"})
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			input := workcontext.FactInput{Title: "Key", Content: "Use the old key", Scope: "test", Source: "report://test", ObservedAt: now.Format(time.RFC3339Nano)}
			if action == "restart and revert with deadline" {
				input.ValidUntil = now.Add(24 * time.Hour).Format(time.RFC3339Nano)
			}
			old, err := legacy.CreateFact(ctx, scope, desk.ID, input)
			if err != nil {
				t.Fatal(err)
			}
			old, err = legacy.ReviewFact(ctx, scope, desk.ID, old.ID, workcontext.FactReview{IfVersion: old.Version, Status: "confirmed"})
			if err != nil {
				t.Fatal(err)
			}
			trial := managedTrial(managedDesktopRoot(filepath.Dir(path)), scope, desk.ID, uuid.NewString())
			if err := os.MkdirAll(trial.directory, 0700); err != nil {
				t.Fatal(err)
			}
			trial.store = legacy
			prepared, err := trial.prepare(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := trial.commit(ctx, prepared.Plan.MappingHash); err != nil {
				t.Fatal(err)
			}
			openPilot := func() *workcontext.Store {
				t.Helper()
				store, err := OpenManagedDesktopFacts(path)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = store.Close() })
				return store
			}
			pilot := openPilot()
			input.Content = "Keep a new key"
			fresh, err := pilot.CreateFact(ctx, scope, desk.ID, input)
			if err != nil {
				t.Fatal(err)
			}
			in, _, err := pilot.BeginDream(ctx, scope, desk.ID, false, false, now)
			if err != nil || in == nil || in.CutoverOperation != trial.operation || len(in.Facts) != 2 ||
				!strings.Contains(in.ModelInput(), input.Content) {
				t.Fatalf("missing authoritative Dream input: %+v %v", in, err)
			}
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_dream_ack BEFORE UPDATE ON wc_memory_runs
				WHEN NEW.status='completed' BEGIN SELECT RAISE(ABORT,'test Dream acknowledgement failure'); END`); err != nil {
				t.Fatal(err)
			}
			result := workcontext.DreamResult{
				Summary: "Two versions to review", Conflicts: [][]string{{old.ID, fresh.ID}},
				Representations: []workcontext.DreamRepresentation{{
					Kind: "learning", Title: "Key rollout", Content: "Change the signing key through a verified rollout.",
					Trigger: "rotating the signing key", FailureMode: "retaining the previous key indefinitely",
					ValidatedMethod: "stage the new key and verify the old-key rollback path",
					Counterexample:  "an unsigned local fixture does not prove production rotation",
					SourceFactIDs:   []string{old.ID, fresh.ID},
				}},
			}
			if err := pilot.FinishDream(ctx, scope, *in, result, nil, now); err == nil || !strings.Contains(err.Error(), "acknowledgement failure") {
				t.Fatalf("completion failure was not injected: %v", err)
			}
			if current, err := pilot.Fact(ctx, scope, desk.ID, old.ID); err != nil || current.Status != "stale" || current.Version != old.Version+1 {
				t.Fatalf("target mutation not committed: %v %v", current, err)
			}
			var pendingID string
			if action == "rollback with pending evidence" {
				input.Content = "Independent evidence added after the Dream receipt"
				pending, err := pilot.CreateFact(ctx, scope, desk.ID, input)
				if err != nil {
					t.Fatal(err)
				}
				pendingID = pending.ID
			}
			if err := pilot.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "DROP TRIGGER fail_dream_ack"); err != nil {
				t.Fatal(err)
			}
			reopened := legacy
			after := now.Add(12 * time.Minute)
			if strings.HasPrefix(action, "rollback") {
				if _, err := trial.rollback(ctx); err != nil {
					t.Fatal(err)
				}
				state, err := legacy.MemoryState(ctx, scope, desk.ID)
				if err != nil {
					t.Fatal(err)
				}
				wantDirty := int64(0)
				if pendingID != "" {
					wantDirty = 1
				}
				if state.SourceSeq-state.ProcessedSeq != wantDirty {
					t.Fatalf("rollback changed the Dream input watermark: %+v", state)
				}
				if pendingID != "" {
					pending, _, err := legacy.BeginDream(ctx, scope, desk.ID, false, false, after)
					if err != nil || pending == nil || len(pending.Changes) != 1 || pending.Changes[0].EntityID != pendingID {
						t.Fatalf("rollback lost pending Dream evidence: %+v %v", pending, err)
					}
				}
			} else {
				reopened = openPilot()
				scheduled, err := reopened.DueDreams(ctx, now.Add(7*time.Hour))
				if err != nil || len(scheduled) != 1 || scheduled[0].ContextID != desk.ID {
					t.Fatalf("expired lease not discoverable: %+v %v", scheduled, err)
				}
				next, state, err := reopened.BeginDream(ctx, scope, desk.ID, false, false, after)
				if err != nil || next != nil || state.Status != "completed" {
					t.Fatalf("committed Dream was not recovered: %+v %+v %v", next, state, err)
				}
			}
			issues, err := workcontextmemory.New(reopened).Issues(ctx, scope, desk.ID)
			if err != nil || len(issues) != 1 || len(issues[0].Facts) != 2 {
				t.Fatalf("recovered Dream issue: %+v %v", issues, err)
			}
			runs, err := workcontextmemory.New(reopened).DreamRuns(ctx, scope, desk.ID)
			completed := slices.ContainsFunc(runs, func(run map[string]any) bool {
				return run["id"] == in.RunID && run["status"] == "completed"
			})
			if err != nil || !completed {
				t.Fatalf("recovered Dream run: %+v %v", runs, err)
			}
			representations, err := workcontextmemory.New(reopened).List(ctx, scope, desk.ID, "Key rollout")
			if err != nil || len(representations) != 1 || representations[0].ValidatedMethod == "" ||
				representations[0].Trigger != "rotating the signing key" {
				t.Fatalf("Dream learning record was not recovered: %+v %v", representations, err)
			}
			if strings.HasPrefix(action, "restart and revert") {
				oldProjection := MemoryID(trial.key(), old.ID)
				if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_revert_ack BEFORE UPDATE ON wc_memory_runs
					WHEN NEW.status='reverted' BEGIN SELECT RAISE(ABORT,'test reversion acknowledgement failure'); END`); err != nil {
					t.Fatal(err)
				}
				if _, err := reopened.RevertDream(ctx, scope, desk.ID, in.RunID); err == nil || !strings.Contains(err.Error(), "reversion acknowledgement failure") {
					t.Fatalf("reversion failure was not injected: %v", err)
				}
				if _, err := db.ExecContext(ctx, "DROP TRIGGER fail_revert_ack"); err != nil {
					t.Fatal(err)
				}
				state, err := reopened.RevertDream(ctx, scope, desk.ID, in.RunID)
				if err != nil || state.Status != "reverted" || state.Summary != "" {
					t.Fatalf("Dream reversion: %+v %v", state, err)
				}
				current, err := reopened.Fact(ctx, scope, desk.ID, old.ID)
				if err != nil || current.Status != "confirmed" || current.VerifiedAt != old.VerifiedAt ||
					current.ValidUntil != old.ValidUntil || current.Version != old.Version+2 {
					t.Fatalf("reversion changed verified evidence: %+v %v", current, err)
				}
				if next, _, err := reopened.BeginDream(ctx, scope, desk.ID, false, false, after); err != nil || next != nil {
					t.Fatalf("derived reversion dirtied the Dream input: %+v %v", next, err)
				}
				active, err := reopened.FactCutover(ctx, scope, desk.ID, trial.operation)
				if err != nil {
					t.Fatal(err)
				}
				if err := trial.useTarget(ctx, active, func(ports store.Ports) error {
					restored, err := ports.Store.GetMemory(ctx, trial.reactivatedProjectionID(current))
					if err != nil {
						return err
					}
					reader := recall.New(ports, recall.Config{}, nil)
					for _, at := range []int64{restored.TCreated - 1, restored.TCreated} {
						result, err := reader.Recall(ctx, recall.RecallRequest{
							Query: "old key", Scope: store.ScopeProject, AsOf: &at,
							Budget: recall.Budget{PerLane: 10, Final: 10}, Lanes: []recall.LaneName{recall.LaneLexical}})
						if err != nil {
							return err
						}
						if at == restored.TCreated {
							if len(result.Items) != 1 || result.Items[0].Memory.ID != restored.ID {
								t.Fatalf("gmem did not recall only the restored projection at %d: %+v", at, result)
							}
						} else if len(result.Items) > 1 || (len(result.Items) == 1 && result.Items[0].Memory.ID != oldProjection) {
							t.Fatalf("gmem recalled an unexpected projection before restoration at %d: %+v", at, result)
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				expiring := workcontext.FactInput{Title: "Deadline", Content: "Temporary validation", Scope: "test",
					ValidUntil: now.Add(-time.Minute).Format(time.RFC3339Nano)}
				f, err := reopened.CreateFact(ctx, scope, desk.ID, expiring)
				if err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if err := reopened.ExpireFacts(ctx, now); err != nil {
						t.Fatal(err)
					}
				}
				if expired, err := reopened.Fact(ctx, scope, desk.ID, f.ID); err != nil || expired.Status != "stale" || expired.Version != 2 {
					t.Fatalf("expiry was not applied exactly once: %+v %v", expired, err)
				}
			}
			if action == "restart and resolve" {
				issue := issues[0]
				versions := map[string]int{}
				for _, f := range issue.Facts {
					versions[f.ID] = f.Version
				}
				if err := reopened.ResolveMemoryIssue(ctx, scope, desk.ID, issue.ID,
					workcontext.ResolveMemoryIssue{KeepID: fresh.ID, Versions: map[string]int{fresh.ID: fresh.Version}}); !errors.Is(err, workcontext.ErrConflict) {
					t.Fatalf("stale resolution accepted: %v", err)
				}
				if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_resolution_ack BEFORE UPDATE ON wc_memory_issues
					WHEN NEW.status='resolved' BEGIN SELECT RAISE(ABORT,'test resolution acknowledgement failure'); END`); err != nil {
					t.Fatal(err)
				}
				resolution := workcontext.ResolveMemoryIssue{KeepID: fresh.ID, Versions: versions}
				if err := reopened.ResolveMemoryIssue(ctx, scope, desk.ID, issue.ID, resolution); err == nil || !strings.Contains(err.Error(), "resolution acknowledgement failure") {
					t.Fatalf("resolution failure was not injected: %v", err)
				}
				if _, err := db.ExecContext(ctx, "DROP TRIGGER fail_resolution_ack"); err != nil {
					t.Fatal(err)
				}
				if err := reopened.ResolveMemoryIssue(ctx, scope, desk.ID, issue.ID, resolution); err != nil {
					t.Fatal(err)
				}
				if current, err := reopened.Fact(ctx, scope, desk.ID, fresh.ID); err != nil || current.Status != "observed" || current.VerifiedAt != "" {
					t.Fatalf("human resolution promoted an unverified observation: %+v %v", current, err)
				}
				if _, err := trial.rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if stillOpen, err := workcontextmemory.New(legacy).Issues(ctx, scope, desk.ID); err != nil || len(stillOpen) != 0 {
					t.Fatalf("resolution was lost on rollback: %+v %v", stillOpen, err)
				}
			}
		})
	}
}
