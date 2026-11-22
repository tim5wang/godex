package backend

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/commands"
	"github.com/tim5wang/godex/internal/tools"
)

func TestWorkEmployeeManualScheduledApprovalBudgetAndDisable(t *testing.T) {
	cfg := newTestConfig(t)
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	// Each manual test run asks for one human approval. The scheduled run
	// completes directly, as a periodic check with no action needed.
	var mu sync.Mutex
	var manualSession string
	var ledger *taskboard.Ledger
	calls := map[string]int{}
	caller := taskCapabilityCaller(func(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
		usage, _ := conversation.UsageContextFromContext(ctx)
		mu.Lock()
		defer mu.Unlock()
		calls[usage.SessionID]++
		if len(req.Tools) != 2 || slices.ContainsFunc(req.Tools, func(tool protocol.ToolSchema) bool {
			return tool.Name != "bash" && tool.Name != "taskboard"
		}) {
			return nil, fmt.Errorf("unexpected employee tool grant: %+v", req.Tools)
		}
		if manualSession == "" {
			manualSession = usage.SessionID
		}
		if manualSession == usage.SessionID && calls[usage.SessionID] == 1 {
			return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("approval", "bash", map[string]any{
				"command": "command -v sh",
			})}}, nil
		}
		for _, card := range ledger.ListCards(taskboard.CardFilter{}) {
			if !slices.ContainsFunc(card.Executions, func(run taskboard.Execution) bool { return run.SessionID == usage.SessionID }) {
				continue
			}
			if card.Status == taskboard.StatusInProgress {
				return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("ready", "taskboard", map[string]any{
					"action": "move", "card_id": card.ID, "to": taskboard.StatusInReview, "version": card.Version,
				})}}, nil
			}
		}
		return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("Evidence for human acceptance.")}}, nil
	})
	newService := func() *Service {
		return trackTestService(cfg, NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg)))
	}
	service := newService()
	ctx, desktop, _ := taskCapabilityDesktop(t, service)
	ledger = service.TaskboardLedger()
	if err := service.SaveAgentTemplate(templates.AgentTemplate{ID: "employee-reviewer", Name: "Reviewer", Tools: []string{"bash"}}); err != nil {
		t.Fatal(err)
	}
	spec := workcontext.EmployeeSpec{
		Name: "Reviewer", TemplateID: "employee-reviewer", Task: "Review the evidence.",
		ProjectID: ledger.ListProjects()[0].ID, RunBudget: 2, EverySeconds: 60, Acceptance: []string{"Review the evidence"},
	}
	employee, err := service.CreateWorkEmployee(ctx, scope, desktop.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	foreign := workcontext.Scope{TenantID: scope.TenantID, OwnerID: "other"}
	if _, err := service.WorkEmployee(ctx, foreign, desktop.ID); !errors.Is(err, workcontext.ErrNotFound) {
		t.Fatalf("foreign read = %v", err)
	}
	if _, err := service.TriggerWorkEmployee(ctx, foreign, desktop.ID, "foreign"); !errors.Is(err, workcontext.ErrNotFound) {
		t.Fatalf("foreign trigger = %v", err)
	}
	manual, err := service.TriggerWorkEmployee(ctx, scope, desktop.ID, "same-delivery")
	if err != nil || manual.Execution == nil {
		t.Fatalf("manual run = %+v, %v", manual, err)
	}
	run := manual.Execution
	waitForBackendSnapshot(t, service, run.SessionID, func(s Snapshot) bool { return !s.Running })
	before, err := service.WorkEmployee(ctx, scope, desktop.ID)
	if err != nil || len(before.Runs) != 1 || before.Runs[0].PendingRequestID == "" || before.Runs[0].Status != "pending_approval" {
		t.Fatalf("employee waiting for approval = %+v, %v", before, err)
	}
	due, err := time.Parse(time.RFC3339Nano, employee.NextRunAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.TickWorkEmployees(ctx, due); err != nil {
		t.Fatal(err)
	}
	if held, err := service.WorkEmployee(ctx, scope, desktop.ID); err != nil || len(held.Runs) != 1 {
		t.Fatalf("schedule repeated work while approval was pending: %+v, %v", held, err)
	}
	if err := service.CloseWorkContexts(); err != nil {
		t.Fatal(err)
	}
	restarted := newService()
	mu.Lock()
	ledger = restarted.TaskboardLedger()
	mu.Unlock()
	if _, err := restarted.OpenSessionRef(ctx, SessionRef{SessionID: run.SessionID, OwnerNodeID: service.workArchitectureNode()}); err != nil {
		t.Fatal(err)
	}
	replayed, err := restarted.TriggerWorkEmployee(ctx, scope, desktop.ID, "same-delivery")
	if err != nil || replayed.ID != manual.ID || replayed.Execution.ID != run.ID || replayed.PendingRequestID != before.Runs[0].PendingRequestID {
		t.Fatalf("manual run replay = %+v, %v", replayed, err)
	}
	approved, err := restarted.ApprovePermission(ctx, run.SessionID, replayed.PendingRequestID, tools.PermissionGrantOnce)
	if err != nil || approved.ResumeTurnID != run.Host.TurnID || approved.ResumeStatus != "completed" {
		t.Fatalf("approval did not resume exact employee turn: %+v, %v", approved, err)
	}
	card, err := ledger.GetCard(manual.CardID)
	if err != nil || card.Status != taskboard.StatusInReview {
		t.Fatalf("manual card approval = %+v, %v", card, err)
	}
	if _, err := ledger.CompleteCard(card.ID, card.Version, "human", true); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := restarted.TickWorkEmployees(ctx, due); err != nil {
			t.Fatal(err)
		}
	}
	view, err := restarted.WorkEmployee(ctx, scope, desktop.ID)
	if err != nil || view.Employee.ID != employee.ID || len(view.Runs) != 2 {
		t.Fatalf("manual and scheduled runs = %+v, %v", view, err)
	}
	scheduled := view.Runs[0]
	if scheduled.Execution == nil || scheduled.ID == manual.ID || !strings.HasPrefix(scheduled.Trigger, "schedule:") {
		t.Fatalf("scheduled run = %+v", scheduled)
	}
	waitForBackendSnapshot(t, restarted, scheduled.Execution.SessionID, func(s Snapshot) bool { return !s.Running })
	view, err = restarted.WorkEmployee(ctx, scope, desktop.ID)
	if err != nil || view.Runs[0].Delivery == nil || view.Runs[1].Delivery == nil {
		t.Fatalf("employee delivery refs = %+v, %v", view, err)
	}
	scheduledCard, err := ledger.GetCard(scheduled.CardID)
	if err != nil || scheduledCard.Status != taskboard.StatusInReview {
		t.Fatalf("scheduled card was not ready for acceptance: %+v, %v", scheduledCard, err)
	}
	if _, err := ledger.CompleteCard(scheduledCard.ID, scheduledCard.Version, "human", true); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.TriggerWorkEmployee(ctx, scope, desktop.ID, "budget"); !errors.Is(err, workcontext.ErrConflict) || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("budget did not block trigger: %v", err)
	}
	if _, err := restarted.SetWorkEmployeeEnabled(ctx, scope, desktop.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.TriggerWorkEmployee(ctx, scope, desktop.ID, "disabled"); !errors.Is(err, workcontext.ErrConflict) || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("disable did not block trigger: %v", err)
	}
	if err := restarted.TickWorkEmployees(ctx, due.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	stopped, err := restarted.WorkEmployee(ctx, scope, desktop.ID)
	if err != nil || stopped.Employee.Enabled || len(stopped.Runs) != 2 {
		t.Fatalf("disabled employee lost history or ran again: %+v, %v", stopped, err)
	}
	// Repeat the same task using the original desktop delegation and review.
	mu.Lock()
	manualSession = ""
	mu.Unlock()
	baseline, err := restarted.DelegateWork(ctx, scope, desktop.ID, WorkDelegationInput{
		RequestID: "baseline-manual", Title: employee.Name, Description: employee.Task,
		Acceptance: employee.Acceptance, ProjectID: employee.ProjectID, TemplateID: employee.TemplateID,
	})
	if err != nil {
		t.Fatal(err)
	}
	executor := NewTaskboardExecutor(restarted, ledger)
	plan, err := executor.prepareDesktopDispatch(ctx, baseline.Card)
	if err != nil {
		t.Fatal(err)
	}
	// Apply the same template tool boundary so this isolates the trigger path.
	plan.employee = true
	control, err := executor.executeDispatchPlan(ctx, baseline.Card, plan, "baseline-execution", true)
	if err != nil {
		t.Fatal(err)
	}
	controlSnapshot := waitForBackendSnapshot(t, restarted, control.SessionID, func(s Snapshot) bool { return !s.Running })
	if len(controlSnapshot.PendingPermissions) != 1 {
		t.Fatalf("baseline approval count = %d", len(controlSnapshot.PendingPermissions))
	}
	controlReply, err := restarted.ApprovePermission(ctx, control.SessionID, controlSnapshot.PendingPermissions[0].ID, tools.PermissionGrantOnce)
	if err != nil || controlReply.ResumeStatus != "completed" {
		t.Fatalf("baseline approval = %+v, %v", controlReply, err)
	}
	baselineCard, err := ledger.GetCard(baseline.Card.ID)
	if err != nil || baselineCard.Status != taskboard.StatusInReview {
		t.Fatalf("baseline card = %+v, %v", baselineCard, err)
	}
	if _, err := ledger.CompleteCard(baselineCard.ID, baselineCard.Version, "human", true); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Logf("M2_EVAL baseline_model_requests=%d manual_model_requests=%d scheduled_model_requests=%d employee_approval_waits=1 recovered=1 evidence=2 accepted=2",
		calls[control.SessionID], calls[run.SessionID], calls[scheduled.Execution.SessionID])
}
