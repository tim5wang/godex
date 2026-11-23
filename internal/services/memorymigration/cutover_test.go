//go:build gmem_probe

package memorymigration

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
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
)

type failedCutoverOutput struct{}

func (failedCutoverOutput) Write([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestDesktopCutoverRehearsal(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "work-contexts.sqlite")
	legacy, err := workcontext.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	owner := workcontext.Scope{TenantID: "tenant-a", OwnerID: "alice"}
	peer := workcontext.Scope{TenantID: owner.TenantID, OwnerID: "bob"}
	outsider := workcontext.Scope{TenantID: "tenant-b", OwnerID: owner.OwnerID}
	create := func(scope workcontext.Scope, title string) string {
		t.Helper()
		d, err := legacy.Create(ctx, scope, workcontext.ContextInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return d.ID
	}
	pilot, sameOwner := create(owner, "pilot"), create(owner, "other")
	sameTenant, otherTenant := create(peer, "peer"), create(outsider, "other tenant")
	observe := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	expiry := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	save := func(scope workcontext.Scope, id, title string, until string) (workcontext.Fact, error) {
		return legacy.CreateFact(ctx, scope, id, workcontext.FactInput{
			Title: title, Content: title + " service settings", Scope: `{"service":"demo"}`,
			Source: "report://cutover/review", ObservedAt: observe, ValidUntil: until,
		})
	}
	initial, err := save(owner, pilot, "old evidence", "")
	if err != nil {
		t.Fatal(err)
	}
	initial, err = legacy.ReviewFact(ctx, owner, pilot, initial.ID, workcontext.FactReview{IfVersion: initial.Version, Status: "confirmed"})
	if err != nil {
		t.Fatal(err)
	}
	expiring, err := save(owner, sameOwner, "other expiring fact", expiry)
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{"first", "second"} {
		if _, err := legacy.LinkSession(ctx, owner, pilot, workcontext.SessionLink{SessionID: session, Topic: session}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := legacy.LinkSession(ctx, owner, sameOwner, workcontext.SessionLink{SessionID: "second", Topic: "also linked"}); err != nil {
		t.Fatal(err)
	}

	op := uuid.NewString()
	dir := filepath.Join(t.TempDir(), "trial")
	args := func(action string, scope workcontext.Scope, extra ...string) []string {
		return append([]string{"cutover", action, "-desktop-db", path, "-tenant", scope.TenantID, "-owner", scope.OwnerID,
			"-desktop", pilot, "-operation", op, "-trial-dir", dir}, extra...)
	}
	run := func(action string, extra ...string) cutoverReport {
		t.Helper()
		var buf bytes.Buffer
		if err := Run(ctx, args(action, owner, extra...), &buf); err != nil {
			t.Fatal(err)
		}
		var result cutoverReport
		if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	fails := func(action string, extra ...string) {
		t.Helper()
		if err := Run(ctx, args(action, owner, extra...), io.Discard); err == nil {
			t.Fatalf("%s should have failed", action)
		}
	}
	for _, who := range []workcontext.Scope{peer, outsider} {
		if err := Run(ctx, args("prepare", who), io.Discard); !errors.Is(err, workcontext.ErrNotFound) {
			t.Fatalf("disallowed scope: %v", err)
		}
	}
	// Break the backup before prewrite, after the source freeze can commit.
	trial := cutoverTrial{store: legacy, directory: filepath.Join(dir, op), scope: owner, desktop: pilot, operation: op}
	source := filepath.Join(trial.directory, "source")
	writeFile(t, source, []byte("injected backup failure"))
	fails("prepare")
	frozen := run("status")
	if frozen.Phase != workcontext.FactCutoverFrozen || frozen.SourceHash == "" {
		t.Fatalf("lost freeze receipt: %+v", frozen)
	}
	if _, err := save(owner, pilot, "blocked write", ""); !errors.Is(err, workcontext.ErrConflict) {
		t.Fatalf("legacy write was not fenced: %v", err)
	}
	oldWriter, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer oldWriter.Close()
	if _, err := oldWriter.ExecContext(ctx, "UPDATE wc_facts SET title='blocked' WHERE id=?", initial.ID); err == nil || !strings.Contains(err.Error(), "partition is frozen") {
		t.Fatalf("legacy SQL writer bypassed the freeze trigger: %v", err)
	}
	if _, err := legacy.ReviewFact(ctx, owner, pilot, initial.ID, workcontext.FactReview{IfVersion: initial.Version, Status: "rejected"}); err == nil {
		t.Fatal("legacy review was accepted while frozen")
	}
	if err := legacy.UnlinkSession(ctx, owner, pilot, "second"); err != nil {
		t.Fatal(err)
	}
	for session, want := range map[string]string{"first": pilot, "second": sameOwner} {
		scope, target, err := legacy.SessionBinding(ctx, session)
		if err != nil || scope != owner || target != want {
			t.Fatalf("session binding %q: %v %q %v", session, scope, target, err)
		}
	}
	for scope, target := range map[workcontext.Scope]string{owner: sameOwner, peer: sameTenant, outsider: otherTenant} {
		if _, err := save(scope, target, "unfenced", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := legacy.ExpireFacts(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	expired, err := legacy.Fact(ctx, owner, sameOwner, expiring.ID)
	if err != nil || expired.Status != "stale" {
		t.Fatalf("unrelated expiry: %+v, %v", expired, err)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}

	prepared := run("prepare")
	digest := prepared.Plan.MappingHash
	if digest == "" || prepared.SourceHash != frozen.SourceHash || run("prepare").Plan.MappingHash != digest {
		t.Fatal("preparation changed the source watermark")
	}
	dbPath, err := trial.target(ctx, digest)
	if err != nil {
		t.Fatal(err)
	}
	// Crash before switch with a missing target. The freeze and import receipt
	// remain actionable after a new command process opens the same database.
	if err := os.Rename(dbPath, dbPath+".held"); err != nil {
		t.Fatal(err)
	}
	fails("commit", "-expect-hash", digest)
	if run("status").Phase != workcontext.FactCutoverFrozen {
		t.Fatal("missing target activated a cutover")
	}
	if err := os.Rename(dbPath+".held", dbPath); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, args("commit", owner, "-expect-hash", digest), failedCutoverOutput{}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("lost switch response: %v", err)
	}
	active := run("commit", "-expect-hash", digest).FactCutover
	if active.Phase != workcontext.FactCutoverGmem {
		t.Fatalf("lost activation receipt: %+v", active)
	}
	for _, who := range []workcontext.Scope{peer, outsider} {
		if err := Run(ctx, args("status", who), io.Discard); !errors.Is(err, workcontext.ErrNotFound) {
			t.Fatalf("active receipt leaked to %v: %v", who, err)
		}
	}
	fails("cancel")

	err = legacy.UseFactCutover(ctx, owner, pilot, op, func(c workcontext.FactCutover, baseline []workcontext.Fact) error {
		_, err := trial.Change(ctx, c, baseline, func(facts map[string]workcontext.Fact) ([]workcontext.Fact, error) {
			first := facts[initial.ID]
			first.Status = "superseded"
			first.Version++
			stale := workcontext.Fact{ID: "nonexistent", Version: 2}
			return []workcontext.Fact{first, stale}, nil
		})
		if !errors.Is(err, workcontext.ErrConflict) {
			t.Fatalf("second change should conflict: %v", err)
		}
		facts, err := trial.Facts(ctx, c, baseline)
		if err == nil && !slices.Equal(facts, []workcontext.Fact{initial}) {
			t.Fatalf("failed batch changed the authoritative facts: %+v", facts)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	changePath := filepath.Join(dir, "change.json")
	writeChange := func(change factChange) {
		t.Helper()
		writeJSON(t, changePath, change)
	}
	change := func(after workcontext.Fact, prev int) factChangeReceipt {
		t.Helper()
		writeChange(factChange{ID: uuid.New(), IfVersion: prev, After: after})
		var out bytes.Buffer
		if err := Run(ctx, args("change", owner, "-change-file", changePath), &out); err != nil {
			t.Fatal(err)
		}
		var receipt factChangeReceipt
		if err := json.Unmarshal(out.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	after := workcontext.Fact{ID: "fresh-fact", Title: "selector", Content: "original selection",
		Status: "candidate", Scope: `{"service":"demo"}`, Source: "report://cutover/new", ObservedAt: observe}
	candidate := change(after, 0)
	after.Content = "revised selection"
	after.Scope = `{"service":"new-scope"}`
	revised := change(after, candidate.Fact.Version)
	after.Status = "confirmed"
	input := factChange{ID: uuid.New(), IfVersion: revised.Fact.Version, After: after}
	writeChange(input)
	if err := Run(ctx, args("change", owner, "-change-file", changePath), failedCutoverOutput{}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("lost change response: %v", err)
	}
	var replay bytes.Buffer
	if err := Run(ctx, args("change", owner, "-change-file", changePath), &replay); err != nil {
		t.Fatal(err)
	}
	var confirmed factChangeReceipt
	if err := json.Unmarshal(replay.Bytes(), &confirmed); err != nil || confirmed.Fact.Version != 3 || confirmed.Projection != 1 {
		t.Fatalf("duplicate request changed version: %+v, %v", confirmed, err)
	}
	if err := trial.useTarget(ctx, active, func(ports store.Ports) error {
		m, err := ports.Store.GetMemory(ctx, MemoryID(trial.key(), confirmed.Fact.ID))
		if err != nil {
			return err
		}
		if m.Content != "revised selection" || m.Version != 1 || m.TInvalid != 0 {
			t.Fatalf("active gmem record: %+v", m)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	input.After.Content = "conflicting request body"
	writeChange(input)
	fails("change", "-change-file", changePath)
	after.Status = "rejected"
	withdrawn := change(after, confirmed.Fact.Version)
	after.Status = "confirmed"
	writeChange(factChange{ID: uuid.New(), IfVersion: withdrawn.Fact.Version, After: after})
	fails("change", "-change-file", changePath)
	initial.Status, initial.ValidUntil = "stale", expiry
	ended := change(initial, initial.Version)
	if ended.Projection != 2 || ended.Invalid == 0 || withdrawn.Projection != 2 || withdrawn.Invalid == 0 {
		t.Fatalf("recall invalidation was not recorded: %+v %+v", ended, withdrawn)
	}
	baseline, err := legacy.FrozenFacts(ctx, owner, pilot, op)
	if err != nil || len(baseline) != 1 || baseline[0].Version != initial.Version {
		t.Fatalf("gmem changes leaked to the frozen store: %+v, %v", baseline, err)
	}

	// Stage a gmem-only record without a reverse mapping. Preserve both the
	// database and the coordination report before restoring a known-good copy.
	clean := fileHash(t, dbPath)
	cleanBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := trial.useTarget(ctx, active, func(ports store.Ports) error {
		_, err := recall.NewWriter(ports).PutMemory(ctx, store.Memory{ID: "unsupported", Scope: store.ScopeProject,
			Kind: store.KindSemantic, Content: "unmapped fixture", TCreated: time.Now().Unix(), TValid: time.Now().Unix()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fails("rollback")
	reports, err := filepath.Glob(filepath.Join(trial.directory, "coordination-*.json"))
	if err != nil || len(reports) != 1 || run("status").Phase != workcontext.FactCutoverGmem {
		t.Fatalf("unrepresentable record did not retain authority: %v, %v", reports, err)
	}
	if err := os.Rename(dbPath, dbPath+".coordination"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dbPath, cleanBytes)
	if err := Run(ctx, args("rollback", owner), failedCutoverOutput{}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("lost rollback response: %v", err)
	}
	if run("rollback").Phase != workcontext.FactCutoverLegacy || fileHash(t, dbPath) != clean {
		t.Fatal("rollback receipt or retained gmem copy changed")
	}
	for _, entry := range []factChangeReceipt{withdrawn, ended} {
		got, err := legacy.Fact(ctx, owner, pilot, entry.Fact.ID)
		if err != nil || got != entry.Fact {
			t.Fatalf("reverse projection differs: %+v, %v", got, err)
		}
	}
	fails("change", "-change-file", changePath)
	if _, err := save(owner, pilot, "legacy reopened", ""); err != nil {
		t.Fatal(err)
	}
}
