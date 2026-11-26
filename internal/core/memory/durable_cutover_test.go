package memory

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/platform/processlock"
)

func TestDurableCutoverLifecycle(t *testing.T) {
	base := t.TempDir()
	owner := Owner{TenantID: "team-a", UserID: "alice"}
	m := PersonalManager(base, owner)
	save := SaveInput{Title: "Quartz rescue", Type: TypeWorkflow, Summary: "Offline rescue runbook", Content: "Quartz logs are in the offline vault"}
	initial, err := NewScopedManager(base, m.Scope()).Remember(save)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(m.Dir(), initial.File)
	frozen, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	op := uuid.New()
	receipt, err := m.CutoverDurable(t.Context(), op)
	if err != nil || receipt.Phase != "gmem" || receipt.Records != 1 {
		t.Fatalf("cutover = %+v %v", receipt, err)
	}
	if repeated, err := m.CutoverDurable(t.Context(), op); err != nil || repeated != receipt {
		t.Fatalf("cutover replay = %+v %v", repeated, err)
	}
	reopened := PersonalManager(base, owner)
	revision := reopened.ContextRevision()
	expiry := time.Now().Add(-time.Minute)
	updated, err := reopened.Update(UpdateInput{Match: ForgetInput{File: initial.File}, Title: initial.Title,
		Summary: initial.Summary, Type: initial.Type, Content: "Quartz logs moved to the tested vault", ExpiresAt: &expiry})
	if err != nil || updated.ID != initial.ID || updated.File != initial.File || reopened.ContextRevision() == revision {
		t.Fatalf("durable update = %+v %v", updated, err)
	}
	if records, err := reopened.Search(SearchOptions{Query: "quartz"}); err != nil || len(records) != 0 {
		t.Fatalf("expired memory recalled: %+v %v", records, err)
	}
	if record, err := reopened.Get(initial.ID); err != nil || record.Content != "Quartz logs moved to the tested vault" || !record.ExpiresAt.Equal(expiry) {
		t.Fatalf("retained expired memory: %+v %v", record, err)
	}
	newExpiry := time.Time{}
	if _, err := reopened.Update(UpdateInput{Match: ForgetInput{File: initial.File}, Title: initial.Title,
		Summary: initial.Summary, Type: initial.Type, Content: save.Content, ExpiresAt: &newExpiry}); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Archive(ForgetInput{File: initial.File}); err != nil {
		t.Fatal(err)
	}
	if records, err := reopened.Search(SearchOptions{Status: StatusArchived}); err != nil || len(records) != 1 {
		t.Fatalf("archive not listed: %+v %v", records, err)
	}
	if _, err := reopened.Restore(ForgetInput{File: initial.File}); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Forget(ForgetInput{File: initial.File}); err != nil {
		t.Fatal(err)
	}
	audit, err := reopened.ListAudit(1)
	if err != nil || len(audit) != 1 || audit[0].Action != AuditForget {
		t.Fatalf("forget audit = %+v %v", audit, err)
	}
	if _, err := reopened.RestoreAudit(audit[0].ID, "before"); err != nil {
		t.Fatal(err)
	}
	checked := false
	reopened.SetOriginValidation(func(Origin) bool { return checked }, nil)
	origin := &Origin{ContextID: "desk", FactID: "proof", FactVersion: 3, Applicability: "runbook"}
	added, err := NewExtractor(reopened).ProposeCandidate(Candidate{Title: "Approved repair", Content: "Verified repair proof",
		Summary: "Repair proof", Type: TypeWorkFact, Source: "workcontext://desk/facts/proof", Origin: origin})
	if err != nil || len(added) != 1 {
		t.Fatalf("proposal = %+v %v", added, err)
	}
	if _, err := reopened.AcceptCandidate(added[0].Fingerprint); err == nil {
		t.Fatal("accepted a candidate whose origin failed validation")
	}
	checked = true
	accepted, err := reopened.AcceptCandidate(added[0].Fingerprint)
	if err != nil || accepted.Origin == nil || *accepted.Origin != *origin {
		t.Fatalf("accepted = %+v %v", accepted, err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != string(frozen) {
		t.Fatal("legacy body changed during the pilot")
	}
	if _, err := os.Stat(filepath.Join(m.Dir(), accepted.File)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new body was written to the legacy directory: %v", err)
	}
	if repeated, err := reopened.CutoverDurable(t.Context(), op); err != nil || repeated != receipt {
		t.Fatalf("cutover replay after new writes = %+v %v", repeated, err)
	}
	for _, outsider := range []Owner{{TenantID: "team-b", UserID: owner.UserID}, {TenantID: owner.TenantID, UserID: "bob"}} {
		if rows, err := PersonalManager(base, outsider).Search(SearchOptions{Status: StatusAll}); err != nil || len(rows) != 0 {
			t.Fatalf("cross-owner records = %+v %v", rows, err)
		}
	}
	back, err := reopened.RollbackDurable(op)
	if err != nil || back.Phase != "legacy" || back.Records != 2 {
		t.Fatalf("rollback = %+v %v", back, err)
	}
	if repeated, err := m.RollbackDurable(op); err != nil || repeated != back {
		t.Fatalf("rollback replay = %+v %v", repeated, err)
	}
	if record, err := m.Get(accepted.ID); err != nil || record.Origin == nil || *record.Origin != *origin {
		t.Fatalf("rolled-back record = %+v %v", record, err)
	}
}

func TestFreshBoundMemoryRejectsOnlineRollbackAfterWindow(t *testing.T) {
	base := t.TempDir()
	owner := Owner{TenantID: "team", UserID: "alice"}
	save := SaveInput{Title: "First memory", Type: TypeWorkflow, Summary: "Verified runbook", Content: "Retain the verified runbook"}
	for name, open := range map[string]func() *Manager{
		"personal": func() *Manager { return PersonalManager(base, owner) },
		"session":  func() *Manager { return BoundSessionManager(base, owner, "node", "session") },
	} {
		t.Run(name, func(t *testing.T) {
			m := open()
			entry, err := m.Remember(save)
			if err != nil {
				t.Fatal(err)
			}
			marker, err := m.durableMarker()
			if err != nil || marker.Operation == uuid.Nil {
				t.Fatalf("first write did not provision gmem: %+v %v", marker, err)
			}
			if row, err := open().Get(entry.ID); err != nil || row.Content != save.Content {
				t.Fatalf("gmem record after reopen: %+v %v", row, err)
			}
			if _, err := m.RollbackDurable(marker.Operation); err == nil {
				t.Fatal("online rollback should require an offline migration operation")
			}
			local := SaveInput{Title: "After rollback", Type: TypeWorkflow, Summary: "Rollback check", Content: "Continue in gmem"}
			entry, err = open().Remember(local)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(m.Dir(), entry.File)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("post-cutover write returned to Markdown: %v", err)
			}
			if marker, err := m.durableMarker(); err != nil || marker.Operation == uuid.Nil {
				t.Fatalf("post-cutover write did not keep gmem: %+v %v", marker, err)
			}
		})
	}
}

func TestDurableRollbackRecoveryAndFence(t *testing.T) {
	m := PersonalManager(t.TempDir(), Owner{TenantID: "team", UserID: "alice"})
	lock, err := processlock.Acquire(filepath.Join(m.Dir(), ".durable-write.lock"))
	if err != nil {
		t.Fatal(err)
	}
	save := SaveInput{Title: "New runbook", Type: TypeWorkflow, Summary: "New runbook", Content: "New proof"}
	if _, err := m.Remember(save); !errors.Is(err, processlock.ErrLocked) {
		t.Fatalf("concurrent process write = %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	op := uuid.New()
	if _, err := m.CutoverDurable(t.Context(), op); err != nil {
		t.Fatal(err)
	}
	entry, err := m.Remember(save)
	if err != nil {
		t.Fatal(err)
	}
	marker, err := m.durableMarker()
	if err != nil {
		t.Fatal(err)
	}
	path := newGmemDurable(m.Dir(), marker).path
	if err := os.Rename(path, path+".hidden"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Search(SearchOptions{}); err == nil {
		t.Fatal("missing target fell back to Markdown")
	}
	if err := os.Rename(path+".hidden", path); err != nil {
		t.Fatal(err)
	}
	// Older binaries cannot take the new write fence. Detect direct edits
	// before publishing anything from the target back to Markdown.
	index := filepath.Join(m.Dir(), IndexFileName)
	raw, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RollbackDurable(op); err == nil {
		t.Fatal("rollback accepted a modified legacy index")
	}
	if err := os.WriteFile(index, raw, 0600); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(m.Dir(), entry.File)
	if err := os.Mkdir(blocker, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RollbackDurable(op); err == nil {
		t.Fatal("rollback unexpectedly published the blocked file")
	}
	if _, err := m.Remember(save); !errors.Is(err, errDurableRollback) {
		t.Fatalf("write during partial rollback = %v", err)
	}
	if row, err := m.Get(entry.ID); err != nil || row.Content != save.Content {
		t.Fatalf("read during partial rollback = %+v %v", row, err)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RollbackDurable(op); err != nil {
		t.Fatal(err)
	}
	if row, err := m.Get(entry.ID); err != nil || row.Content != save.Content {
		t.Fatalf("retried rollback = %+v %v", row, err)
	}
}
