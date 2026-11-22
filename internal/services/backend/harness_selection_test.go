package backend

import (
	"context"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/tools"
)

type backendTestHarness struct {
	id     string
	called bool
}

func (h *backendTestHarness) Profile() agent.HarnessProfile {
	return agent.HarnessProfile{ID: h.id, Name: h.id}
}
func (h *backendTestHarness) Models() []string { return nil }
func (h *backendTestHarness) Tools() []string  { return nil }
func (h *backendTestHarness) RunTurn(context.Context, agent.HarnessTurnInput) (agent.HarnessTurnResult, error) {
	h.called = true
	return agent.HarnessTurnResult{Reply: "external reply", Completed: true}, nil
}
func (h *backendTestHarness) ResetSession(context.Context, string) error { return nil }
func (h *backendTestHarness) Close() error                               { return nil }

func TestHarnessMetadataRoutesAndSnapshotListsHarnesses(t *testing.T) {
	service := newTestService(newTestConfig(t), &stubCaller{})
	opened, err := service.OpenSession(context.Background(), SessionLocator{Channel: "web", Key: "harness-route"})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	state, err := service.requireSession(opened.SessionID)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	harness := &backendTestHarness{id: "acp:test"}
	state.agent.RegisterHarness(harness.id, harness)
	envelope := message.NewTextEnvelope(message.SourceWeb, opened.SessionID, "user", "hello", service.now())
	envelope.Metadata = map[string]string{"harness": harness.id}
	if _, err := service.Submit(context.Background(), opened.SessionID, envelope); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if !harness.called {
		t.Fatal("selected harness was not invoked")
	}
	snapshot, err := service.Snapshot(context.Background(), opened.SessionID)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if strings.Join(snapshot.HarnessIDs, ",") != "acp:test,godex" {
		t.Fatalf("snapshot harness ids = %v", snapshot.HarnessIDs)
	}
}

func TestHarnessMetadataRejectsUnavailableHarness(t *testing.T) {
	service := newTestService(newTestConfig(t), &stubCaller{})
	opened, err := service.OpenSession(context.Background(), SessionLocator{Channel: "web", Key: "harness-invalid"})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	envelope := message.NewTextEnvelope(message.SourceWeb, opened.SessionID, "user", "hello", service.now())
	envelope.Metadata = map[string]string{"harness": "acp:missing"}
	_, err = service.Submit(context.Background(), opened.SessionID, envelope)
	if err == nil || !strings.Contains(err.Error(), `harness "acp:missing" is unavailable`) || !strings.Contains(err.Error(), "godex") {
		t.Fatalf("expected explicit unavailable harness error with choices, got %v", err)
	}
	result, err := service.SubmitAsync(t.Context(), opened.SessionID, envelope)
	if result != nil || err == nil || !strings.Contains(err.Error(), `harness "acp:missing" is unavailable`) {
		t.Fatalf("async turn accepted unknown harness: %+v, %v", result, err)
	}
	snapshot, err := service.Snapshot(t.Context(), opened.SessionID)
	if err != nil || snapshot.Running || len(snapshot.Turns) != 0 || len(snapshot.Messages) != 0 {
		t.Fatalf("unknown harness mutated the transcript: %+v, %v", snapshot, err)
	}
}

func TestACPSessionCheckpointBindsToResolvedHarness(t *testing.T) {
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		cfg.ACP.Agents = map[string]config.ACPAgentConfig{
			"first":  {ID: "first", Command: "unused-first"},
			"second": {ID: "second", Command: "unused-second"},
		}
		service := newTestService(cfg, &stubCaller{})
		if err := service.SaveAgentTemplate(templates.AgentTemplate{ID: "engine-basis", Name: "Engine basis", Engine: "acp:first"}); err != nil {
			t.Fatal(err)
		}
		locator := SessionLocator{Channel: "web", Key: "engine-checkpoint", Metadata: map[string]string{"template": "engine-basis"}}
		opened, err := service.OpenSession(t.Context(), locator)
		if err != nil {
			t.Fatal(err)
		}
		session, err := service.requireSession(opened.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		envelope := message.NewTextEnvelope(message.SourceWeb, session.id, "user", "continue work", service.now())
		envelope.Metadata = map[string]string{"harness": "acp:second"}
		turn, _, err := service.startUserTurnLocked(session, envelope, false)
		if err != nil {
			t.Fatal(err)
		}
		agentState := session.agent.ExportStateForSession(session.id)
		agentState.PermissionState.Pending = []tools.PendingPermission{{
			ID: "orphaned-acp-approval", CreatedAt: service.now(),
			Request: tools.PermissionRequest{SessionID: session.id, TurnID: turn.TurnID, ToolName: "acp:second:write"},
		}}
		session.agent.RestoreStateForSession(session.id, agentState)
		if len(session.agent.PendingPermissions(session.id)) != 1 {
			t.Fatal("fixture did not seed the old ACP approval")
		}
		session.agent.SetACPSessionResumeID("second", "second-remote-id")
		service.checkpointRunningTurn(session, turn.TurnID, turn.Envelope.Metadata["harness"])

		reopened := newTestService(cfg, &stubCaller{})
		if _, err := reopened.OpenSession(t.Context(), locator); err != nil {
			t.Fatal(err)
		}
		loaded, err := reopened.requireSession(opened.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.agent.TemplateEngine() != "acp:first" || loaded.agent.ACPHarnessSessionID("first") != "" ||
			loaded.agent.ACPHarnessSessionID("second") != "second-remote-id" {
			t.Fatalf("checkpoint of %q was restored on the wrong harness", loaded.acpHarnessID)
		}
		if len(loaded.agent.PendingPermissions(loaded.id)) != 0 {
			t.Fatal("the old ACP approval survived the process restart")
		}
		record, err := loaded.getTurnRecord(turn.TurnID)
		if err != nil || record.Envelope == nil || record.Envelope.Metadata["harness"] != "acp:second" {
			t.Fatalf("checkpoint lost the selected harness: %+v, %v", record, err)
		}
	})
}
