package backend

import (
	"fmt"
	"time"

	"github.com/tim5wang/godex/internal/domain/events"
)

type automaticResumeState string

const (
	automaticResumePending   automaticResumeState = "pending"
	automaticResumeAttempted automaticResumeState = "attempted"
)

// scheduleExactTurnResume records the restart intent on the original turn so
// both a crash before launch and a crash during the attempt have durable state.
func (s *sessionState) scheduleExactTurnResume(turnID string, boundEmployee bool) (automaticResumeState, bool) {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	idx := turnRecordIndex(s.turns, turnID)
	if idx < 0 || (!boundEmployee && s.turns[idx].Capabilities == nil) {
		return "", false
	}
	record := &s.turns[idx]
	if idx != len(s.turns)-1 || record.Envelope == nil {
		return "", true
	}
	if record.AutoResume != automaticResumeAttempted {
		record.AutoResume = automaticResumePending
	}
	return record.AutoResume, true
}

func (s *sessionState) pendingAutomaticResume() string {
	s.turnsMu.RLock()
	defer s.turnsMu.RUnlock()
	if len(s.turns) == 0 {
		return ""
	}
	latest := s.turns[len(s.turns)-1]
	if latest.AutoResume == automaticResumePending && canResumeTurnStatus(latest.Status) {
		return latest.ID
	}
	return ""
}

func (s *sessionState) claimAutomaticResume(turnID string) bool {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	idx := turnRecordIndex(s.turns, turnID)
	if idx < 0 || s.turns[idx].AutoResume != automaticResumePending {
		return false
	}
	s.turns[idx].AutoResume = automaticResumeAttempted
	return true
}

// reserveAutomaticResume takes the session gate before a reopened session is
// visible to other entrypoints. The caller holds the config read lock.
func (s *Service) reserveAutomaticResume(session *sessionState) (string, func()) {
	if session == nil || s.cfg == nil || !s.cfg.Runtime.Recovery.AutoResumeInterruptedTurns {
		return "", nil
	}
	turnID := session.pendingAutomaticResume()
	if turnID == "" {
		return "", nil
	}
	release, ok := session.tryAcquire()
	if !ok {
		return "", nil
	}
	return turnID, release
}

func (s *Service) startAutomaticResume(session *sessionState, turnID string, release func()) bool {
	if release == nil {
		return false
	}
	if _, err := s.resumeTurnWithGate(session, turnID, release, true); err != nil {
		session.events.Emit(events.Event{
			SessionID: session.id, TurnID: turnID, Type: events.EventWarningRaised, Timestamp: s.now(),
			Payload: events.NoticePayload{Message: fmt.Sprintf("Automatic resume could not start: %v", err)},
		})
		return false
	}
	return true
}

func (s *Service) warnAutomaticResumeExhausted(session *sessionState, turnID string, now time.Time) {
	session.events.Emit(events.Event{
		SessionID: session.id, TurnID: turnID, Type: events.EventWarningRaised, Timestamp: now,
		Payload: events.NoticePayload{Message: "A previous automatic resume was interrupted. Resume manually to continue this task."},
	})
}
