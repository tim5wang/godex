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
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/services/commands"
	"github.com/tim5wang/godex/internal/toolruntime"
	"github.com/tim5wang/godex/internal/tools"
)

const taskCapabilitiesControl = "task_capabilities"

func TestDesktopCapabilitiesContinueAfterApprovalAndRestart(t *testing.T) {
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		ctx, service, sessionID, turn := pauseDesktopCapabilityTurn(t, cfg)
		summarize := protocol.Response{Content: []protocol.Block{protocol.TextBlock("Done.")}}
		reads := make([]protocol.Block, desktopTaskCallLimit)
		for i := range reads {
			reads[i] = protocol.ToolUseBlock(fmt.Sprintf("resume-read-%d", i), readDesktopArchitecture, nil)
		}
		caller := &stubCaller{responses: []protocol.Response{
			capabilityControlResponse("resume-status", "status", ""),
			capabilityControlResponse("resume-select", "select", readDesktopArchitecture),
			{Content: reads}, summarize,
		}}
		reopened := newTestService(cfg, caller)
		if _, err := reopened.OpenSessionRef(ctx, SessionRef{OwnerNodeID: service.workArchitectureNode(), SessionID: sessionID}); err != nil {
			t.Fatal(err)
		}
		reloaded, err := reopened.GetTurn(ctx, sessionID, turn.ID)
		if err != nil || reloaded.Capabilities == nil || reloaded.Capabilities.LastApprovalWait != turn.Capabilities.LastApprovalWait {
			t.Fatalf("reloaded approval pause = %+v, %v", reloaded, err)
		}
		if reloaded.Delivery == nil || reloaded.Delivery.PendingRequestID != turn.PendingRequestID {
			t.Fatalf("reloaded delivery lost the approval reference: %+v", reloaded.Delivery)
		}
		receipt := turn.Capabilities.Receipts[0]
		desktopID := strings.TrimPrefix(turn.Capabilities.Resource, "work_context://")
		if receipt.Delivery != architecturePreviewDelivery(desktopID, receipt.Ref) {
			t.Fatalf("preview delivery = %+v", receipt)
		}
		owner, _ := memory.OwnerFromContext(ctx)
		principal := identity.Principal{TenantID: owner.TenantID, UserID: owner.UserID, Kind: identity.KindUser}
		draft, err := reopened.ReadWorkArchitecturePreview(ctx, principal, receipt.Delivery.ResourceID, receipt.Delivery.ID)
		if err != nil || len(draft.Architecture.Nodes) != 1 || draft.Architecture.Nodes[0].Name != "API" {
			t.Fatalf("preview after restart = %+v, %v", draft, err)
		}
		resolution, err := reopened.ApprovePermission(ctx, sessionID, turn.PendingRequestID, tools.PermissionGrantSession)
		if err != nil || resolution.ResumeTurnID != turn.ID || resolution.ResumeStatus != "completed" {
			t.Fatalf("approval continuation = %+v, %v", resolution, err)
		}
		snapshot, err := reopened.Snapshot(ctx, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		var previous toolruntime.TaskCapabilitySummary
		if err := json.Unmarshal([]byte(capabilityToolOutput(t, snapshot, "resume-status", false)), &previous); err != nil ||
			previous.CallsStarted != 1 || len(previous.Active) != 0 || !slices.Equal(previous.Receipts, turn.Capabilities.Receipts) ||
			previous.LastApprovalWait != (toolruntime.TaskCapabilityApprovalWait{}) {
			t.Fatalf("restored scope = %+v, %v", previous, err)
		}
		if output := capabilityToolOutput(t, snapshot, "resume-read-3", true); !strings.Contains(output, "call limit reached") {
			t.Fatalf("exhausted attempt returned %q", output)
		}
		completed := turnRecordByID(snapshot.Turns, turn.ID)
		if completed.Delivery == nil || completed.Delivery.ID != reloaded.Delivery.ID ||
			completed.Delivery.PendingRequestID != "" || completed.Delivery.Text != "Done." {
			t.Fatalf("approval did not update the same delivery: %+v", completed.Delivery)
		}
		final := completed.Capabilities
		if len(snapshot.Turns) != 1 || final == nil || final.CallsStarted != desktopTaskCallLimit || len(final.Receipts) != desktopTaskCallLimit ||
			final.Receipts[0] != turn.Capabilities.Receipts[0] || final.State != "released" ||
			final.LastApprovalWait != turn.Capabilities.LastApprovalWait {
			t.Fatalf("final turn receipt = %+v", final)
		}
		caller.mu.Lock()
		initialSchemas := taskSchemaNames(caller.requests[0])
		finalSchemas := taskSchemaNames(caller.requests[len(caller.requests)-1])
		caller.mu.Unlock()
		if !slices.Equal(initialSchemas, []string{taskCapabilitiesControl}) || !slices.Equal(finalSchemas, []string{taskCapabilitiesControl}) {
			t.Fatalf("resumed or exhausted schemas = %v, %v", initialSchemas, finalSchemas)
		}
	})
}

func TestDesktopCapabilitiesStayRevokedAcrossApprovalAndRestart(t *testing.T) {
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		ctx, service, sessionID, turn := pauseDesktopCapabilityTurn(t, cfg)
		if revoked, err := service.RevokeTurnCapabilities(ctx, sessionID, turn.ID); err != nil || revoked.State != "revoked" {
			t.Fatalf("revoke paused scope = %+v, %v", revoked, err)
		}
		caller := &stubCaller{responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("Done.")}}}}
		reopened := newTestService(cfg, caller)
		if _, err := reopened.OpenSessionRef(ctx, SessionRef{OwnerNodeID: service.workArchitectureNode(), SessionID: sessionID}); err != nil {
			t.Fatal(err)
		}
		peer := memory.WithOwner(t.Context(), memory.Owner{TenantID: "tenant", UserID: "peer"})
		if _, err := reopened.ApprovePermission(peer, sessionID, turn.PendingRequestID, tools.PermissionGrantOnce); err == nil {
			t.Fatal("peer approved the blocked turn")
		}
		resolution, err := reopened.ApprovePermission(ctx, sessionID, turn.PendingRequestID, tools.PermissionGrantOnce)
		if err != nil || resolution.ResumeTurnID != turn.ID || resolution.ResumeStatus != "completed" {
			t.Fatalf("approval continuation = %+v, %v", resolution, err)
		}
		record, err := reopened.GetTurn(ctx, sessionID, turn.ID)
		if err != nil || record.Capabilities == nil || record.Capabilities.State != "revoked" || !slices.Equal(record.Capabilities.Receipts, turn.Capabilities.Receipts) {
			t.Fatalf("revoked turn = %+v, %v", record, err)
		}
		if names := taskSchemaNames(caller.requests[0]); len(names) != 0 {
			t.Fatalf("approval restored revoked schemas: %v", names)
		}
	})
}

func TestDesktopCapabilitiesRequireOriginalBindingOnApproval(t *testing.T) {
	ctx, service, sessionID, turn := pauseDesktopCapabilityTurn(t, newTestConfig(t))
	owner, _ := memory.OwnerFromContext(ctx)
	scope := workcontext.Scope{TenantID: owner.TenantID, OwnerID: owner.UserID}
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UnlinkSession(ctx, scope, strings.TrimPrefix(turn.Capabilities.Resource, "work_context://"), sessionID); err != nil {
		t.Fatal(err)
	}
	other, err := store.Create(ctx, scope, workcontext.ContextInput{Title: "Another desktop"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.LinkWorkSession(ctx, scope, other.ID, WorkSessionInput{SessionID: sessionID, Topic: "Rebound"}); err != nil {
		t.Fatal(err)
	}
	cfg := service.cfg
	caller := &stubCaller{responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("The desktop changed.")}}}}
	reopened := newTestService(cfg, caller)
	if _, err := reopened.OpenSessionRef(ctx, SessionRef{OwnerNodeID: service.workArchitectureNode(), SessionID: sessionID}); err != nil {
		t.Fatal(err)
	}
	resolution, err := reopened.ApprovePermission(ctx, sessionID, turn.PendingRequestID, tools.PermissionGrantOnce)
	if err != nil || resolution.ResumeTurnID != turn.ID || resolution.ResumeStatus != "completed" {
		t.Fatalf("approval continuation = %+v, %v", resolution, err)
	}
	record, err := reopened.GetTurn(ctx, sessionID, turn.ID)
	if err != nil || record.Capabilities == nil || record.Capabilities.State != "unavailable" || record.Capabilities.Resource != turn.Capabilities.Resource {
		t.Fatalf("rebound turn = %+v, %v", record, err)
	}
	if names := taskSchemaNames(caller.requests[0]); len(names) != 0 {
		t.Fatalf("approval transferred capability schemas to the new desktop: %v", names)
	}
}

func TestDesktopCapabilitiesRevokeOneActionAcrossApprovalAndRestart(t *testing.T) {
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		ctx, service, sessionID, turn := pauseDesktopCapabilityTurn(t, cfg)
		peer := memory.WithOwner(t.Context(), memory.Owner{TenantID: "tenant", UserID: "peer"})
		if _, err := service.RevokeTurnCapability(peer, sessionID, turn.ID, previewDesktopArchitecture); err == nil {
			t.Fatal("peer revoked another owner's action")
		}
		if _, err := service.RevokeTurnCapability(ctx, sessionID, turn.ID, "unknown"); err == nil {
			t.Fatal("revocation accepted a name outside the scope")
		}
		for range 2 {
			revoked, err := service.RevokeTurnCapability(ctx, sessionID, turn.ID, previewDesktopArchitecture)
			if err != nil || revoked.State != "waiting_approval" || revoked.CallsStarted != 1 ||
				!slices.Equal(revoked.RevokedActions, []string{previewDesktopArchitecture}) {
				t.Fatalf("revoke one action = %+v, %v", revoked, err)
			}
		}
		caller := &stubCaller{responses: []protocol.Response{
			capabilityControlResponse("list-after", "list", ""),
			capabilityControlResponse("select-after", "select", readDesktopArchitecture),
			{Content: []protocol.Block{protocol.ToolUseBlock("enable-legacy", "tool_exchange", map[string]any{"enable_bundles": []string{"work_architecture"}})}},
			{Content: []protocol.Block{
				protocol.ToolUseBlock("scoped-preview", previewDesktopArchitecture, nil),
				protocol.ToolUseBlock("legacy-preview", "work_architecture", map[string]any{"action": "preview"}),
				protocol.ToolUseBlock("legacy-read", "work_architecture", map[string]any{"action": "read"}),
				protocol.ToolUseBlock("scoped-read", readDesktopArchitecture, nil),
			}},
			{Content: []protocol.Block{protocol.TextBlock("Architecture read completed.")}},
		}}
		reopened := newTestService(cfg, caller)
		if _, err := reopened.OpenSessionRef(ctx, SessionRef{OwnerNodeID: service.workArchitectureNode(), SessionID: sessionID}); err != nil {
			t.Fatal(err)
		}
		resolution, err := reopened.ApprovePermission(ctx, sessionID, turn.PendingRequestID, tools.PermissionGrantSession)
		if err != nil || resolution.ResumeTurnID != turn.ID || resolution.ResumeStatus != "completed" {
			t.Fatalf("approval continuation = %+v, %v", resolution, err)
		}
		snapshot, err := reopened.Snapshot(ctx, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		list := capabilityToolOutput(t, snapshot, "list-after", false)
		if !strings.Contains(list, readDesktopArchitecture) || strings.Contains(list, previewDesktopArchitecture) {
			t.Fatalf("catalog after restart = %s", list)
		}
		for _, id := range []string{"scoped-preview", "legacy-preview"} {
			if output := capabilityToolOutput(t, snapshot, id, true); !strings.Contains(output, "revoked") {
				t.Fatalf("%s returned %q", id, output)
			}
		}
		if output := capabilityToolOutput(t, snapshot, "legacy-read", true); !strings.Contains(output, "task_capabilities") {
			t.Fatalf("legacy read bypassed the scoped entry point: %q", output)
		}
		capabilityToolOutput(t, snapshot, "scoped-read", false)
		final := turnRecordByID(snapshot.Turns, turn.ID).Capabilities
		if final == nil || final.State != "released" || final.CallsStarted != 2 || len(final.Receipts) != 2 ||
			final.Receipts[0] != turn.Capabilities.Receipts[0] || !slices.Equal(final.RevokedActions, []string{previewDesktopArchitecture}) {
			t.Fatalf("final scope = %+v", final)
		}
	})
}

func TestDesktopCapabilitiesResumeInterruptedCheckpoint(t *testing.T) {
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		service := newTestService(cfg, &stubCaller{})
		ctx, desktop, sessionID := taskCapabilityDesktop(t, service)
		session, err := service.requireSessionFor(ctx, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		turnID := "turn-interrupted-capabilities"
		now := time.Now()
		envelope := message.NewTextEnvelope(message.SourceWeb, sessionID, "owner", "Continue from the interrupted draft.", now)
		session.agent.AddEnvelope(envelope)
		session.recordTurnStarted(turnID, envelope, 0, now)
		if err := service.persistSession(session, now); err != nil {
			t.Fatal(err)
		}
		// The host wrote the debit before the action. No completion had been checkpointed.
		session.turns[0].Capabilities = &toolruntime.TaskCapabilitySummary{
			Resource: "work_context://" + desktop.ID, PolicyVersion: "desktop-architecture/v1", Authorization: "desktop_session_role",
			State: "open", CallLimit: desktopTaskCallLimit, CallsStarted: 1,
			Selected: []string{previewDesktopArchitecture}, Active: []string{previewDesktopArchitecture},
			Receipts: []toolruntime.TaskCapabilityReceipt{{Action: previewDesktopArchitecture, Status: "started"}},
		}
		if err := service.writeSessionTurns(session); err != nil {
			t.Fatal(err)
		}
		caller := &stubCaller{responses: []protocol.Response{
			capabilityControlResponse("discovery", "list", ""),
			capabilityControlResponse("unknown-preview", "select", previewDesktopArchitecture),
			capabilityControlResponse("select-read", "select", readDesktopArchitecture),
			{Content: []protocol.Block{protocol.ToolUseBlock("resumed-read", readDesktopArchitecture, nil)}},
			{Content: []protocol.Block{protocol.TextBlock("The original draft outcome needs review.")}},
		}}
		reopened := newTestService(cfg, caller)
		if _, err := reopened.OpenSessionRef(ctx, SessionRef{OwnerNodeID: service.workArchitectureNode(), SessionID: sessionID}); err != nil {
			t.Fatal(err)
		}
		if _, err := reopened.ResumeTurnAsync(ctx, sessionID, turnID); err != nil {
			t.Fatal(err)
		}
		snapshot := waitForBackendSnapshot(t, reopened, sessionID, func(s Snapshot) bool { return !s.Running })
		if output := capabilityToolOutput(t, snapshot, "discovery", false); strings.Contains(output, previewDesktopArchitecture) {
			t.Fatalf("unknown preview remained discoverable: %s", output)
		}
		if output := capabilityToolOutput(t, snapshot, "unknown-preview", true); !strings.Contains(output, priorOutcomeUnknown) {
			t.Fatalf("preview hold did not explain the prior outcome: %s", output)
		}
		capabilityToolOutput(t, snapshot, "resumed-read", false)
		final := turnRecordByID(snapshot.Turns, turnID).Capabilities
		if final == nil || final.CallsStarted != 2 || len(final.Receipts) != 2 || final.Receipts[0].Status != "unknown" ||
			final.Receipts[1].CallUnits != 1 || final.ActionHolds[previewDesktopArchitecture] != priorOutcomeUnknown {
			t.Fatalf("interrupted task lost accounting: %+v", final)
		}
		legacyCtx := conversation.WithUsageContext(ctx, conversation.UsageContext{SessionID: sessionID, TurnID: turnID})
		if _, err := reopened.callWorkArchitectureTool(legacyCtx, sessionID, "", workcontext.ArchitectureCommand{Action: identity.ArchitecturePreview}); err == nil ||
			!strings.Contains(err.Error(), "unknown outcome") {
			t.Fatalf("legacy preview escaped the hold: %v", err)
		}
	})
}

func pauseDesktopCapabilityTurn(t *testing.T, cfg *config.Config) (context.Context, *Service, string, *TurnRecord) {
	t.Helper()
	caller := &stubCaller{responses: []protocol.Response{
		capabilityControlResponse("select-preview", "select", previewDesktopArchitecture),
		{Content: []protocol.Block{protocol.ToolUseBlock("preview", previewDesktopArchitecture, map[string]any{
			"if_revision": 0, "draft": map[string]any{"nodes": []map[string]any{{"id": "api", "name": "API", "kind": "service"}}},
		})}},
		{Content: []protocol.Block{protocol.ToolUseBlock("require-approval", "tool_exchange", map[string]any{"enable_bundles": []string{"work_architecture"}})}},
	}}
	service := newTestService(cfg, caller)
	ctx, desktop, sessionID := taskCapabilityDesktop(t, service)
	turn := submitCapabilityTestTurn(t, ctx, service, sessionID, "Prepare an architecture draft and evaluate other options.")
	snapshot := waitForBackendSnapshot(t, service, sessionID, func(s Snapshot) bool { return !s.Running })
	record := turnRecordByID(snapshot.Turns, turn.TurnID)
	var draft workcontext.ArchitectureResult
	if err := json.Unmarshal([]byte(capabilityToolOutput(t, snapshot, "preview", false)), &draft); err != nil {
		t.Fatal(err)
	}
	if record.PendingRequestID == "" || record.Capabilities == nil || record.Capabilities.State != "waiting_approval" ||
		record.Capabilities.CallsStarted != 1 ||
		record.Capabilities.LastApprovalWait != (toolruntime.TaskCapabilityApprovalWait{
			Tool: "tool_exchange", Action: "mutate", RequestID: record.PendingRequestID,
		}) ||
		draft.PreviewID == "" || !slices.Equal(record.Capabilities.Receipts, []toolruntime.TaskCapabilityReceipt{{
		Action: previewDesktopArchitecture, Status: "completed", CallUnits: 1, Ref: draft.PreviewID, Delivery: architecturePreviewDelivery(desktop.ID, draft.PreviewID),
	}}) {
		t.Fatalf("pending turn = %+v, preview = %+v", record, draft)
	}
	return ctx, service, sessionID, &record
}

func TestLegacyDesktopReceiptQualifiesOnlyCompletedPreviews(t *testing.T) {
	record := TurnRecord{ID: "old-turn", Capabilities: &toolruntime.TaskCapabilitySummary{
		Resource: "work_context://desktop", PolicyVersion: "desktop-architecture/v1", Authorization: "desktop_session_role",
		Receipts: []toolruntime.TaskCapabilityReceipt{
			{Action: previewDesktopArchitecture, Status: "completed", Ref: "saved"},
			{Action: previewDesktopArchitecture, Status: "unknown", Ref: "unknown"},
			{Action: readDesktopArchitecture, Status: "completed", Ref: "read"},
		},
	}}
	cloned := normalizeTurnRecords([]TurnRecord{record})[0]
	if cloned.Capabilities.Receipts[0].Delivery != architecturePreviewDelivery("desktop", "saved") ||
		cloned.Capabilities.Receipts[1].Delivery.ID != "" || cloned.Capabilities.Receipts[2].Delivery.ID != "" ||
		record.Capabilities.Receipts[0].Delivery.ID != "" {
		t.Fatalf("normalized receipts = %+v, original = %+v", cloned.Capabilities.Receipts, record.Capabilities.Receipts)
	}
}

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
	updates := make(chan events.Event, 12)
	unsubscribe, err := service.AttachSessionSink(ctx, sessionID, events.SinkFunc(func(event events.Event) {
		if event.Type == events.EventTurnCapabilitiesChanged {
			updates <- event
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	turn := submitCapabilityTestTurn(t, ctx, service, sessionID, "Read my desktop architecture.")
	select {
	case req := <-captured:
		if names := taskSchemaNames(req); !slices.Contains(names, readDesktopArchitecture) {
			t.Fatalf("scope missing before revocation: %v", names)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("provider did not receive the selected action")
	}
	if update := expectCapabilityUpdate(t, updates, sessionID, turn.TurnID); update.State != "open" || len(update.Active) > 0 {
		t.Fatalf("initial capabilities = %+v", update)
	}
	if update := expectCapabilityUpdate(t, updates, sessionID, turn.TurnID); !slices.Equal(update.Active, []string{readDesktopArchitecture}) {
		t.Fatalf("projected capabilities = %+v", update)
	}
	peer := memory.WithOwner(t.Context(), memory.Owner{TenantID: "tenant", UserID: "peer"})
	if _, err := service.RevokeTurnCapabilities(peer, sessionID, turn.TurnID); err == nil {
		t.Fatal("peer revoked another owner's scope")
	}
	summary, err := service.RevokeTurnCapabilities(ctx, sessionID, turn.TurnID)
	if err != nil || summary.State != "revoked" || len(summary.Active) != 0 {
		t.Fatalf("revoke = %+v, %v", summary, err)
	}
	if update := expectCapabilityUpdate(t, updates, sessionID, turn.TurnID); update.State != "revoked" {
		t.Fatalf("revoked capabilities = %+v", update)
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

func expectCapabilityUpdate(t *testing.T, updates <-chan events.Event, sessionID, turnID string) *toolruntime.TaskCapabilitySummary {
	t.Helper()
	select {
	case event := <-updates:
		summary, ok := event.Payload.(*toolruntime.TaskCapabilitySummary)
		if !ok || event.SessionID != sessionID || event.TurnID != turnID || EventCursor(SessionRef{SessionID: sessionID}, event) != "" || events.RecordableEvent(event) {
			t.Fatalf("unexpected capability notification: %+v", event)
		}
		return summary
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for capability notification")
		return nil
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
		case taskCapabilitiesControl, readDesktopArchitecture, previewDesktopArchitecture, proposeDesktopAction:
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
