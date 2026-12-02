package backend

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/workemployee"
	"github.com/tim5wang/godex/internal/tools"
)

func (s *sessionState) clearTurnDelivery(turnID string) {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	if idx := turnRecordIndex(s.turns, turnID); idx >= 0 {
		s.turns[idx].Delivery = nil
	}
}

func (s *sessionState) recordTurnDelivery(turnID, status, pendingRequestID, text string, attachments []message.AttachmentRef, runErr error, outcome *workemployee.Outcome) *events.TurnDelivery {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	idx := turnRecordIndex(s.turns, turnID)
	if idx < 0 {
		return nil
	}
	delivery := events.TurnDelivery{ID: turnID + ":delivery", Text: text, PendingRequestID: pendingRequestID}
	if previous := s.turns[idx].Delivery; previous != nil {
		if delivery.Text == "" {
			delivery.Text = previous.Text
		}
		delivery.AttachmentIDs = slices.Clone(previous.AttachmentIDs)
	}
	for _, attachment := range attachments {
		if attachment.ID != "" && !slices.Contains(delivery.AttachmentIDs, attachment.ID) {
			delivery.AttachmentIDs = append(delivery.AttachmentIDs, attachment.ID)
		}
	}
	if capabilities := s.turns[idx].Capabilities; capabilities != nil {
		for _, receipt := range capabilities.Receipts {
			if receipt.Status == "completed" && receipt.Delivery.ID != "" && !slices.Contains(delivery.References, receipt.Delivery) {
				delivery.References = append(delivery.References, receipt.Delivery)
			}
		}
	}
	if status == "error" && runErr != nil {
		delivery.Failure = conversation.TurnFailureMessage(runErr)
	}
	s.turns[idx].Delivery = &delivery
	s.turns[idx].EmployeeOutcome = outcome
	return &delivery
}

func (s *Service) publishTurnCompletion(session *sessionState, turnID, status string, updatedAt time.Time, priorMessageCount int, checkpointWritten, publishDesktop bool, delivery *events.TurnDelivery) {
	sessionID := session.id
	session.events.Emit(events.Event{
		SessionID: sessionID,
		TurnID:    turnID,
		Type:      events.EventSnapshotReady,
		Timestamp: updatedAt,
		Payload: events.SnapshotPayload{
			UpdatedAt: updatedAt,
			Running:   false,
		},
	})

	// Persist the desktop event before notifying clients to refresh their panels,
	// otherwise a fast turn_completed listener can re-read the old timeline.
	if publishDesktop {
		s.recordWorkContextSessionTurn(session, turnID, status)
	}
	session.events.Emit(events.Event{
		SessionID: sessionID,
		TurnID:    turnID,
		Type:      events.EventTurnCompleted,
		Timestamp: updatedAt,
		Payload:   events.TurnPayload{Status: status, Delivery: delivery},
	})
	if publishDesktop {
		s.captureTurnMemories(session, updatedAt, turnID, status, priorMessageCount)
	}
	_ = s.writeSessionTimeline(session)

	// The turn reached a terminal status and the last persist above captured
	// the full timeline into a durable checkpoint. Rotate the append-only
	// event journal so it only carries crash-recovery deltas since the last
	// completed turn instead of growing unboundedly. Rotation is best-effort:
	// a stale journal is harmless (events deduplicate on replay), so a failure
	// here never fails the turn itself.
	if isTerminalTurnStatus(status) && checkpointWritten {
		_ = s.rotateSessionEventJournal(session)
	}
}

func (s *Service) commitAgentTurnOutcome(ctx context.Context, session *sessionState, turn preparedUserTurn, worker *taskboardWorkerTurn, replyText string, artifactPaths []string, workspaceBefore *ledgerWorkspaceSnapshot, runErr error) (*SubmitResult, error) {
	sessionID, turnID := session.id, turn.TurnID
	envelope, runtimeCtx, priorMessageCount := turn.Envelope, turn.RuntimeContext, turn.PriorMessageCount
	returnErr := runErr
	submitStatus := "completed"
	pendingApproval := false
	pendingRequestID := ""
	var pendingErr tools.ErrPermissionPending
	turnCanceled := errors.Is(context.Cause(ctx), ErrTurnCanceled)
	publishDesktop := true
	if worker != nil {
		grantErr := worker.withActiveGrant(context.WithoutCancel(ctx), true, nil)
		if grantErr != nil {
			publishDesktop = false
			turnCanceled = turnCanceled || errors.Is(grantErr, workcontext.ErrNotFound) || errors.Is(grantErr, taskboard.ErrInvalidTransition)
			if err := worker.closeIfRevoked(grantErr); errors.Is(grantErr, workcontext.ErrNotFound) && !errors.Is(err, workcontext.ErrNotFound) {
				logger.Warnf("close revoked desktop execution %s: %v", worker.run.ID, err)
			}
		}
		publishDesktop = publishDesktop && !turnCanceled
	}
	if turnCanceled {
		submitStatus = "canceled"
		returnErr = nil
		session.agent.ClearPendingResume()
	} else if errors.As(runErr, &pendingErr) {
		pendingApproval = true
		pendingRequestID = strings.TrimSpace(pendingErr.RequestID)
		submitStatus = "pending_approval"
		returnErr = nil
		session.agent.SetPendingResume(pendingRequestID, priorMessageCount, envelope, runtimeCtx, session.pendingTurnInjections(turnID)...)
	} else {
		session.agent.ClearPendingResume()
	}
	var artifactAttachments []message.AttachmentRef
	var artifactWarnings []string
	if worker == nil || publishDesktop {
		artifactAttachments, artifactWarnings = s.materializeArtifactPaths(sessionID, artifactPaths)
	}
	if len(artifactAttachments) > 0 {
		session.agent.AppendAssistantDelivery("", "", artifactAttachments)
	}
	updatedAt := s.now()
	status := submitStatus
	if runErr != nil && !pendingApproval && !turnCanceled {
		status = "error"
	}
	if status != "pending_approval" {
		session.promoteTurnInjectionsToQueue(turnID, updatedAt)
		_ = s.writeSessionQueue(session)
	}
	errorText := ""
	if status == "error" && runErr != nil {
		// 5.2 Turn Error layering: a NonRetryableTurnError carries a precise
		// user-facing message (e.g. an invalid request shape) that should
		// surface verbatim; every other failure keeps the raw error so
		// provider internals stay debuggable without leaking via the UI.
		if conversation.ClassifyTurnError(runErr) == conversation.TurnErrorNonRetryable {
			errorText = conversation.TurnFailureMessage(runErr)
		} else {
			errorText = runErr.Error()
		}
	}
	status = memoryVerificationTurnStatus(status, runErr)
	var outcome *workemployee.Outcome
	if worker != nil && worker.run.Host.EmployeeRunID != "" && publishDesktop && status == "completed" {
		decision, body := workemployee.ParseOutcome(replyText)
		outcome, replyText = &decision, body
	}
	var delivery *events.TurnDelivery
	if worker == nil || !turnCanceled {
		delivery = session.recordTurnDelivery(turnID, status, pendingRequestID, replyText, artifactAttachments, runErr, outcome)
	} else {
		session.clearTurnDelivery(turnID)
	}
	session.updateTurnStatus(turnID, status, pendingRequestID, errorText, updatedAt)
	if status == "error" {
		session.updateTurnPhase(turnID, conversation.PhaseError, "", "", updatedAt)
	} else if status == "canceled" || status == "interrupted" {
		session.updateTurnPhase(turnID, conversation.PhaseInterrupted, "", "", updatedAt)
	}
	changedFiles, changesKnown := ledgerWorkspaceChanges(workspaceBefore)
	ledgerErr := s.updateProjectLedgerFromTurn(session, turnID, envelope, status, runErr, priorMessageCount, updatedAt, changedFiles, changesKnown)
	turnWriteErr := s.writeSessionTurns(session)
	persistErr := s.persistSession(session, updatedAt)
	for _, err := range []error{ledgerErr, turnWriteErr, persistErr} {
		if err == nil {
			continue
		}
		if returnErr == nil {
			returnErr = err
		} else {
			session.events.Emit(events.Event{
				SessionID: sessionID,
				TurnID:    turnID,
				Type:      events.EventWarningRaised,
				Timestamp: updatedAt,
				Payload: events.NoticePayload{
					Message: fmt.Sprintf("failed to persist session state: %v", err),
				},
			})
		}
	}
	for _, warning := range artifactWarnings {
		session.events.Emit(events.Event{
			SessionID: sessionID,
			TurnID:    turnID,
			Type:      events.EventWarningRaised,
			Timestamp: updatedAt,
			Payload:   events.NoticePayload{Message: warning},
		})
	}

	if worker != nil && publishDesktop && status == "completed" {
		publishDesktop = turnWriteErr == nil && persistErr == nil && delivery != nil &&
			s.publishWorkerDelivery(ctx, session, worker, delivery.ID)
	}
	s.publishTurnCompletion(session, turnID, status, updatedAt, priorMessageCount, persistErr == nil, publishDesktop, delivery)

	return &SubmitResult{
		SessionID:        sessionID,
		TurnID:           turnID,
		Completed:        runErr == nil && !turnCanceled,
		Status:           status,
		PendingApproval:  pendingApproval,
		PendingRequestID: pendingRequestID,
		UpdatedAt:        updatedAt,
	}, returnErr
}

func (s *Service) publishWorkerDelivery(ctx context.Context, session *sessionState, worker *taskboardWorkerTurn, deliveryID string) bool {
	if worker.run.Host.EmployeeRunID != "" {
		go s.wakeEmployeeDelivery(session, worker)
		return false // The managed run owns submission to the workspace.
	}
	if err := worker.linkDelivery(context.WithoutCancel(ctx), deliveryID); err != nil {
		logger.Warnf("link taskboard delivery for %s/%s: %v", session.id, worker.run.Host.TurnID, err)
		return false
	}
	return true
}
