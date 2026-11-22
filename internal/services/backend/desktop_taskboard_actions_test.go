package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/commands"
)

func TestDesktopTaskboardComposesReadPreviewAndIdempotentStart(t *testing.T) {
	cfg := newTestConfig(t)
	var leadID, cardID, previewRef string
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
	turn := submitCapabilityTestTurn(t, ctx, service, leadID, "Read the planned card and start its approved work.")
	snapshot := waitForBackendSnapshot(t, service, leadID, func(s Snapshot) bool { return !s.Running })
	capabilities := turnRecordByID(snapshot.Turns, turn.TurnID).Capabilities
	if capabilities == nil || capabilities.PolicyVersion != desktopActionsPolicy || capabilities.CallsStarted != 4 ||
		len(capabilities.Receipts) != 4 {
		t.Fatalf("taskboard capability accounting = %+v", capabilities)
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
