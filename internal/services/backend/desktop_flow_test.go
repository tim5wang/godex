package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/flow"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/services/commands"
)

func TestDesktopFlowPinsBudgetAndRecoversRunThroughParentTurn(t *testing.T) {
	cfg := newTestConfig(t)
	requests := 0
	caller := taskCapabilityCaller(func(_ context.Context, req protocol.Request) (*protocol.Response, error) {
		requests++
		hasFlow := slices.ContainsFunc(req.Tools, func(tool protocol.ToolSchema) bool { return tool.Name == startDesktopFlow })
		if hasFlow != (requests > 1) {
			return nil, fmt.Errorf("flow schema disclosure request %d = %t", requests, hasFlow)
		}
		switch requests {
		case 1:
			response := capabilityControlResponse("select-flow", "select", startDesktopFlow)
			return &response, nil
		case 2, 3:
			return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock(fmt.Sprintf("run-flow-%d", requests), startDesktopFlow, nil)}}, nil
		}
		return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("The flow is waiting for approval.")}}, nil
	})
	service := trackTestService(cfg, NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg)))
	ctx, desktop, lead := taskCapabilityDesktop(t, service)
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	def := &flow.Definition{FlowID: "desktop-approval", Version: "1", Status: "draft", TimeoutSec: 120,
		Nodes: []flow.Node{{ID: "approve", Kind: flow.KindHuman, Prompt: "Confirm the work.", Human: &flow.HumanSpec{Queue: "ops", TimeoutMS: 100000}}}}
	if _, err := service.CreateFlow(agent.FlowCreateArgs{FlowID: def.FlowID, Version: def.Version, Def: def}); err != nil {
		t.Fatal(err)
	}
	published, err := service.PublishFlow(def.FlowID, def.Version)
	if err != nil {
		t.Fatal(err)
	}
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	grant := workcontext.ResourceInput{
		Title: "Approval flow", Kind: "flow_run", NodeID: service.workArchitectureNode(),
		Locator: fmt.Sprintf("flow://%s/%s/%s", def.FlowID, def.Version, published.Digest),
	}
	if _, _, err := service.handleWorkCollaboration(ctx, lead, scope, desktop.ID, workContextArgs{Action: "resource_put", Resource: grant}); !errors.Is(err, workcontext.ErrArchitectureDenied) {
		t.Fatalf("agent could attach a workflow grant: %v", err)
	}
	if _, err := store.AddResource(ctx, scope, desktop.ID, grant); err != nil {
		t.Fatal(err)
	}
	turn, err := service.SubmitTurn(ctx, SessionRef{SessionID: lead}, message.NewTextEnvelope(message.SourceWeb, lead, "owner", "Run the attached approval flow.", service.now()),
		TurnOptions{Entrypoint: TurnEntrypointHTTP, AllowTemplateDrafts: true})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := waitForBackendSnapshot(t, service, lead, func(s Snapshot) bool { return !s.Running })
	var runResult struct {
		RunID string `json:"run_id"`
	}
	for _, call := range []string{"run-flow-2", "run-flow-3"} {
		var result struct {
			RunID string `json:"run_id"`
		}
		if err := json.Unmarshal([]byte(capabilityToolOutput(t, snapshot, call, false)), &result); err != nil ||
			result.RunID == "" || (runResult.RunID != "" && result.RunID != runResult.RunID) {
			t.Fatalf("idempotent flow call = %+v, %v", result, err)
		}
		runResult.RunID = result.RunID
	}
	runs, err := service.ListFlowRuns(def.FlowID)
	if err != nil || len(runs) != 1 || runs[0].RunID != runResult.RunID {
		t.Fatalf("workflow ran twice: %+v, %v", runs, err)
	}
	reopened := newTestService(cfg, &stubCaller{})
	if _, err := reopened.OpenSessionRef(ctx, SessionRef{SessionID: lead, OwnerNodeID: service.workArchitectureNode()}); err != nil {
		t.Fatal(err)
	}
	delivery, err := reopened.GetTurnFlowDelivery(ctx, lead, turn.TurnID, runResult.RunID)
	if err != nil || delivery.Delivery.ID != runResult.RunID || delivery.Digest != published.Digest ||
		delivery.Budget == nil || delivery.Budget.Unit != "milliseconds" || delivery.Budget.Limit != 120000 {
		t.Fatalf("reopened flow delivery = %+v, %v", delivery, err)
	}
	foreign := memory.WithOwner(ctx, memory.Owner{TenantID: "tenant", UserID: "other"})
	if _, err := reopened.GetTurnFlowDelivery(foreign, lead, turn.TurnID, runResult.RunID); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("foreign flow evidence = %v", err)
	}
	if _, err := reopened.ReplyFlowRunHuman(ctx, def.FlowID, runResult.RunID, "approve", "approved"); err != nil {
		t.Fatal(err)
	}
	accepted, err := reopened.GetTurnFlowDelivery(ctx, lead, turn.TurnID, runResult.RunID)
	if err != nil || accepted.Status != "completed" {
		t.Fatalf("approved flow delivery = %+v, %v", accepted, err)
	}
	def.TimeoutSec = 121
	if desktopFlowBudget(def) {
		t.Fatal("over-budget flow was eligible")
	}
}
