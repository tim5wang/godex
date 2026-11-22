package backend

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/tools"
)

const capabilityProcessFixtureEnv = "GODEX_TEST_CAPABILITY_PROCESS_FIXTURE"

type capabilityProcessFixture struct {
	Config    *config.Config
	Ref       SessionRef
	TurnID    string
	RequestID string
}

func TestDesktopCapabilitiesReauthorizeInAnotherProcess(t *testing.T) {
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		ctx, service, sessionID, turn := pauseDesktopCapabilityTurn(t, cfg)
		store, err := service.WorkContexts()
		if err != nil {
			t.Fatal(err)
		}
		owner, _ := memory.OwnerFromContext(ctx)
		scope := workcontext.Scope{TenantID: owner.TenantID, OwnerID: owner.UserID}
		desktopID := strings.TrimPrefix(turn.Capabilities.Resource, "work_context://")
		newLead, err := service.LinkWorkSession(ctx, scope, desktopID, WorkSessionInput{Topic: "New desktop lead"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.SetMainSession(ctx, scope, desktopID, newLead.SessionID); err != nil {
			t.Fatal(err)
		}
		fixture := capabilityProcessFixture{
			Config: cfg, Ref: SessionRef{OwnerNodeID: service.workArchitectureNode(), SessionID: sessionID},
			TurnID: turn.ID, RequestID: turn.PendingRequestID,
		}
		raw, err := json.Marshal(fixture)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "capability-fixture.json")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		child := exec.CommandContext(t.Context(), executable, "-test.run", "^TestDesktopCapabilityRecoveryChild$", "-test.timeout", "30s")
		child.Env = append(os.Environ(), capabilityProcessFixtureEnv+"="+path)
		if output, err := child.CombinedOutput(); err != nil {
			t.Fatalf("fresh process authorization check: %v\n%s", err, output)
		}
	})
}

func TestDesktopCapabilityRecoveryChild(t *testing.T) {
	path := os.Getenv(capabilityProcessFixtureEnv)
	if path == "" {
		t.Skip("child fixture is set by TestDesktopCapabilitiesReauthorizeInAnotherProcess")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture capabilityProcessFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	caller := &stubCaller{responses: []protocol.Response{
		capabilityControlResponse("discover-after-restart", "list", ""),
		capabilityControlResponse("try-old-write", "select", previewDesktopArchitecture),
		capabilityControlResponse("select-current-read", "select", readDesktopArchitecture),
		{Content: []protocol.Block{protocol.ToolUseBlock("read-after-restart", readDesktopArchitecture, nil)}},
		{Content: []protocol.Block{protocol.TextBlock("Continued with the current read authorization.")}},
	}}
	service := newTestService(fixture.Config, caller)
	ctx := memory.WithOwner(t.Context(), memory.Owner{TenantID: "tenant", UserID: "owner"})
	peer := memory.WithOwner(t.Context(), memory.Owner{TenantID: "tenant", UserID: "peer"})
	if _, err := service.OpenSessionRef(peer, fixture.Ref); err == nil {
		t.Fatal("a peer process could load the stored scope")
	}
	if _, err := service.OpenSessionRef(ctx, fixture.Ref); err != nil {
		t.Fatal(err)
	}
	resolution, err := service.ApprovePermission(ctx, fixture.Ref.SessionID, fixture.RequestID, tools.PermissionGrantOnce)
	if err != nil || resolution.ResumeTurnID != fixture.TurnID || resolution.ResumeStatus != "completed" {
		t.Fatalf("fresh process resume = %+v, %v", resolution, err)
	}
	snapshot, err := service.Snapshot(ctx, fixture.Ref.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if output := capabilityToolOutput(t, snapshot, "discover-after-restart", false); strings.Contains(output, previewDesktopArchitecture) {
		t.Fatalf("new process loaded a revoked role's action: %s", output)
	}
	capabilityToolOutput(t, snapshot, "try-old-write", true)
	capabilityToolOutput(t, snapshot, "read-after-restart", false)
	summary := turnRecordByID(snapshot.Turns, fixture.TurnID).Capabilities
	if summary == nil || summary.CallsStarted != 2 || len(summary.Receipts) != 2 || summary.Receipts[1].CallUnits != 1 {
		t.Fatalf("new process changed original accounting: %+v", summary)
	}
}
