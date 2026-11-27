package backend

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/toolruntime"
)

func TestDesktopCapabilitiesAutomaticallyResumeOriginalBeforeQueuedInput(t *testing.T) {
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		cfg.Runtime.Recovery.AutoResumeInterruptedTurns = true
		service := newTestService(cfg, &stubCaller{})
		ctx, session, turnID := seedScopedInterruption(t, service, "", "open")
		queued := message.NewTextEnvelope(message.SourceWeb, session.id, "owner", "A separate follow-up.", time.Now())
		if _, err := service.enqueueTurn(session, queued, QueueModeFollowUp); err != nil {
			t.Fatal(err)
		}

		caller := &stubCaller{responses: []protocol.Response{
			capabilityControlResponse("auto-status", "status", ""),
			capabilityControlResponse("auto-discover", "list", ""),
			capabilityControlResponse("auto-select", "select", readDesktopArchitecture),
			{Content: []protocol.Block{protocol.ToolUseBlock("auto-read", readDesktopArchitecture, nil)}},
			{Content: []protocol.Block{protocol.TextBlock("Resumed from the checkpoint.")}},
			{Content: []protocol.Block{protocol.TextBlock("Handled the separate follow-up.")}},
		}}
		restored := newTestService(cfg, caller)
		if _, err := restored.OpenSessionRef(ctx, *session.sessionRef()); err != nil {
			t.Fatal(err)
		}
		snapshot := waitForBackendSnapshot(t, restored, session.id, func(snapshot Snapshot) bool {
			return !snapshot.Running && len(snapshot.Turns) == 2 && snapshot.Turns[1].Status == "completed"
		})
		original := snapshot.Turns[0]
		if original.ID != turnID || original.Status != "completed" || original.AutoResume != automaticResumeAttempted ||
			original.Capabilities == nil || original.Capabilities.CallsStarted != 3 || len(original.Capabilities.Receipts) != 3 {
			t.Fatalf("automatic resume did not update the original turn: %+v", original)
		}
		var before toolruntime.TaskCapabilitySummary
		if err := json.Unmarshal([]byte(capabilityToolOutput(t, snapshot, "auto-status", false)), &before); err != nil ||
			before.CallLimit != desktopTaskCallLimit || before.CallsStarted != 2 || len(before.Active) != 0 || len(before.Receipts) != 2 ||
			before.Receipts[0].Ref != "saved-preview" || before.Receipts[1].Status != "unknown" {
			t.Fatalf("restored capabilities = %+v, %v", before, err)
		}
		if result := capabilityToolOutput(t, snapshot, "auto-discover", false); strings.Contains(result, previewDesktopArchitecture) {
			t.Fatalf("unknown preview was eligible for automatic retry: %s", result)
		}
		capabilityToolOutput(t, snapshot, "auto-read", false)
		followup := snapshot.Turns[1]
		if followup.Summary != queued.BodyText() || followup.Capabilities == nil || followup.Capabilities.CallsStarted != 0 {
			t.Fatalf("queued input inherited the recovered turn: %+v", followup)
		}
		caller.mu.Lock()
		requests := slices.Clone(caller.requests)
		caller.mu.Unlock()
		if len(requests) != 6 || !slices.Equal(taskSchemaNames(requests[0]), []string{taskCapabilitiesControl}) ||
			!slices.Equal(taskSchemaNames(requests[5]), []string{taskCapabilitiesControl}) {
			t.Fatalf("unexpected schema lifecycle in %d model requests", len(requests))
		}
	})
}

func TestDesktopCapabilitiesAutomaticallyResumePersistedPendingRevocation(t *testing.T) {
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		cfg.Runtime.Recovery.AutoResumeInterruptedTurns = true
		service := newTestService(cfg, &stubCaller{})
		ctx, session, turnID := seedScopedInterruption(t, service, automaticResumePending, "revoked")
		caller := &stubCaller{
			started: make(chan struct{}, 1), block: make(chan struct{}),
			responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("Continued without revoked capabilities.")}}},
		}
		restored := newTestService(cfg, caller)
		if _, err := restored.OpenSessionRef(ctx, *session.sessionRef()); err != nil {
			t.Fatal(err)
		}
		select {
		case <-caller.started:
		case <-time.After(3 * time.Second):
			t.Fatal("persisted automatic resume did not start")
		}
		stored, ok, err := restored.readSessionStoreData(t.Context(), session.id)
		if err != nil || !ok {
			t.Fatalf("read persisted turns: present=%v, err=%v", ok, err)
		}
		var turns []TurnRecord
		if err := json.Unmarshal(stored.Turns, &turns); err != nil {
			t.Fatal(err)
		}
		durable := turnRecordByID(turns, turnID)
		if durable.AutoResume != automaticResumeAttempted || durable.Status != "running" {
			t.Fatalf("model call started before the attempt was durable: %+v", durable)
		}
		close(caller.block)
		snapshot := waitForBackendSnapshot(t, restored, session.id, func(snapshot Snapshot) bool { return !snapshot.Running })
		if len(snapshot.Turns) != 1 {
			t.Fatalf("automatic resume created extra turns: %+v", snapshot.Turns)
		}
		record := snapshot.Turns[0]
		if record.ID != turnID || record.Status != "completed" || record.AutoResume != automaticResumeAttempted ||
			record.Capabilities == nil || record.Capabilities.State != "revoked" || record.Capabilities.CallsStarted != 2 {
			t.Fatalf("revoked task did not resume with the original state: %+v", record)
		}
		caller.mu.Lock()
		requests := slices.Clone(caller.requests)
		caller.mu.Unlock()
		if len(requests) != 1 || len(taskSchemaNames(requests[0])) != 0 {
			t.Fatalf("revoked scope was restored in %d model requests", len(requests))
		}
	})
}

func TestDesktopCapabilitiesPendingAutomaticResumeHonorsOptOut(t *testing.T) {
	cfg := newTestConfig(t)
	service := newTestService(cfg, &stubCaller{})
	ctx, session, turnID := seedScopedInterruption(t, service, automaticResumePending, "interrupted")
	caller := &stubCaller{responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("Unused.")}}}}
	restored := newTestService(cfg, caller)
	if _, err := restored.OpenSessionRef(ctx, *session.sessionRef()); err != nil {
		t.Fatal(err)
	}
	snapshot, err := restored.Snapshot(ctx, session.id)
	if err != nil || snapshot.Running || len(snapshot.Turns) != 1 {
		t.Fatalf("automatic resume should stay disabled: %+v, %v", snapshot, err)
	}
	if record := snapshot.Turns[0]; record.ID != turnID || !record.CanResume || record.AutoResume != automaticResumePending {
		t.Fatalf("interrupted turn should still allow manual resume: %+v", record)
	}
}

func TestDesktopCapabilitiesSecondInterruptionRequiresManualResume(t *testing.T) {
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		cfg.Runtime.Recovery.AutoResumeInterruptedTurns = true
		service := newTestService(cfg, &stubCaller{})
		ctx, session, turnID := seedScopedInterruption(t, service, automaticResumeAttempted, "open")
		caller := &stubCaller{responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("Manually resumed.")}}}}
		restored := newTestService(cfg, caller)
		if _, err := restored.OpenSessionRef(ctx, *session.sessionRef()); err != nil {
			t.Fatal(err)
		}
		snapshot, err := restored.Snapshot(ctx, session.id)
		if err != nil || snapshot.Running || len(snapshot.QueuedTurns) != 0 || len(snapshot.Turns) != 1 {
			t.Fatalf("second interruption launched another recovery: %+v, %v", snapshot, err)
		}
		interrupted := snapshot.Turns[0]
		if interrupted.ID != turnID || interrupted.Status != "interrupted" || !interrupted.CanResume || interrupted.AutoResume != automaticResumeAttempted {
			t.Fatalf("original turn should remain manually resumable: %+v", interrupted)
		}
		if _, err := restored.ResumeTurnAsync(ctx, session.id, turnID); err != nil {
			t.Fatal(err)
		}
		snapshot = waitForBackendSnapshot(t, restored, session.id, func(snapshot Snapshot) bool { return !snapshot.Running })
		if len(snapshot.Turns) != 1 || snapshot.Turns[0].Status != "completed" {
			t.Fatalf("manual resume did not finish the original turn: %+v", snapshot.Turns)
		}
	})
}

func seedScopedInterruption(t *testing.T, service *Service, resume automaticResumeState, state string) (context.Context, *sessionState, string) {
	t.Helper()
	ctx, desktop, sessionID := taskCapabilityDesktop(t, service)
	session, err := service.requireSessionFor(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	const turnID = "turn-scoped-interruption"
	now := time.Now()
	envelope := message.NewTextEnvelope(message.SourceWeb, sessionID, "owner", "Inspect the existing architecture draft.", now)
	session.agent.AddEnvelope(envelope)
	session.recordTurnStarted(turnID, envelope, 0, now)
	if resume == automaticResumePending {
		session.updateTurnStatus(turnID, "interrupted", "", "", now)
	}
	session.turnsMu.Lock()
	session.turns[0].AutoResume = resume
	session.turns[0].Capabilities = &toolruntime.TaskCapabilitySummary{
		Resource: "work_context://" + desktop.ID, PolicyVersion: "desktop-architecture/v1", Authorization: "desktop_session_role",
		State: state, CallLimit: desktopTaskCallLimit, CallsStarted: 2, Selected: []string{previewDesktopArchitecture},
		Receipts: []toolruntime.TaskCapabilityReceipt{
			{Action: previewDesktopArchitecture, Status: "completed", Ref: "saved-preview"},
			{Action: previewDesktopArchitecture, Status: "started"},
		},
	}
	session.turnsMu.Unlock()
	if err := service.persistSession(session, now); err != nil {
		t.Fatal(err)
	}
	return ctx, session, turnID
}
