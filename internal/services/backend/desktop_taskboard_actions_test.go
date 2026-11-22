package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/commands"
	"github.com/tim5wang/godex/internal/toolruntime"
)

func TestDesktopTaskboardComposesReadPreviewAndIdempotentStart(t *testing.T) {
	cfg := newTestConfig(t)
	var leadID, cardID, delegationID, previewRef string
	var leadCalls int
	caller := taskCapabilityCaller(func(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
		usage, _ := conversation.UsageContextFromContext(ctx)
		if usage.SessionID != leadID {
			return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("Worker received the task.")}}, nil
		}
		leadCalls++
		var response protocol.Response
		switch leadCalls {
		case 1:
			response = capabilityControlResponse("find", "list", "")
		case 2:
			response = capabilityControlResponse("read-schema", "select", readDesktopCard)
		case 3:
			response.Content = []protocol.Block{protocol.ToolUseBlock("read-card", readDesktopCard, map[string]any{"card_id": cardID})}
		case 4:
			response = capabilityControlResponse("preview-schema", "select", previewDesktopDelegation)
		case 5:
			response.Content = []protocol.Block{protocol.ToolUseBlock("preview-card", previewDesktopDelegation, map[string]any{"card_id": cardID})}
		case 6:
			var preview struct {
				Ref string `json:"preview_ref"`
			}
			var output string
			for _, message := range req.Messages {
				for _, block := range message.Content {
					if block.Type == protocol.BlockToolResult && block.ToolUseID == "preview-card" {
						output = block.Content
					}
				}
			}
			if err := json.Unmarshal([]byte(output), &preview); err != nil || preview.Ref == "" {
				return nil, fmt.Errorf("dispatch preview did not return a reference: %q", output)
			}
			previewRef = preview.Ref
			response = capabilityControlResponse("start-schema", "select", startDesktopDelegation)
			response.Content = append([]protocol.Block{
				protocol.ToolUseBlock("legacy-card-list", "taskboard", map[string]any{"action": "list"}),
				protocol.ToolUseBlock("old-card-read", "taskboard", map[string]any{"action": "get", "card_id": cardID}),
				protocol.ToolUseBlock("old-taskboard-start", "taskboard", map[string]any{"action": "dispatch", "card_id": cardID}),
				protocol.ToolUseBlock("old-desktop-start", "work_context", map[string]any{"action": "dispatch", "delegation_id": delegationID}),
			}, response.Content...)
		case 7, 8:
			response.Content = []protocol.Block{protocol.ToolUseBlock(fmt.Sprintf("start-%d", leadCalls), startDesktopDelegation, map[string]any{
				"card_id": cardID, "preview_ref": previewRef,
			})}
		case 9:
			response.Content = []protocol.Block{protocol.TextBlock("The reviewed dispatch started.")}
		default:
			return nil, fmt.Errorf("unexpected lead request %d", leadCalls)
		}
		return &response, nil
	})
	service := trackTestService(cfg, NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg)))
	ctx, desktop, sessionID := taskCapabilityDesktop(t, service)
	leadID = sessionID
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	task, err := service.DelegateWork(ctx, scope, desktop.ID, WorkDelegationInput{
		RequestID: "desktop-dispatch-task", Title: "Read the synthetic evidence",
		Acceptance: []string{"Report one verified result"}, TemplateID: "minimal",
	})
	if err != nil {
		t.Fatal(err)
	}
	cardID = task.Card.ID
	delegationID = task.Delegation.ID
	foreign, err := service.TaskboardLedger().CreateCard(taskboard.CreateCardInput{Title: "Independent board card"})
	if err != nil {
		t.Fatal(err)
	}
	leadSession, err := service.requireSessionFor(ctx, leadID)
	if err != nil {
		t.Fatal(err)
	}
	leadSession.agent.ActivateBundles("task_board")
	turn := submitCapabilityTestTurn(t, ctx, service, leadID, "Read the planned card and start its approved work.")
	snapshot := waitForBackendSnapshot(t, service, leadID, func(s Snapshot) bool { return !s.Running })
	capabilities := turnRecordByID(snapshot.Turns, turn.TurnID).Capabilities
	if capabilities == nil || capabilities.PolicyVersion != desktopActionsPolicy || capabilities.CallsStarted != 4 ||
		len(capabilities.Receipts) != 4 {
		t.Fatalf("taskboard capability accounting = %+v", capabilities)
	}
	for _, id := range []string{"old-card-read", "old-taskboard-start", "old-desktop-start"} {
		if output := capabilityToolOutput(t, snapshot, id, true); !strings.Contains(output, "task_capabilities") {
			t.Fatalf("legacy action %s bypassed the scoped entry point: %q", id, output)
		}
	}
	if output := capabilityToolOutput(t, snapshot, "legacy-card-list", false); !strings.Contains(output, cardID) || strings.Contains(output, foreign.ID) {
		t.Fatalf("reactivated board crossed the desktop boundary: %q", output)
	}
	if output := capabilityToolOutput(t, snapshot, "start-7", false); output == "" {
		t.Fatal("first dispatch had no output")
	}
	if output := capabilityToolOutput(t, snapshot, "start-8", false); output == "" {
		t.Fatal("dispatch replay had no output")
	}
	first, replay := capabilities.Receipts[2], capabilities.Receipts[3]
	if first.Delivery.Kind != "taskboard_execution" || first.Delivery != replay.Delivery {
		t.Fatalf("dispatch replay receipts differ: %+v, %+v", first, replay)
	}
	card, err := service.TaskboardLedger().GetCard(cardID)
	if err != nil || len(card.Executions) != 1 || card.Executions[0].ID != first.Delivery.ID {
		t.Fatalf("dispatch created multiple executions: %+v, %v", card.Executions, err)
	}
	workerID := card.Executions[0].SessionID
	waitForBackendSnapshot(t, service, workerID, func(s Snapshot) bool { return !s.Running })
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	if role, err := store.SessionRole(ctx, scope, desktop.ID, workerID); err != nil || role != "worker" {
		t.Fatalf("execution session role = %q, %v", role, err)
	}
}

func TestDesktopTaskboardActionRechecksCardAndLead(t *testing.T) {
	service := newTestService(newTestConfig(t), &stubCaller{})
	ctx, desktop, leadID := taskCapabilityDesktop(t, service)
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := store.Create(ctx, scope, workcontext.ContextInput{Title: "Another desktop"})
	if err != nil {
		t.Fatal(err)
	}
	create := func(id string) WorkDelegationResult {
		t.Helper()
		task, err := service.DelegateWork(ctx, scope, id, WorkDelegationInput{
			RequestID: "task-" + id, Title: "Check evidence", Acceptance: []string{"One check"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	ownCard, foreignCard := create(desktop.ID).Card, create(foreign.ID).Card
	lead, err := service.requireSessionFor(ctx, leadID)
	if err != nil {
		t.Fatal(err)
	}
	tools := service.desktopTaskboardActions(lead, store, scope, desktop.ID, "test-turn")
	read := tools[0]
	if read.Name() != readDesktopCard {
		t.Fatalf("unexpected fixture action %q", read.Name())
	}
	if _, err := read.Execute(ctx, map[string]any{"card_id": ownCard.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Execute(ctx, map[string]any{"card_id": foreignCard.ID}); !errors.Is(err, workcontext.ErrNotFound) {
		t.Fatalf("card escaped its desktop: %v", err)
	}
	start := tools[2]
	if _, err := start.Execute(ctx, map[string]any{"card_id": ownCard.ID, "preview_ref": "invented"}); !errors.Is(err, workcontext.ErrInvalid) {
		t.Fatalf("start accepted a fabricated preview: %v", err)
	}
	member, err := service.LinkWorkSession(ctx, scope, desktop.ID, WorkSessionInput{Topic: "New lead"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetMainSession(ctx, scope, desktop.ID, member.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Execute(ctx, map[string]any{"card_id": ownCard.ID}); !errors.Is(err, workcontext.ErrNotFound) {
		t.Fatalf("former lead retained access: %v", err)
	}
}

func TestDesktopTaskboardDispatchBindsThePreviewedTemplateRevision(t *testing.T) {
	caller := &stubCaller{responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("Ready for review.")}}}}
	service := newTestService(newTestConfig(t), caller)
	ctx, desktop, leadID := taskCapabilityDesktop(t, service)
	template := templates.AgentTemplate{ID: "preview-worker", Name: "Preview worker", Tools: []string{"read_file"}}
	if err := service.SaveAgentTemplate(template); err != nil {
		t.Fatal(err)
	}
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	task, err := service.DelegateWork(ctx, scope, desktop.ID, WorkDelegationInput{
		RequestID: "template-version-check", Title: "Check the template", Acceptance: []string{"Return evidence"}, TemplateID: template.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	lead, err := service.requireSessionFor(ctx, leadID)
	if err != nil {
		t.Fatal(err)
	}
	const turnID = "template-preview"
	ledger := service.TaskboardLedger()
	executor := NewTaskboardExecutor(service, ledger)
	plan, err := executor.prepareDesktopDispatch(ctx, task.Card)
	if err != nil {
		t.Fatal(err)
	}
	ref := desktopDispatchPreviewRef(leadID, turnID, plan)
	now := service.now()
	lead.recordTurnStarted(turnID, message.NewTextEnvelope(message.SourceWeb, leadID, "owner", "Preview the dispatch.", now), 0, now)
	lead.turns[0].Capabilities = &toolruntime.TaskCapabilitySummary{
		Receipts: []toolruntime.TaskCapabilityReceipt{{Action: previewDesktopDelegation, Status: "completed", Ref: ref}},
	}

	template.Tools = []string{"find"}
	if err := service.SaveAgentTemplate(template); err != nil {
		t.Fatal(err)
	}
	if _, err := executor.startDesktopDispatch(ctx, lead, turnID, task.Card, ref); !errors.Is(err, taskboard.ErrVersionConflict) {
		t.Fatalf("dispatch accepted a changed template revision: %v", err)
	}
	card, err := ledger.GetCard(task.Card.ID)
	if err != nil || len(card.Executions) != 0 {
		t.Fatalf("stale preview created an execution: %+v, %v", card.Executions, err)
	}

	// Exercise a registry change after validation and before opening the worker.
	_, workerID, err := executor.executeDispatchPlan(ctx, card, plan, "validated-template", true)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := waitForBackendSnapshot(t, service, workerID, func(s Snapshot) bool { return !s.Running })
	active := snapshot.ToolCatalog.ActiveTools
	if !slices.Contains(active, "read_file") || slices.Contains(active, "find") {
		t.Fatalf("worker did not use the validated revision: %v", active)
	}
}
