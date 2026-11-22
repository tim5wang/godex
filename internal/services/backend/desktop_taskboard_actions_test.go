package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/memory"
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
	first, replay := capabilities.Receipts[2], capabilities.Receipts[3]
	if first.Delivery.Kind != "taskboard_execution" || first.Delivery != replay.Delivery {
		t.Fatalf("dispatch replay receipts differ: %+v, %+v", first, replay)
	}
	card, err := service.TaskboardLedger().GetCard(cardID)
	if err != nil || len(card.Executions) != 1 || card.Executions[0].ID != first.Delivery.ID {
		t.Fatalf("dispatch created multiple executions: %+v, %v", card.Executions, err)
	}
	execution := card.Executions[0]
	workerID := execution.SessionID
	if execution.Host == nil || execution.Host.TurnID == "" {
		t.Fatalf("dispatch did not reserve a turn: %+v", execution)
	}
	for _, call := range []string{"start-7", "start-8"} {
		var receipt map[string]string
		output := capabilityToolOutput(t, snapshot, call, false)
		if err := json.Unmarshal([]byte(output), &receipt); err != nil || receipt["turn_id"] != execution.Host.TurnID {
			t.Fatalf("dispatch receipt %s = %q, %v", call, output, err)
		}
	}
	waitForBackendSnapshot(t, service, workerID, func(s Snapshot) bool { return !s.Running })
	card, err = service.TaskboardLedger().GetCard(cardID)
	if err != nil || card.Executions[0].DeliveryID != execution.Host.TurnID+":delivery" || card.Status != taskboard.StatusInProgress {
		t.Fatalf("worker delivery or review state = %+v, %v", card, err)
	}
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	if role, err := store.SessionRole(ctx, scope, desktop.ID, workerID); err != nil || role != "worker" {
		t.Fatalf("execution session role = %q, %v", role, err)
	}
}

func TestDesktopTaskboardReconcileRepairsPersistedDelivery(t *testing.T) {
	for _, store := range []string{"json", "sqlite"} {
		t.Run(store, func(t *testing.T) {
			cfg := newTestConfig(t)
			cfg.Storage.SessionBackend = store
			cfg.Storage.SQLitePath = filepath.Join(cfg.StateDir, "session-store.sqlite")
			workerStarted := make(chan struct{}, 1)
			workerRelease := make(chan struct{})
			defer func() {
				if workerRelease != nil {
					close(workerRelease)
				}
			}()
			caller := &stubCaller{started: workerStarted, block: workerRelease, responses: []protocol.Response{
				{Content: []protocol.Block{protocol.TextBlock("The original worker delivery.")}},
				{Content: []protocol.Block{protocol.TextBlock("An unrelated follow-up delivery.")}},
			}}
			service := newTestService(cfg, caller)
			ctx, desktop, _ := taskCapabilityDesktop(t, service)
			scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
			task, err := service.DelegateWork(ctx, scope, desktop.ID, WorkDelegationInput{
				RequestID: "reconcile-delivery", Title: "Check evidence", Acceptance: []string{"Report the result"}, TemplateID: "minimal",
			})
			if err != nil {
				t.Fatal(err)
			}
			ledger := service.TaskboardLedger()
			executor := NewTaskboardExecutor(service, ledger)
			plan, err := executor.prepareDesktopDispatch(ctx, task.Card)
			if err != nil {
				t.Fatal(err)
			}
			execution, err := executor.executeDispatchPlan(ctx, task.Card, plan, "original-dispatch", true)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-workerStarted:
			case <-time.After(3 * time.Second):
				t.Fatal("worker failed to start")
			}
			replayed, err := executor.executeDispatchPlan(ctx, task.Card, plan, execution.ID, true)
			if err != nil || replayed.ID != execution.ID || replayed.Host == nil || replayed.Host.TurnID != execution.Host.TurnID {
				t.Fatalf("busy worker replay = %+v, %v", replayed, err)
			}
			if _, err := executor.executeDispatchPlan(ctx, task.Card, plan, "other-dispatch", true); !errors.Is(err, ErrSessionBusy) {
				t.Fatalf("busy worker accepted a new dispatch: %v", err)
			}
			card, err := ledger.GetCard(task.Card.ID)
			if err != nil || len(card.Executions) != 1 {
				t.Fatalf("busy worker changed execution count: %+v, %v", card.Executions, err)
			}
			if _, err := ledger.MoveCard(card.ID, card.Version, taskboard.StatusInReview, execution.SessionID); err != nil {
				t.Fatal(err)
			}
			// Fail only the ledger write after the worker's session has saved its delivery.
			blocker := filepath.Join(cfg.StateDir, "taskboard", "ledger.json.tmp")
			if err := os.Mkdir(blocker, 0o700); err != nil {
				t.Fatal(err)
			}
			close(workerRelease)
			workerRelease = nil
			waitForBackendSnapshot(t, service, execution.SessionID, func(s Snapshot) bool { return !s.Running })
			if err := os.Remove(blocker); err != nil {
				t.Fatal(err)
			}
			card, err = ledger.GetCard(card.ID)
			if err != nil || card.Executions[0].DeliveryID != "" {
				t.Fatalf("failed receipt write left ledger changed: %+v, %v", card.Executions, err)
			}
			followUp, err := service.SubmitAsync(ctx, execution.SessionID, message.NewRuntimeEnvelope(message.SourceBackground,
				execution.SessionID, "operator", "Unrelated follow-up.", time.Now(), map[string]string{taskboardCardIDMetadataKey: card.ID}))
			if err != nil {
				t.Fatal(err)
			}
			snapshot := waitForBackendSnapshot(t, service, execution.SessionID, func(s Snapshot) bool { return !s.Running })
			if followUp.TurnID == execution.Host.TurnID || turnRecordByID(snapshot.Turns, followUp.TurnID).Delivery == nil {
				t.Fatalf("follow-up did not produce a distinct delivery: %+v", followUp)
			}

			restarted := newTestService(cfg, &stubCaller{})
			ledger = restarted.TaskboardLedger()
			executor = NewTaskboardExecutor(restarted, ledger)
			foreign := memory.WithOwner(ctx, memory.Owner{TenantID: "tenant", UserID: "other"})
			if _, err := executor.Reconcile(foreign); err != nil {
				t.Fatal(err)
			}
			card, err = ledger.GetCard(card.ID)
			if err != nil || card.Executions[0].DeliveryID != "" {
				t.Fatalf("foreign reconciliation linked a delivery: %+v, %v", card.Executions, err)
			}
			for i := 0; i < 2; i++ {
				if _, err := executor.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
				recovered, err := ledger.GetCard(card.ID)
				if err != nil || recovered.Executions[0].DeliveryID != execution.Host.TurnID+":delivery" ||
					recovered.Status != taskboard.StatusInReview || recovered.Version != card.Version+1 {
					t.Fatalf("reconcile %d linked the wrong delivery or changed review state: %+v, %v", i, recovered, err)
				}
			}
			if _, err := restarted.Snapshot(ctx, execution.SessionID); !errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("reconciliation opened the worker session: %v", err)
			}
		})
	}
}

func TestDesktopTaskboardReconcileClosesUnacceptedDispatch(t *testing.T) {
	for _, test := range []struct {
		name    string
		storage string
	}{
		{name: "json", storage: "json"},
		{name: "sqlite", storage: "sqlite"},
		{name: "newer checkpoint", storage: "json"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := newTestConfig(t)
			cfg.Storage.SessionBackend = test.storage
			cfg.Storage.SQLitePath = filepath.Join(cfg.StateDir, "session-store.sqlite")
			service := newTestService(cfg, &stubCaller{})
			ctx, desktop, _ := taskCapabilityDesktop(t, service)
			scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
			task, err := service.DelegateWork(ctx, scope, desktop.ID, WorkDelegationInput{
				RequestID: "recover-reservation", Title: "Review evidence", Acceptance: []string{"Report the findings"}, TemplateID: "minimal",
			})
			if err != nil {
				t.Fatal(err)
			}
			ledger := service.TaskboardLedger()
			executor := NewTaskboardExecutor(service, ledger)
			plan, err := executor.prepareDesktopDispatch(ctx, task.Card)
			if err != nil {
				t.Fatal(err)
			}
			worker, err := service.OpenSession(ctx, SessionLocator{Channel: taskboardSessionChannel, Key: "card-" + task.Card.ID,
				Metadata: map[string]string{sessionProjectDirMetadataKey: plan.WorkDir, "template": plan.TemplateID}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := plan.store.LinkSession(ctx, scope, desktop.ID, workcontext.SessionLink{SessionID: worker.SessionID, Role: "worker"}); err != nil {
				t.Fatal(err)
			}
			session, err := service.requireSessionFor(ctx, worker.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			release, err := session.acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			func() {
				defer release()
				// Stop after the worker baseline and the reservation have reached disk.
				if err := service.ensureDispatchBaseline(ctx, session); err != nil {
					t.Fatal(err)
				}
				host := &taskboard.HostRef{SessionID: worker.SessionID, TurnID: session.nextTurnID(service.now())}
				reserved, _, err := ledger.StartExecutionAtVersion(task.Card.ID, "reserved", worker.SessionID, "taskboard", host, plan.Version)
				if err != nil {
					t.Fatal(err)
				}
				if report, err := executor.Reconcile(ctx); err != nil || report.Finalized != 0 {
					t.Fatalf("reconcile closed a reservation during submit: %+v, %v", report, err)
				}
				if test.name == "newer checkpoint" {
					if err := service.persistSession(session, reserved.StartedAt.Add(time.Second)); err != nil {
						t.Fatal(err)
					}
				}
			}()
			untouched := newTestService(cfg, &stubCaller{responses: []protocol.Response{
				{Content: []protocol.Block{protocol.TextBlock("The retried dispatch delivered.")}},
			}})
			recoveredLedger := untouched.TaskboardLedger()
			executor = NewTaskboardExecutor(untouched, recoveredLedger)
			foreign := memory.WithOwner(ctx, memory.Owner{TenantID: "tenant", UserID: "other"})
			if report, err := executor.Reconcile(foreign); err != nil || report.Finalized != 0 {
				t.Fatalf("foreign reconcile closed a reservation: %+v, %v", report, err)
			}
			if test.name == "newer checkpoint" {
				if report, err := executor.Reconcile(ctx); err != nil || report.Finalized != 0 {
					t.Fatalf("reconcile assumed a missing turn was never accepted: %+v, %v", report, err)
				}
				return
			}
			if report, err := executor.Reconcile(ctx); err != nil || report.Finalized != 1 {
				t.Fatalf("cold reconcile did not close the reservation: %+v, %v", report, err)
			}
			if report, err := executor.Reconcile(ctx); err != nil || report.Finalized != 0 {
				t.Fatalf("repeated reconcile changed the reservation: %+v, %v", report, err)
			}
			if _, err := untouched.Snapshot(ctx, worker.SessionID); !errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("reconcile loaded or started the worker: %v", err)
			}
			card, err := recoveredLedger.GetCard(task.Card.ID)
			if err != nil || len(card.Executions) != 1 || card.Executions[0].ErrorType != taskboard.ErrTypeDispatch ||
				card.Executions[0].Status != taskboard.ExecutionFailed || card.Holder != "" || card.Status != taskboard.StatusInProgress {
				t.Fatalf("reservation was not released correctly: %+v, %v", card, err)
			}
			freshPlan, err := executor.prepareDesktopDispatch(ctx, card)
			if err != nil {
				t.Fatal(err)
			}
			execution, err := executor.executeDispatchPlan(ctx, card, freshPlan, "new-attempt", true)
			if err != nil || execution.RetryOf != "reserved" || execution.SessionID != worker.SessionID || execution.Host == nil ||
				execution.Host.TurnID == card.Executions[0].Host.TurnID {
				t.Fatalf("new attempt did not preserve lineage: %+v, %v", execution, err)
			}
			snapshot := waitForBackendSnapshot(t, untouched, worker.SessionID, func(s Snapshot) bool { return !s.Running })
			if len(snapshot.Turns) != 1 || snapshot.Turns[0].ID != execution.Host.TurnID || snapshot.Turns[0].Delivery == nil {
				t.Fatalf("worker ran anything besides the fresh attempt: %+v", snapshot.Turns)
			}
		})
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
	execution, err := executor.executeDispatchPlan(ctx, card, plan, "validated-template", true)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := waitForBackendSnapshot(t, service, execution.SessionID, func(s Snapshot) bool { return !s.Running })
	active := snapshot.ToolCatalog.ActiveTools
	if !slices.Contains(active, "read_file") || slices.Contains(active, "find") {
		t.Fatalf("worker did not use the validated revision: %v", active)
	}
}
