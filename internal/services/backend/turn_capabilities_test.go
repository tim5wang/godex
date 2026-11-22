package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/services/commands"
)

const taskCapabilitiesControl = "task_capabilities"

func TestDesktopTurnComposesAndReleasesTaskCapabilities(t *testing.T) {
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		done := protocol.Response{Content: []protocol.Block{protocol.TextBlock("Ready.")}}
		caller := &stubCaller{responses: []protocol.Response{
			capabilityControlResponse("discover", "list", ""),
			capabilityControlResponse("select-read", "select", readDesktopArchitecture),
			{Content: []protocol.Block{protocol.ToolUseBlock("read", readDesktopArchitecture, nil)}},
			capabilityControlResponse("select-preview", "select", previewDesktopArchitecture),
			{Content: []protocol.Block{protocol.ToolUseBlock("preview", previewDesktopArchitecture, map[string]any{
				"if_revision": 0,
				"draft":       map[string]any{"nodes": []map[string]any{{"id": "api", "name": "API", "kind": "service"}}},
			})}},
			capabilityControlResponse("release-read", "release", readDesktopArchitecture),
			done,
			done,
		}}
		service := newTestService(cfg, caller)
		ctx, desktop, sessionID := taskCapabilityDesktop(t, service)
		first := submitCapabilityTestTurn(t, ctx, service, sessionID, "Review the current desktop architecture and prepare a draft.")
		snapshot := waitForBackendSnapshot(t, service, sessionID, func(s Snapshot) bool { return !s.Running })
		if summary := turnRecordByID(snapshot.Turns, first.TurnID).Capabilities; summary == nil || summary.State != "released" ||
			summary.CallsStarted != 2 || summary.CallLimit != desktopTaskCallLimit || len(summary.Active) != 0 ||
			!slices.Equal(summary.Selected, []string{readDesktopArchitecture, previewDesktopArchitecture}) {
			t.Fatalf("unexpected completed turn capability summary: %+v", summary)
		}
		var draft workcontext.ArchitectureResult
		if err := json.Unmarshal([]byte(capabilityToolOutput(t, snapshot, "preview", false)), &draft); err != nil || draft.PreviewID == "" || draft.BaseRevision != 0 {
			t.Fatalf("unexpected preview: %+v, %v", draft, err)
		}
		discovery := capabilityToolOutput(t, snapshot, "discover", false)
		for _, name := range []string{readDesktopArchitecture, previewDesktopArchitecture} {
			if !strings.Contains(discovery, name) || strings.Contains(discovery, "input_schema") {
				t.Fatalf("discovery did not return short descriptions: %s", discovery)
			}
		}
		store, err := service.WorkContexts()
		if err != nil {
			t.Fatal(err)
		}
		owner, _ := memory.OwnerFromContext(ctx)
		current, err := store.GetArchitecture(ctx, workcontext.Scope{TenantID: owner.TenantID, OwnerID: owner.UserID}, desktop.ID)
		if err != nil || current.Revision != 0 {
			t.Fatalf("draft published a revision: %+v, %v", current, err)
		}
		submitCapabilityTestTurn(t, ctx, service, sessionID, "Thanks.")
		snapshot = waitForBackendSnapshot(t, service, sessionID, func(s Snapshot) bool { return !s.Running })

		caller.mu.Lock()
		requests := slices.Clone(caller.requests)
		caller.mu.Unlock()
		want := [][]string{
			{taskCapabilitiesControl}, {taskCapabilitiesControl},
			{taskCapabilitiesControl, readDesktopArchitecture}, {taskCapabilitiesControl, readDesktopArchitecture},
			{taskCapabilitiesControl, previewDesktopArchitecture, readDesktopArchitecture},
			{taskCapabilitiesControl, previewDesktopArchitecture, readDesktopArchitecture},
			{taskCapabilitiesControl, previewDesktopArchitecture}, {taskCapabilitiesControl},
		}
		if len(requests) != len(want) {
			t.Fatalf("requests = %d, want %d", len(requests), len(want))
		}
		for i, req := range requests {
			if got := taskSchemaNames(req); !slices.Equal(got, want[i]) || architectureSchemaPresent(req) {
				t.Fatalf("request %d projected %v, want %v", i, got, want[i])
			}
		}

		reopenedCaller := &stubCaller{responses: []protocol.Response{done}}
		reopened := newTestService(cfg, reopenedCaller)
		if _, err := reopened.OpenSessionRef(ctx, SessionRef{OwnerNodeID: service.workArchitectureNode(), SessionID: sessionID}); err != nil {
			t.Fatal(err)
		}
		record, err := reopened.GetTurn(ctx, sessionID, first.TurnID)
		if err != nil || record.Capabilities == nil || record.Capabilities.State != "released" || record.Capabilities.CallsStarted != 2 ||
			!slices.Equal(record.Capabilities.Selected, []string{readDesktopArchitecture, previewDesktopArchitecture}) {
			t.Fatalf("reopen lost the turn receipt: %+v, %v", record, err)
		}
		submitCapabilityTestTurn(t, ctx, reopened, sessionID, "Ready to continue.")
		waitForBackendSnapshot(t, reopened, sessionID, func(s Snapshot) bool { return !s.Running })
		reopenedCaller.mu.Lock()
		reopenedRequests := slices.Clone(reopenedCaller.requests)
		reopenedCaller.mu.Unlock()
		if len(reopenedRequests) != 1 || !slices.Equal(taskSchemaNames(reopenedRequests[0]), []string{taskCapabilitiesControl}) {
			t.Fatalf("reopened session inherited selected schemas across %d requests", len(reopenedRequests))
		}
	})
}

func TestDesktopTurnRespectsExactTemplateAndStepLimits(t *testing.T) {
	done := protocol.Response{Content: []protocol.Block{protocol.TextBlock("Ready.")}}
	caller := &stubCaller{responses: []protocol.Response{done, done}}
	service := newTestService(newTestConfig(t), caller)
	ctx, desktop, oldLead := taskCapabilityDesktop(t, service)
	if err := service.ApplyTemplateToSession(oldLead, templates.BuiltinMinimal); err != nil {
		t.Fatal(err)
	}
	session, err := service.requireSessionFor(ctx, oldLead)
	if err != nil {
		t.Fatal(err)
	}
	session.agent.ActivateBundles("work_context")
	submitCapabilityTestTurn(t, ctx, service, oldLead, "Inspect the architecture.")
	waitForBackendSnapshot(t, service, oldLead, func(s Snapshot) bool { return !s.Running })

	step, err := service.OpenSession(ctx, SessionLocator{Channel: "step", Key: "test", Metadata: map[string]string{"template": templates.BuiltinWorkDesk}})
	if err != nil {
		t.Fatal(err)
	}
	owner, _ := memory.OwnerFromContext(ctx)
	if _, err := service.LinkWorkSession(ctx, workcontext.Scope{TenantID: owner.TenantID, OwnerID: owner.UserID}, desktop.ID, WorkSessionInput{Topic: "Business step", SessionID: step.SessionID}); err != nil {
		t.Fatal(err)
	}
	if err := service.ApplySessionToolOverlay(step.SessionID, nil, []string{"work_context"}); err != nil {
		t.Fatal(err)
	}
	if err := service.ApplySessionStepNarrow(step.SessionID, nil, []string{"read_file"}); err != nil {
		t.Fatal(err)
	}
	submitCapabilityTestTurn(t, ctx, service, step.SessionID, "Inspect the architecture.")
	waitForBackendSnapshot(t, service, step.SessionID, func(s Snapshot) bool { return !s.Running })
	caller.mu.Lock()
	requests := slices.Clone(caller.requests)
	caller.mu.Unlock()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	for _, req := range requests {
		if names := taskSchemaNames(req); len(names) != 0 {
			t.Fatalf("task capabilities bypassed an execution boundary: %v", names)
		}
	}
}

func TestDesktopTurnRevokesAlreadyProjectedCapability(t *testing.T) {
	cfg := newTestConfig(t)
	captured := make(chan protocol.Request, 1)
	respond := make(chan struct{})
	var calls int
	caller := taskCapabilityCaller(func(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
		calls++
		switch calls {
		case 1:
			response := capabilityControlResponse("select-read", "select", readDesktopArchitecture)
			return &response, nil
		case 2:
			captured <- req
			select {
			case <-respond:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("revoked-read", readDesktopArchitecture, nil)}}, nil
		case 3:
			if names := taskSchemaNames(req); len(names) != 0 {
				return nil, fmt.Errorf("revoked scope still projected %v", names)
			}
			return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("The desktop action was withdrawn.")}}, nil
		default:
			return nil, fmt.Errorf("unexpected provider call %d", calls)
		}
	})
	service := trackTestService(cfg, NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg)))
	ctx, _, sessionID := taskCapabilityDesktop(t, service)
	turn := submitCapabilityTestTurn(t, ctx, service, sessionID, "Read my desktop architecture.")
	select {
	case req := <-captured:
		if names := taskSchemaNames(req); !slices.Contains(names, readDesktopArchitecture) {
			t.Fatalf("scope missing before revocation: %v", names)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("provider did not receive the selected action")
	}
	peer := memory.WithOwner(t.Context(), memory.Owner{TenantID: "tenant", UserID: "peer"})
	if _, err := service.RevokeTurnCapabilities(peer, sessionID, turn.TurnID); err == nil {
		t.Fatal("peer revoked another owner's scope")
	}
	summary, err := service.RevokeTurnCapabilities(ctx, sessionID, turn.TurnID)
	if err != nil || summary.State != "revoked" || len(summary.Active) != 0 {
		t.Fatalf("revoke = %+v, %v", summary, err)
	}
	close(respond)
	snapshot := waitForBackendSnapshot(t, service, sessionID, func(s Snapshot) bool { return !s.Running })
	if output := capabilityToolOutput(t, snapshot, "revoked-read", true); !strings.Contains(output, "revoked") {
		t.Fatalf("revoked request returned %q", output)
	}
	record := turnRecordByID(snapshot.Turns, turn.TurnID)
	if record.Status != "completed" || record.Capabilities == nil || record.Capabilities.State != "revoked" || record.Capabilities.CallsStarted != 0 {
		t.Fatalf("unexpected revoked turn receipt: %+v", record)
	}
}

type taskCapabilityCaller func(context.Context, protocol.Request) (*protocol.Response, error)

func (f taskCapabilityCaller) Call(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
	return f(ctx, req)
}

func taskCapabilityDesktop(t *testing.T, service *Service) (context.Context, workcontext.Context, string) {
	t.Helper()
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	ctx := memory.WithOwner(t.Context(), memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID})
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	desktop, err := store.Create(ctx, scope, workcontext.ContextInput{Title: "Architecture"})
	if err != nil {
		t.Fatal(err)
	}
	link, err := service.LinkWorkSession(ctx, scope, desktop.ID, WorkSessionInput{Topic: "Architecture lead"})
	if err != nil || link.Role != "lead" {
		t.Fatalf("desktop lead link = %+v, %v", link, err)
	}
	return ctx, desktop, link.SessionID
}

func submitCapabilityTestTurn(t *testing.T, ctx context.Context, service *Service, sessionID, text string) *SubmitResult {
	t.Helper()
	result, err := service.SubmitTurn(ctx, SessionRef{SessionID: sessionID}, message.NewTextEnvelope(message.SourceWeb, sessionID, "owner", text, time.Now()), TurnOptions{Entrypoint: TurnEntrypointHTTP})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func capabilityControlResponse(id, action, name string) protocol.Response {
	return protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock(id, taskCapabilitiesControl, map[string]any{"action": action, "name": name})}}
}

func taskSchemaNames(req protocol.Request) []string {
	var names []string
	for _, schema := range req.Tools {
		switch schema.Name {
		case taskCapabilitiesControl, readDesktopArchitecture, previewDesktopArchitecture:
			names = append(names, schema.Name)
		}
	}
	return names
}

func capabilityToolOutput(t *testing.T, snapshot Snapshot, id string, wantError bool) string {
	t.Helper()
	for _, msg := range snapshot.Messages {
		for _, block := range msg.Content {
			if block.Type == protocol.BlockToolResult && block.ToolUseID == id {
				if block.IsError != wantError {
					t.Fatalf("tool result %s = %+v", id, block)
				}
				return block.Content
			}
		}
	}
	t.Fatalf("tool result %s missing", id)
	return ""
}
