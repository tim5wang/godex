package memorymigration

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/workcontextmemory"
)

func TestDesktopCutoverCaptureRecovery(t *testing.T) {
	for _, action := range []string{"retry", "rollback"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "work-contexts.sqlite")
			legacy, err := workcontext.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer legacy.Close()
			scope := workcontext.Scope{TenantID: "t", OwnerID: "alice"}
			desk, err := legacy.Create(ctx, scope, workcontext.ContextInput{Title: "capture"})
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
				s, err := OpenManagedDesktopFacts(path)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.Close() })
				return s
			}
			pilot := openPilot()
			remember := workcontext.FactInput{Title: "Reminder", Content: "Retain the screenshot", Scope: "desktop", Kind: "method"}
			first, added, err := pilot.CreateObservation(ctx, scope, desk.ID, remember)
			if err != nil || !added || first.Status != "candidate" {
				t.Fatal(first, added, err)
			}
			firstV, err := pilot.Fact(ctx, scope, desk.ID, first.ID)
			if err != nil || firstV.SourceSessionID != "" || firstV.SourceTurnID != "" {
				t.Fatalf("provenance default changed unexpectedly: %+v %v", firstV, err)
			}
			deadline := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
			archived, err := pilot.ReviewFact(ctx, scope, desk.ID, first.ID,
				workcontext.FactReview{Status: "archived", IfVersion: first.Version, ValidUntil: &deadline})
			if err != nil {
				t.Fatal(err)
			}
			other := workcontext.Scope{TenantID: scope.TenantID, OwnerID: "bob"}
			if _, _, err := pilot.CreateObservation(ctx, other, desk.ID, remember); !errors.Is(err, workcontext.ErrNotFound) {
				t.Fatalf("foreign capture: %v", err)
			}
			job := workcontext.ExtractionJob{ContextID: desk.ID, SessionID: "s", TurnID: "t",
				Sources: []workcontext.ExtractionSource{{ID: "user", Kind: "user_statement", Text: "Keep this evidence", SHA256: strings.Repeat("a", 64)}}}
			if queued, err := pilot.EnqueueMemoryExtraction(ctx, scope, job); err != nil || !queued {
				t.Fatal(queued, err)
			}
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.ExecContext(ctx, "UPDATE wc_memory_extractions SET attempt=2"); err != nil {
				t.Fatal(err)
			}
			claimed, err := pilot.ClaimMemoryExtraction(ctx, scope, desk.ID, false, time.Now())
			if err != nil || claimed == nil || claimed.Attempt != 3 {
				t.Fatal(claimed, err)
			}
			valid := workcontext.ExtractedObservation{Title: "Evidence", Content: "Keep this evidence", Kind: "method", SourceIDs: []string{"user"}}
			invalid := valid
			invalid.SourceIDs = []string{"unknown"}
			result := workcontext.ExtractionResult{Observations: []workcontext.ExtractedObservation{valid, invalid}}
			if err := pilot.FinishMemoryExtraction(ctx, scope, *claimed, result, nil); !errors.Is(err, workcontext.ErrInvalid) {
				t.Fatalf("invalid source accepted: %v", err)
			}
			if facts, err := pilot.Facts(ctx, scope, desk.ID); err != nil || len(facts) != 1 {
				t.Fatalf("partial capture leaked: %v %v", facts, err)
			}
			if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_extraction_ack BEFORE UPDATE ON wc_memory_extractions
				WHEN NEW.status='completed' BEGIN SELECT RAISE(ABORT,'test acknowledgement failure'); END`); err != nil {
				t.Fatal(err)
			}
			result.Observations = []workcontext.ExtractedObservation{valid, valid}
			if err := pilot.FinishMemoryExtraction(ctx, scope, *claimed, result, nil); err == nil || !strings.Contains(err.Error(), "acknowledgement failure") {
				t.Fatalf("failed to exercise acknowledgement failure: %v", err)
			}
			facts, err := pilot.Facts(ctx, scope, desk.ID)
			if err != nil || len(facts) != 2 || facts[0].Status != "observed" || facts[0].VerifiedAt != "" {
				t.Fatalf("expected one unverified capture before recovery: %v %v", facts, err)
			}
			observation := facts[0]
			proof := workcontext.VerificationEvidence{Successful: true, ToolCallID: "proof", ToolName: "read_file",
				OutputSHA256: strings.Repeat("b", 64), Excerpt: "evidence found", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
			confirm := workcontext.VerificationOperation{Action: "confirm", FactID: observation.ID, IfVersion: observation.Version,
				Reason: "checked the source", Evidence: []workcontext.VerificationEvidence{proof}}
			replace := workcontext.VerificationOperation{Action: "replace", FactID: observation.ID, IfVersion: observation.Version + 1,
				Reason: "corrected from the same source", Evidence: []workcontext.VerificationEvidence{proof},
				Replacement: &workcontext.FactInput{Title: "Revised evidence", Content: "Use the verified reference"}}
			stale := replace
			stale.IfVersion = observation.Version
			if _, err := pilot.ApplyMemoryVerification(ctx, scope, desk.ID, "s", "verify", []workcontext.VerificationOperation{confirm, stale}); !errors.Is(err, workcontext.ErrConflict) {
				t.Fatalf("stale verification batch accepted: %v", err)
			}
			if current, err := pilot.Fact(ctx, scope, desk.ID, observation.ID); err != nil || current != observation {
				t.Fatalf("partial verification escaped: %v %v", current, err)
			}
			verified, err := pilot.ApplyMemoryVerification(ctx, scope, desk.ID, "s", "verify", []workcontext.VerificationOperation{confirm, replace})
			if err != nil || len(verified.Entries) != 2 || len(verified.Entries[1].Changes) != 2 {
				t.Fatalf("verification batch: %+v %v", verified, err)
			}
			replacement := verified.Entries[1].Changes[1].After
			if current, err := pilot.Fact(ctx, scope, desk.ID, replacement.ID); err != nil || current != replacement || !current.Current(time.Now()) {
				t.Fatalf("audit differs from confirmed replacement: %v %v", current, err)
			}
			freeze := true
			locked, err := pilot.EditMemoryFact(ctx, scope, desk.ID, replacement.ID, workcontext.HumanFactEdit{
				Frozen: &freeze, IfVersion: replacement.Version, Reason: "Preserve verified reference",
			})
			if err != nil || !locked.Frozen || !locked.Current(time.Now()) {
				t.Fatalf("curation in gmem: %+v %v", locked, err)
			}
			if err := pilot.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "DROP TRIGGER fail_extraction_ack"); err != nil {
				t.Fatal(err)
			}
			var reopened *workcontext.Store
			if action == "rollback" {
				if _, err := trial.rollback(ctx); err != nil {
					t.Fatal(err)
				}
				reopened = legacy
			} else {
				reopened = openPilot()
				later := time.Now().Add(2 * time.Minute)
				targets, err := reopened.PendingExtractionTargets(ctx, false, later)
				if err != nil || len(targets) != 1 || targets[0].ContextID != desk.ID {
					t.Fatal(targets, err)
				}
				if next, err := reopened.ClaimMemoryExtraction(ctx, scope, desk.ID, false, later); err != nil || next != nil {
					t.Fatalf("committed receipt prompted another model attempt: %v %v", next, err)
				}
			}
			history, err := reopened.ExtractionHistory(ctx, scope, desk.ID)
			if err != nil || len(history) != 1 || history[0]["status"] != "completed" {
				t.Fatal(history, err)
			}
			receipt := history[0]["result"].(map[string]any)
			if receipt["added"] != 1.0 || receipt["duplicates"] != 1.0 {
				t.Fatalf("capture receipt lost the original counts: %v", receipt)
			}
			verificationHistory, err := workcontextmemory.New(reopened).VerificationHistory(ctx, scope, desk.ID, "s", "verify")
			if err != nil || len(verificationHistory) != 1 || verificationHistory[0].ID != verified.ID ||
				verificationHistory[0].Entries[1].Changes[1].After != replacement {
				t.Fatalf("verification receipt lost by %s: %+v %v", action, verificationHistory, err)
			}
			current, err := reopened.Fact(ctx, scope, desk.ID, replacement.ID)
			if err != nil || current != locked {
				t.Fatalf("lock lost after %s: %+v %v", action, current, err)
			}
			if _, err := reopened.ReviewFact(ctx, scope, desk.ID, locked.ID, workcontext.FactReview{Status: "archived", IfVersion: locked.Version}); !errors.Is(err, workcontext.ErrConflict) {
				t.Fatalf("frozen fact accepted review after %s: %v", action, err)
			}
			reverted, err := reopened.EditMemoryFact(ctx, scope, desk.ID, locked.ID, workcontext.HumanFactEdit{Undo: true,
				Previous: &replacement, IfVersion: locked.Version, Reason: "Undo freeze"})
			if err != nil || reverted.Frozen || reverted.Version != locked.Version+1 {
				t.Fatalf("audit-based undo after %s: %+v %v", action, reverted, err)
			}
			explicit := workcontext.ExtractionSource{ID: "user", Kind: "user_statement", Interactive: true,
				Text: "记住这个桌面决定：使用 src/client.go", SHA256: strings.Repeat("c", 64)}
			addition := workcontext.ExtractionJob{ContextID: desk.ID, SessionID: "s", TurnID: "explicit",
				Sources: []workcontext.ExtractionSource{explicit}}
			if queued, err := reopened.EnqueueMemoryExtraction(ctx, scope, addition); err != nil || !queued {
				t.Fatalf("queue explicit memory after %s: %v %v", action, queued, err)
			}
			claimed, err = reopened.ClaimMemoryExtraction(ctx, scope, desk.ID, false, time.Now())
			if err != nil || claimed == nil {
				t.Fatalf("claim explicit memory: %+v %v", claimed, err)
			}
			direct, ok := workcontext.ExplicitDesktopMemory(explicit)
			if !ok {
				t.Fatal("explicit request was not recognized")
			}
			if err := reopened.FinishMemoryExtraction(ctx, scope, *claimed, workcontext.ExtractionResult{
				Observations: []workcontext.ExtractedObservation{direct},
			}, nil); err != nil {
				t.Fatalf("confirm explicit after %s: %v", action, err)
			}
			currentFacts, err := reopened.RecallCurrent(ctx, scope, desk.ID, "src/client.go")
			if err != nil || len(currentFacts) != 1 || currentFacts[0].Content != direct.Content || currentFacts[0].Provenance != "human_report" ||
				currentFacts[0].SourceSessionID != "s" || currentFacts[0].SourceTurnID != "explicit" {
				t.Fatalf("confirmed memory not recallable after %s: %+v %v", action, currentFacts, err)
			}
			entities, err := workcontextmemory.New(reopened).Entities(ctx, scope, desk.ID, "client.go", 0, 10)
			if err != nil || len(entities.Items) == 0 || !entities.Items[0].Active {
				t.Fatalf("current fact not visible in the concept browser: %+v %v", entities, err)
			}
			if again, added, err := reopened.CreateObservation(ctx, scope, desk.ID, remember); err != nil || added || again != archived {
				t.Fatalf("remember dedup key lost on %s: %+v %v %v", action, again, added, err)
			}
		})
	}
}
