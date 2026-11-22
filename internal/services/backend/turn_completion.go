package backend

import (
	"time"

	"github.com/tim5wang/godex/internal/domain/events"
)

func (s *Service) publishTurnCompletion(session *sessionState, turnID, status string, updatedAt time.Time, priorMessageCount int, checkpointWritten bool) {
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
		Payload:   events.TurnPayload{Status: status},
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
