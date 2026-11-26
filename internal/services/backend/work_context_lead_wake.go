package backend

import (
	"context"
	"fmt"
	"time"

	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/taskboardtelemetry"
)

// Status policy and wake-up copy live in taskboardtelemetry. These wrappers
// preserve the existing backend-local call surface.
func executionTrouble(ex taskboard.Execution, now time.Time, threshold time.Duration) (reason, detail string) {
	return taskboardtelemetry.ExecutionTrouble(ex, now, threshold)
}

func troubleLabel(reason string) string { return taskboardtelemetry.TroubleLabel(reason) }

func wakePrompt(card taskboard.Card, reason, detail string) string {
	return taskboardtelemetry.WakePrompt(card, reason, detail)
}

func latestExecution(card taskboard.Card) (taskboard.Execution, bool) {
	return taskboardtelemetry.LatestExecution(card)
}

// leadSessionFor returns the stream's lead conversation id, or "".
func (s *Service) leadSessionFor(ctx context.Context, store *workcontext.Store, scope workcontext.Scope, contextID string) string {
	index, err := store.SessionIndex(ctx, scope)
	if err != nil {
		return ""
	}
	for _, link := range index[contextID] {
		if link.Role == "lead" {
			return link.SessionID
		}
	}
	return ""
}

// wakeLeadOnExecutionTrouble wakes the resident lead at most once per
// execution/reason. The persisted event is the deduplication gate.
func (s *Service) wakeLeadOnExecutionTrouble(
	ctx context.Context,
	store *workcontext.Store,
	scope workcontext.Scope,
	link workcontext.OpenDelegation,
	card taskboard.Card,
	now time.Time,
) {
	execution, ok := latestExecution(card)
	if !ok {
		return
	}
	reason, detail := executionTrouble(execution, now, reconcileStallThreshold)
	if reason == "" {
		return
	}
	dedup := "leadwake:" + card.ID + ":" + execution.ID + ":" + reason
	body := fmt.Sprintf("%s · %s：%s", card.Title, troubleLabel(reason), detail)
	isNew, err := store.RecordEventIfNew(ctx, scope, link.ContextID, "execution_"+reason, body,
		"taskboard://"+card.ID, dedup)
	if err != nil || !isNew {
		return
	}
	leadID := s.leadSessionFor(ctx, store, scope, link.ContextID)
	if leadID == "" {
		logger.Warnf("lead wake: stream %s has no lead conversation; recorded event only", link.ContextID)
		return
	}
	if _, err := s.requireSession(leadID); err != nil {
		logger.Infof("lead wake: lead %s not resident; recorded event only (%s)", leadID, body)
		return
	}
	envelope := message.NewRuntimeEnvelope(message.SourceBackground, leadID, "work_context",
		wakePrompt(card, reason, detail), s.now(), map[string]string{
			"work_context_id": link.ContextID,
			"taskboard_card":  card.ID,
			"execution_id":    execution.ID,
			"wake_reason":     reason,
		})
	if _, err := s.SubmitAsync(ctx, leadID, envelope); err != nil {
		logger.Warnf("lead wake: submit to %s failed: %v", leadID, err)
	}
}
