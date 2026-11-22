package backend

import (
	"slices"
	"time"

	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
)

func (s *sessionState) recordTurnDelivery(turnID, status, pendingRequestID, text string, attachments []message.AttachmentRef, runErr error) *events.TurnDelivery {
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
	if status == "error" && runErr != nil {
		delivery.Failure = conversation.TurnFailureMessage(runErr)
	}
	s.turns[idx].Delivery = &delivery
	return &delivery
}

func (s *Service) publishTurnCompletion(session *sessionState, turnID, status string, updatedAt time.Time, priorMessageCount int, checkpointWritten bool, delivery *events.TurnDelivery) {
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
	s.recordWorkContextSessionTurn(session, turnID, status)
	session.events.Emit(events.Event{
		SessionID: sessionID,
		TurnID:    turnID,
		Type:      events.EventTurnCompleted,
		Timestamp: updatedAt,
		Payload:   events.TurnPayload{Status: status, Delivery: delivery},
	})
	s.captureTurnMemories(session, updatedAt, turnID, status, priorMessageCount)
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
