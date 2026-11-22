package mintui

import (
	"strings"
	"testing"

	rtbackend "github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/toolruntime"
)

func TestCapabilitiesCommandInspectAndRevoke(t *testing.T) {
	session, tui := newSessionWithCapturingTUI()
	backend := newFakeBackend()
	session.backend = backend
	backend.snap.Turns = []rtbackend.TurnRecord{
		{ID: "older", Capabilities: &toolruntime.TaskCapabilitySummary{State: "released", CallLimit: 4}},
		{ID: "current", Status: "pending_approval", Capabilities: &toolruntime.TaskCapabilitySummary{
			State: "waiting_approval", CallLimit: 4, CallsStarted: 2,
			Resource: "work_context://desktop", Authorization: "desktop_session_role", PolicyVersion: "desktop-architecture/v1",
			Selected: []string{"desktop_architecture_preview"},
			LastApprovalWait: toolruntime.TaskCapabilityApprovalWait{
				Tool: "tool_exchange", Action: "mutate", RequestID: "approval-123",
			},
			Receipts: []toolruntime.TaskCapabilityReceipt{
				{Action: "desktop_architecture_preview", Status: "completed", Ref: "preview-ref"},
				{Action: "desktop_architecture_preview", Status: "unknown"},
			},
		}},
		{ID: "without-scope"},
	}
	if err := session.dispatchInput(t.Context(), backend.sess.SessionID, "/capabilities"); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"current", "paused for approval", "2 / 4 calls used", "work_context://desktop", "preview-ref", "unknown", "Last approval pause · tool_exchange · mutate · approval-123"} {
		if !strings.Contains(tui.buf.String(), text) {
			t.Fatalf("summary did not contain %q: %s", text, tui.buf.String())
		}
	}
	older, err := session.capabilitiesCommand(t.Context(), backend.sess.SessionID, []string{"older"})
	if err != nil || !strings.Contains(older, "released") {
		t.Fatalf("historical turn = %q, %v", older, err)
	}
	if _, err := session.capabilitiesCommand(t.Context(), backend.sess.SessionID, []string{"revoke"}); err == nil || backend.revokedTurn != "" {
		t.Fatal("revoke without a turn ID should require a target")
	}
	single, err := session.capabilitiesCommand(t.Context(), backend.sess.SessionID, []string{"revoke", "current", "desktop_architecture_preview"})
	if err != nil || !strings.Contains(single, "Revoked actions desktop_architecture_preview") || !strings.Contains(single, "paused for approval · 2 / 4 calls used") {
		t.Fatalf("single-action revoke = %q, %v", single, err)
	}
	if err := session.dispatchInput(t.Context(), backend.sess.SessionID, "/capabilities revoke current"); err != nil {
		t.Fatal(err)
	}
	if backend.revokedTurn != "current" || !strings.Contains(tui.buf.String(), "revoked · 2 / 4 calls used") || backend.executeCount() != 0 || backend.asyncCalls != 0 {
		t.Fatalf("expected targeted revocation outside the turn execution path: %s", tui.buf.String())
	}
}
