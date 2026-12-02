package backend

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/tools"
)

type taskboardWorkerTurn struct {
	executor *TaskboardExecutor
	card     taskboard.Card
	run      taskboard.Execution
}

func (s *Service) boundWorkerTurn(sessionID, turnID string, envelope message.Envelope) *taskboardWorkerTurn {
	cardID := envelope.Metadata[taskboardCardIDMetadataKey]
	if cardID == "" || turnID == "" {
		return nil
	}
	ledger := s.TaskboardLedger()
	if ledger == nil {
		return nil
	}
	card, err := ledger.GetCard(cardID)
	if err != nil {
		return nil
	}
	for _, run := range card.Executions {
		if run.SessionID == sessionID && run.Host != nil && run.Host.SessionID == sessionID && run.Host.TurnID == turnID {
			return &taskboardWorkerTurn{NewTaskboardExecutor(s, ledger), card, run}
		}
	}
	return nil
}

func (s *Service) boundWorkerRecord(session *sessionState, turnID string) *taskboardWorkerTurn {
	if record, ok := session.turnRecordByID(turnID); ok && record.Envelope != nil {
		return s.boundWorkerTurn(session.id, turnID, *record.Envelope)
	}
	return nil
}

// settleCancelledWorkerTurn runs under the session gate, or during cold load.
func (s *Service) settleCancelledWorkerTurn(session *sessionState, turnID string, now time.Time) error {
	record, ok := session.turnRecordByID(turnID)
	if !ok || record.Status == "completed" || record.Status == "canceled" || record.Status == "error" {
		return nil
	}
	if requestID := record.PendingRequestID; requestID != "" {
		if _, err := session.agent.DenyPendingPermission(session.id, requestID, "The desktop execution was cancelled."); err == nil {
			session.updateTurnPermissionStatus(requestID, tools.PermissionStatusDenied, now)
		}
		if pending := session.agent.PendingResumeState(); pending != nil && pending.RequestID == requestID {
			session.agent.ClearPendingResume()
		}
	}
	session.updateTurnStatus(turnID, "canceled", "", "", now)
	session.clearTurnDelivery(turnID)
	if err := s.persistSession(session, now); err != nil {
		return err
	}
	session.events.Emit(events.Event{SessionID: session.id, TurnID: turnID, Type: events.EventSnapshotReady,
		Timestamp: now, Payload: events.SnapshotPayload{UpdatedAt: now}})
	return nil
}

func (w *taskboardWorkerTurn) withGrant(ctx context.Context, requireWorker bool, apply func() error) error {
	store, err := w.executor.service.WorkContexts()
	if err != nil {
		return err
	}
	scope, _, err := store.DelegationBinding(ctx, w.card.ID)
	if err != nil {
		return err
	}
	owner := memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID}
	if caller, ok := memory.OwnerFromContext(ctx); (ok && caller != owner) || w.card.CreatedBy != workActor(scope) {
		return taskboard.ErrCardNotFound
	}
	sessionID := ""
	if requireWorker {
		sessionID = w.run.SessionID
	}
	return store.WithDelegatedCard(ctx, scope, w.card.ID, sessionID, w.run.Host.DesktopLinkID, w.run.StartedAt, apply)
}

func (w *taskboardWorkerTurn) employeeTools() ([]string, error) {
	revision := w.run.Host.TemplateRevision
	if revision == "" {
		return nil, nil
	}
	tpl, _, err := w.executor.service.ValidateAgentTemplate(w.card.TemplateID)
	if err != nil || templates.TemplateRevision(tpl) != revision {
		return nil, fmt.Errorf("%w: the employee template revision changed", taskboard.ErrInvalidTransition)
	}
	return append([]string{"taskboard"}, tpl.Tools...), nil
}

func (w *taskboardWorkerTurn) withActiveGrant(ctx context.Context, allowCompleted bool, apply func() error) error {
	return w.withGrant(ctx, true, func() error {
		card, err := w.executor.ledger.GetCard(w.card.ID)
		if err != nil {
			return err
		}
		run, found := findExecution(card, w.run.ID)
		if !found || card.Deleted ||
			(run.Status != taskboard.ExecutionRunning && !(allowCompleted && run.Status == taskboard.ExecutionCompleted)) {
			return taskboard.ErrInvalidTransition
		}
		if _, err := w.employeeTools(); err != nil {
			return err
		}
		if apply == nil {
			return nil
		}
		return apply()
	})
}

func (w *taskboardWorkerTurn) prepareRun(ctx context.Context, session *sessionState) error {
	return w.withActiveGrant(ctx, false, func() error {
		allowed, err := w.employeeTools()
		if w.run.Host.EmployeeScopeCheck {
			allowed = []string{}
		}
		if allowed != nil {
			session.agent.RestrictActiveTools(allowed)
		}
		return err
	})
}

func (w *taskboardWorkerTurn) guardTool(ctx context.Context, action, cardID string, run func() (tools.ToolResult, error)) (result tools.ToolResult, err error) {
	if cardID != w.card.ID {
		return result, taskboard.ErrCardNotFound
	}
	if w.run.Host.EmployeeRunID != "" && action == "move" {
		return result, fmt.Errorf("taskboard: managed delivery moves the card after checking acceptance evidence")
	}
	switch action {
	case "get", "move", "checklist", "comment_add", "report_touched", "merge_precheck":
	default:
		return result, fmt.Errorf("taskboard: action %q is unavailable to a desktop worker", action)
	}
	err = w.withActiveGrant(ctx, false, func() error {
		var err error
		result, err = run()
		return err
	})
	return result, err
}

func (w *taskboardWorkerTurn) linkDelivery(ctx context.Context, deliveryID string) error {
	err := w.withActiveGrant(ctx, true, func() error {
		return w.executor.ledger.LinkExecutionDelivery(w.card.ID, w.run.SessionID, w.run.Host.TurnID, deliveryID)
	})
	return w.closeIfRevoked(err)
}

func (w *taskboardWorkerTurn) closeIfRevoked(err error) error {
	if errors.Is(err, workcontext.ErrNotFound) {
		if _, closeErr := w.executor.ledger.CancelBoundExecution(w.card.ID, w.run.ID, "Desktop worker grant was revoked."); closeErr != nil {
			return closeErr
		}
	}
	return err
}

func (w *taskboardWorkerTurn) markCancelled(ctx context.Context) (taskboard.Execution, error) {
	var cancelled taskboard.Execution
	err := w.withGrant(ctx, false, func() error {
		updated, err := w.executor.ledger.CancelBoundExecution(w.card.ID, w.run.ID, "Desktop task execution cancelled.")
		cancelled, _ = findExecution(updated, w.run.ID)
		return err
	})
	if errors.Is(err, workcontext.ErrNotFound) {
		err = taskboard.ErrCardNotFound
	}
	return cancelled, err
}

// Cancel closes the exact execution in the ledger before signaling a live
// turn. It can also close a cold attempt without reopening the session.
func (e *TaskboardExecutor) Cancel(ctx context.Context, cardID, executionID string) (taskboard.Execution, error) {
	card, err := e.ledger.GetCard(cardID)
	if err != nil {
		return taskboard.Execution{}, err
	}
	run, found := findExecution(card, executionID)
	if !found || run.Host == nil || run.Host.TurnID == "" || run.Host.SessionID != run.SessionID {
		return taskboard.Execution{}, taskboard.ErrCardNotFound
	}
	worker := &taskboardWorkerTurn{e, card, run}
	cancelled, err := worker.markCancelled(ctx)
	if err != nil {
		return taskboard.Execution{}, err
	}
	if session, err := e.service.requireSessionFor(ctx, run.SessionID); err == nil {
		if _, active := session.cancelActiveTurn(run.Host.TurnID); !active {
			if release, ok := session.tryAcquire(); ok {
				defer func() {
					release()
					e.service.startQueuedTurns(session)
				}()
				if err := e.service.settleCancelledWorkerTurn(session, run.Host.TurnID, e.service.now()); err != nil {
					logger.Warnf("settle cancelled desktop execution %s: %v", run.ID, err)
				}
			}
		}
	}
	return cancelled, nil
}
