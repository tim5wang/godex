package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/workemployee"
)

func (e *TaskboardExecutor) employeeDeliveryProgress(ctx context.Context, employee workcontext.Employee, card taskboard.Card, view EmployeeRunView) (EmployeeRunView, TurnRecord, bool) {
	view.Managed, view.StepLimit = true, workemployee.DeliverySteps
	var ex taskboard.Execution
	for _, candidate := range card.Executions {
		if candidate.Host != nil && candidate.Host.EmployeeRunID == view.ID {
			ex = candidate
			view.Step++
		}
	}
	if view.Step == 0 {
		return view, TurnRecord{}, false
	}
	view.Execution = &ex
	if card.Executions[len(card.Executions)-1].ID != ex.ID || card.Blocked {
		view.Status = "needs_attention"
		return view, TurnRecord{}, false
	}
	switch ex.Status {
	case taskboard.ExecutionCancelled:
		view.Status = "canceled"
		return view, TurnRecord{}, false
	case taskboard.ExecutionFailed:
		view.Status, view.Detail = "error", ex.Summary
		return view, TurnRecord{}, false
	}
	owner := memory.Owner{TenantID: employee.TenantID, UserID: employee.OwnerID}
	snapshot, unaccepted, err := e.executionSnapshot(memory.WithOwner(ctx, owner), card, ex.SessionID, ex, ex.DeliveryID == "")
	if err != nil || len(snapshot.Turns) != 1 {
		view.Status = "running"
		if ex.DeliveryID != "" {
			view.Status = "unavailable"
		}
		if unaccepted {
			view.Status = "error"
			view.Detail = "The worker did not accept the reserved turn."
		}
		return view, TurnRecord{}, false
	}
	turn := snapshot.Turns[0]
	active := snapshot.ActiveTurnID == turn.ID
	view.Status, view.PendingRequestID = turn.Status, turn.PendingRequestID
	if ex.DeliveryID != "" && (card.Status == taskboard.StatusInReview || card.Status == taskboard.StatusDone) {
		view.Status = "waiting_review"
		view.Assignment = view.EmployeeRun.Delivery.Input
		if card.Status == taskboard.StatusDone {
			view.Status = "accepted"
		}
		view.Delivery = &protocol.DeliveryRef{Kind: "turn_delivery", ResourceID: ex.SessionID, ID: ex.DeliveryID}
		if turn.EmployeeOutcome != nil {
			view.ProposedProcedure = turn.EmployeeOutcome.Procedure
		}
		return view, turn, active
	}
	if turn.Status != "completed" {
		return view, turn, active
	}
	if card.Status != taskboard.StatusInProgress || turn.EmployeeOutcome == nil || turn.Delivery == nil {
		view.Status = "needs_attention"
		return view, turn, active
	}
	step := turn.EmployeeOutcome
	view.Status, view.Detail = "continuing", step.Detail
	if step.Action == workemployee.Handoff {
		view.Status = "needs_handoff"
		view.Assignment = view.EmployeeRun.Delivery.Input
		return view, turn, active
	}
	if step.Action == workemployee.Deliver && ex.Host.EmployeeScopeCheck {
		view.Detail = "Confirm the assignment scope before starting project work."
	} else if step.Action == workemployee.Deliver {
		view.Detail = employeeAcceptanceGap(employee, card)
		if view.Detail == "" {
			view.Status = "checking"
			return view, turn, active
		}
	}
	if view.Step >= view.StepLimit {
		view.Status = "needs_attention"
		return view, turn, active
	}
	if step.Action == workemployee.Ask && view.EmployeeRun.Delivery.Replies[turn.ID] == "" {
		view.Status, view.QuestionTurnID = "waiting_input", turn.ID
	}
	return view, turn, active
}

type EmployeeDeliveryReview struct {
	Delivery  *events.TurnDelivery      `json:"delivery"`
	Checklist []taskboard.ChecklistItem `json:"checklist"`
}

func (s *Service) EmployeeDeliveryReview(ctx context.Context, scope workcontext.Scope, desktopID, runID string) (EmployeeDeliveryReview, error) {
	_, employee, run, card, err := s.employeeDelivery(ctx, scope, desktopID, runID)
	if err != nil {
		return EmployeeDeliveryReview{}, err
	}
	executor := NewTaskboardExecutor(s, s.TaskboardLedger())
	view, turn, _ := executor.employeeDeliveryProgress(ctx, employee, card, EmployeeRunView{EmployeeRun: run})
	if (view.Status != "waiting_review" && view.Status != "accepted") || turn.Delivery == nil || turn.Delivery.ID != view.Delivery.ID {
		return EmployeeDeliveryReview{}, workcontext.ErrNotFound
	}
	return EmployeeDeliveryReview{Delivery: turn.Delivery, Checklist: card.Checklist}, nil
}

func employeeAcceptanceGap(employee workcontext.Employee, card taskboard.Card) string {
	if len(card.Checklist) != len(employee.Acceptance) {
		return "Restore the original acceptance checklist before attempting delivery."
	}
	for index, criterion := range employee.Acceptance {
		item := card.Checklist[index]
		if item.Text != criterion {
			return "Restore the original acceptance checklist before attempting delivery."
		}
		if !item.Done || strings.TrimSpace(item.Evidence) == "" {
			return "Record concrete evidence for this acceptance item before delivering: " + criterion
		}
	}
	return ""
}

func (s *Service) wakeEmployeeDelivery(session *sessionState, worker *taskboardWorkerTurn) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	release, err := session.acquire(ctx)
	if err != nil {
		return
	}
	release()
	store, err := s.WorkContexts()
	if err != nil {
		return
	}
	scope, desktopID, err := store.DelegationBinding(ctx, worker.card.ID)
	if err != nil {
		return
	}
	if err := s.advanceEmployeeDelivery(ctx, workcontext.PendingEmployeeDelivery{
		Scope: scope, ContextID: desktopID, RunID: worker.run.Host.EmployeeRunID,
	}); err != nil && ctx.Err() == nil {
		logger.Warnf("advance employee delivery %s: %v", worker.run.Host.EmployeeRunID, err)
	}
}

func (s *Service) advanceEmployeeDelivery(ctx context.Context, item workcontext.PendingEmployeeDelivery) error {
	s.employeeMu.Lock()
	defer s.employeeMu.Unlock()
	store, employee, run, card, err := s.employeeDelivery(ctx, item.Scope, item.ContextID, item.RunID)
	if err != nil {
		if errors.Is(err, workcontext.ErrNotFound) {
			if run.ID != "" {
				return store.SetEmployeeDeliveryPending(ctx, employee, run.ID, false)
			}
			return nil
		}
		return err
	}
	settle := func() error { return store.SetEmployeeDeliveryPending(ctx, employee, run.ID, false) }
	executor := NewTaskboardExecutor(s, s.TaskboardLedger())
	view, turn, active := executor.employeeDeliveryProgress(ctx, employee, card, EmployeeRunView{EmployeeRun: run})
	if view.Execution == nil || active {
		return nil
	}
	ex := *view.Execution
	worker := &taskboardWorkerTurn{executor, card, ex}
	ctx = memory.WithOwner(ctx, memory.Owner{TenantID: employee.TenantID, UserID: employee.OwnerID})
	switch view.Status {
	case "waiting_review", "accepted", "canceled":
		return settle()
	case "running", "interrupted":
		if ex.Status == taskboard.ExecutionRunning {
			// A cold, interrupted session uses the normal checkpoint recovery
			// policy when reopened. A resident session may be waiting for the operator.
			if _, err := s.requireSessionFor(ctx, ex.SessionID); errors.Is(err, ErrSessionNotFound) && turn.ID != "" {
				_, err = s.OpenSessionRef(ctx, SessionRef{SessionID: ex.SessionID, OwnerNodeID: s.workArchitectureNode()})
				return err
			}
		}
		return nil
	case "checking":
		err := worker.withActiveGrant(ctx, false, func() error {
			_, err := executor.ledger.SubmitEmployeeDelivery(card.ID, card.Version, ex.ID, turn.ID, turn.Delivery.ID)
			return err
		})
		if errors.Is(err, taskboard.ErrVersionConflict) || errors.Is(err, taskboard.ErrInvalidTransition) {
			return nil // Re-read the current version or cancellation at the next tick.
		}
		if err != nil {
			return worker.closeIfRevoked(err)
		}
		return settle()
	case "waiting_input", "continuing", "needs_attention", "needs_handoff", "error":
		if card.Status == taskboard.StatusInProgress && ex.Status == taskboard.ExecutionRunning && !card.Blocked &&
			card.Executions[len(card.Executions)-1].ID == ex.ID {
			final := taskboard.ExecutionCompleted
			if view.Status == "error" {
				final = taskboard.ExecutionFailed
			}
			err := worker.withActiveGrant(ctx, false, func() error {
				_, err := executor.ledger.FinishExecution(card.ID, ex.ID, final, view.Detail)
				return err
			})
			if err != nil {
				return worker.closeIfRevoked(err)
			}
		}
		if view.Status != "continuing" {
			return settle()
		}
	}
	if view.Status != "continuing" {
		return nil
	}
	current, err := executor.ledger.GetCard(card.ID)
	if err != nil {
		return err
	}
	if current.Status != taskboard.StatusInProgress || current.Blocked ||
		current.Executions[len(current.Executions)-1].ID != ex.ID {
		return nil
	}
	plan, err := executor.prepareDesktopDispatch(ctx, current)
	if err != nil {
		return err
	}
	if plan.TemplateRevision != employee.TemplateRevision {
		return fmt.Errorf("%w: the employee's pinned template revision changed", workcontext.ErrConflict)
	}
	plan.employee, plan.employeeRunID = true, run.ID
	plan.employeePrevious = &ex
	plan.employeeScopeCheck = ex.Host.EmployeeScopeCheck && turn.EmployeeOutcome.Action != workemployee.Proceed
	next := view.Step + 1
	plan.employeePrompt = workemployee.DeliveryPrompt(employee, run.Delivery, next, view.Detail, plan.employeeScopeCheck)
	_, err = executor.executeDispatchPlan(ctx, current, plan, fmt.Sprintf("%s-%d", employeeExecutionID(run.ID), next), true)
	if errors.Is(err, ErrSessionBusy) || errors.Is(err, taskboard.ErrVersionConflict) {
		return nil // The reservation is durable and the cron tick can retry it.
	}
	return worker.closeIfRevoked(err)
}

func (s *Service) employeeDelivery(ctx context.Context, scope workcontext.Scope, desktopID, runID string) (*workcontext.Store, workcontext.Employee, workcontext.EmployeeRun, taskboard.Card, error) {
	var (
		employee workcontext.Employee
		run      workcontext.EmployeeRun
		card     taskboard.Card
	)
	store, err := s.WorkContexts()
	if err == nil {
		employee, err = store.Employee(ctx, scope, desktopID)
	}
	if err == nil {
		run, err = store.EmployeeRun(ctx, employee, runID)
	}
	if err == nil {
		ledger := s.TaskboardLedger()
		if run.Delivery == nil || run.CardID == "" || ledger == nil {
			err = workcontext.ErrNotFound
		} else {
			card, err = ledger.GetCard(run.CardID)
			if err != nil || card.Deleted || card.CreatedBy != workActor(scope) {
				err = workcontext.ErrNotFound
			}
		}
	}
	return store, employee, run, card, err
}

func (s *Service) ReplyToEmployeeDelivery(ctx context.Context, scope workcontext.Scope, desktopID, runID, turnID, answer string) error {
	answer = strings.TrimSpace(answer)
	if turnID == "" || answer == "" || len(answer) > 4000 {
		return fmt.Errorf("%w: a question turn and an answer of at most 4000 bytes are required", workcontext.ErrInvalid)
	}
	s.employeeMu.Lock()
	defer s.employeeMu.Unlock()
	store, employee, run, _, err := s.employeeDelivery(ctx, scope, desktopID, runID)
	if err != nil {
		return err
	}
	if previous := run.Delivery.Replies[turnID]; previous != "" {
		if previous != answer {
			return fmt.Errorf("%w: this question already has an answer", workcontext.ErrConflict)
		}
		return nil
	}
	view := s.employeeRunView(ctx, employee, run)
	if view.QuestionTurnID != turnID {
		return fmt.Errorf("%w: this question is no longer pending", workcontext.ErrConflict)
	}
	if err := store.ReplyToEmployeeDelivery(ctx, employee, run, turnID, answer); err != nil {
		return err
	}
	// Reply is durable even if dispatch is busy or the server stops before waking.
	item := workcontext.PendingEmployeeDelivery{Scope: scope, ContextID: desktopID, RunID: runID}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := s.advanceEmployeeDelivery(ctx, item); err != nil && ctx.Err() == nil {
			logger.Warnf("resume employee delivery %s: %v", runID, err)
		}
	}()
	return nil
}

func (s *Service) AcceptEmployeeDelivery(ctx context.Context, scope workcontext.Scope, desktopID, runID string) error {
	s.employeeMu.Lock()
	defer s.employeeMu.Unlock()
	_, employee, run, card, err := s.employeeDelivery(ctx, scope, desktopID, runID)
	if err != nil {
		return err
	}
	view := s.employeeRunView(ctx, employee, run)
	if view.Status == "accepted" {
		return nil
	}
	if view.Status != "waiting_review" || employeeAcceptanceGap(employee, card) != "" {
		return fmt.Errorf("%w: this delivery is not ready for acceptance", workcontext.ErrConflict)
	}
	executor := NewTaskboardExecutor(s, s.TaskboardLedger())
	worker := &taskboardWorkerTurn{executor, card, *view.Execution}
	return worker.withGrant(ctx, true, func() error {
		_, err := executor.ledger.CompleteCard(card.ID, card.Version, "human", false)
		return err
	})
}

func (s *Service) SaveEmployeeDeliveryLearning(ctx context.Context, scope workcontext.Scope, desktopID, runID string, preference, procedure *string) (workcontext.EmployeeLearning, error) {
	s.employeeMu.Lock()
	defer s.employeeMu.Unlock()
	store, employee, run, _, err := s.employeeDelivery(ctx, scope, desktopID, runID)
	if err != nil {
		return workcontext.EmployeeLearning{}, err
	}
	if s.employeeRunView(ctx, employee, run).Status != "accepted" {
		return workcontext.EmployeeLearning{}, fmt.Errorf("%w: review learning from an accepted delivery", workcontext.ErrConflict)
	}
	learning := employee.Learning
	updates := []struct {
		input  *string
		value  *string
		source *string
	}{
		{preference, &learning.Preference, &learning.PreferenceRunID},
		{procedure, &learning.Procedure, &learning.ProcedureRunID},
	}
	for _, field := range updates {
		if field.input == nil {
			continue
		}
		value := strings.TrimSpace(*field.input)
		if len(value) > 4000 {
			return workcontext.EmployeeLearning{}, fmt.Errorf("%w: learning is limited to 4000 bytes per field", workcontext.ErrInvalid)
		}
		if value == *field.value {
			continue
		}
		*field.value, *field.source = value, runID
		if value == "" {
			*field.source = ""
		}
	}
	return learning, store.SaveEmployeeLearning(ctx, employee, learning)
}
