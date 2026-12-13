package metering

import (
	"testing"
	"time"
)

// TestDesktopSessionLifecycleIsOneRow pins the shape the audit trail has to have:
// one session, one row, opened at creation and closed at end — because the
// question this table exists for ("who watched which screen, from when to when")
// cannot be answered by a table that records only attempts.
func TestDesktopSessionLifecycleIsOneRow(t *testing.T) {
	service := newTestService(t)
	at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	endedAt := time.Now().UTC().Format(time.RFC3339Nano)

	if err := service.RecordDesktopSession(DesktopSessionRecord{
		SessionID: "dv_1", TenantID: "t1", UserID: "u1", NodeID: "n1",
		Target: "127.0.0.1:5900", Allowed: true, Reason: "session created", At: at,
	}); err != nil {
		t.Fatalf("record start: %v", err)
	}
	if err := service.RecordDesktopSession(DesktopSessionRecord{
		SessionID: "dv_1", TenantID: "t1", UserID: "u1", NodeID: "n1",
		Target: "127.0.0.1:5900", Allowed: true, At: at,
		EndedAt: endedAt, Outcome: "client closed",
	}); err != nil {
		t.Fatalf("record end: %v", err)
	}

	rows, err := service.DesktopSessions("t1", time.Now().Add(-time.Hour), 0)
	if err != nil {
		t.Fatalf("DesktopSessions: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 (start and end must land on the same row): %#v", len(rows), rows)
	}
	row := rows[0]
	if row.SessionID != "dv_1" || row.NodeID != "n1" || row.UserID != "u1" || row.Target != "127.0.0.1:5900" {
		t.Fatalf("row = %#v", row)
	}
	if row.EndedAt != endedAt {
		t.Errorf("ended_at = %q, want %q", row.EndedAt, endedAt)
	}
	if row.Outcome != "client closed" {
		t.Errorf("outcome = %q", row.Outcome)
	}
}

// TestDesktopSessionEndWithoutStartIsRecorded: an end event must never be lost
// just because the start write failed (or the session was refused mid-flight).
// A missing row would make a session that DID happen invisible in the trail.
func TestDesktopSessionEndWithoutStartIsRecorded(t *testing.T) {
	service := newTestService(t)
	if err := service.RecordDesktopSession(DesktopSessionRecord{
		SessionID: "dv_orphan", NodeID: "n1", Allowed: false, Reason: "node offline",
		EndedAt: time.Now().UTC().Format(time.RFC3339Nano), Outcome: "dial failed",
	}); err != nil {
		t.Fatalf("record end: %v", err)
	}
	rows, err := service.DesktopSessions("", time.Now().Add(-time.Hour), 0)
	if err != nil {
		t.Fatalf("DesktopSessions: %v", err)
	}
	if len(rows) != 1 || rows[0].SessionID != "dv_orphan" || rows[0].EndedAt == "" {
		t.Fatalf("rows = %#v, want one closed orphan row", rows)
	}
}

// TestDesktopSessionDialFailureIsRecordedNotDropped is the regression test for the
// defect found in the POC run: a session refused at dial time reported a SECOND
// event under the session id the creation event had already inserted, the plain
// INSERT hit "UNIQUE constraint failed: desktop_session_audit.session_id", and the
// refusal — the one event this table exists for — was silently lost (only a WARN
// in the log proved it had ever been attempted).
//
// The invariant asserted here is the acceptance criterion: after created → refused,
// the trail holds exactly one row for that session, it is closed, allowed=false,
// and its reason carries the REAL cause (not a generic "denied").
func TestDesktopSessionDialFailureIsRecordedNotDropped(t *testing.T) {
	service := newTestService(t)
	at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	const realCause = `forward target not allowed: add "127.0.0.1:5900" to control.forward_allow`

	// 1. Creation: the row is opened as allowed.
	if err := service.RecordDesktopSession(DesktopSessionRecord{
		SessionID: "dv_dial", TenantID: "t1", UserID: "u1", NodeID: "n1",
		Target: "127.0.0.1:5900", Allowed: true, Reason: "session created", At: at,
	}); err != nil {
		t.Fatalf("record start: %v", err)
	}
	// 2. Dial refused: the end event must NOT fail, must NOT create a second row.
	if err := service.RecordDesktopSession(DesktopSessionRecord{
		SessionID: "dv_dial", TenantID: "t1", UserID: "u1", NodeID: "n1",
		Target: "127.0.0.1:5900", Allowed: false, Reason: realCause,
		At:      time.Now().UTC().Format(time.RFC3339Nano),
		EndedAt: time.Now().UTC().Format(time.RFC3339Nano), Outcome: "dial failed",
	}); err != nil {
		t.Fatalf("record dial failure: %v (this is the UNIQUE-conflict defect)", err)
	}

	rows, err := service.DesktopSessions("t1", time.Now().Add(-time.Hour), 0)
	if err != nil {
		t.Fatalf("DesktopSessions: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1: the refusal must land on the created row, not vanish or duplicate: %#v", len(rows), rows)
	}
	row := rows[0]
	if row.Allowed {
		t.Errorf("allowed = true, want false: a refused dial must not read as a successful view")
	}
	if row.Reason != realCause {
		t.Errorf("reason = %q, want the real cause %q", row.Reason, realCause)
	}
	if row.EndedAt == "" {
		t.Errorf("ended_at empty: the refused session was left open")
	}
	if row.Outcome != "dial failed" {
		t.Errorf("outcome = %q, want %q", row.Outcome, "dial failed")
	}
}

// TestDesktopSessionRepeatedStartDoesNotConflict covers the other half of the same
// defect: any second non-closing report under an existing id must refresh the row
// rather than abort on the unique index (the store must never lose an audit event
// because of an insert-order assumption).
func TestDesktopSessionRepeatedStartDoesNotConflict(t *testing.T) {
	service := newTestService(t)
	if err := service.RecordDesktopSession(DesktopSessionRecord{
		SessionID: "dv_dup", TenantID: "t1", NodeID: "n1", Allowed: true, Reason: "session created",
	}); err != nil {
		t.Fatalf("record start: %v", err)
	}
	if err := service.RecordDesktopSession(DesktopSessionRecord{
		SessionID: "dv_dup", TenantID: "t1", NodeID: "n1", Allowed: false, Reason: "revoked before use",
	}); err != nil {
		t.Fatalf("repeat start: %v", err)
	}
	rows, err := service.DesktopSessions("t1", time.Now().Add(-time.Hour), 0)
	if err != nil {
		t.Fatalf("DesktopSessions: %v", err)
	}
	if len(rows) != 1 || rows[0].Allowed || rows[0].Reason != "revoked before use" {
		t.Fatalf("rows = %#v, want one row refreshed to allowed=false", rows)
	}
}

// TestDesktopSessionsAreTenantScoped: the list names which screens a tenant
// watched, so one tenant's query must never include another's rows.
func TestDesktopSessionsAreTenantScoped(t *testing.T) {
	service := newTestService(t)
	_ = service.RecordDesktopSession(DesktopSessionRecord{SessionID: "dv_a", TenantID: "t1", NodeID: "n1"})
	_ = service.RecordDesktopSession(DesktopSessionRecord{SessionID: "dv_b", TenantID: "t2", NodeID: "n2"})

	mine, err := service.DesktopSessions("t1", time.Now().Add(-time.Hour), 0)
	if err != nil {
		t.Fatalf("DesktopSessions: %v", err)
	}
	if len(mine) != 1 || mine[0].SessionID != "dv_a" {
		t.Fatalf("t1 rows = %#v, want only dv_a", mine)
	}

	all, err := service.AllDesktopSessions(time.Now().Add(-time.Hour), 0)
	if err != nil {
		t.Fatalf("AllDesktopSessions: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("operator view rows = %d, want 2", len(all))
	}
}

// TestRecordDesktopSessionQuietSurvivesClosedStore: an audit write must never be
// able to fail a user's viewing request (same trade-off RecordQuiet documents).
func TestRecordDesktopSessionQuietSurvivesClosedStore(t *testing.T) {
	service := newTestService(t)
	if err := service.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	service.RecordDesktopSessionQuiet(DesktopSessionRecord{SessionID: "dv_1", NodeID: "n1"})
}
