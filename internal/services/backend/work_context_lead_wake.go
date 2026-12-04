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
func executionTrouble(ex taskboard.Execution, now time.Time, threshold time.Duration, live bool) (reason, detail string) {
	return taskboardtelemetry.ExecutionTrouble(ex, now, threshold, live)
}

func troubleLabel(reason string) string { return taskboardtelemetry.TroubleLabel(reason) }

func wakePrompt(card taskboard.Card, reason, detail string) string {
	return taskboardtelemetry.WakePrompt(card, reason, detail)
}

func reviewReady(card taskboard.Card, now time.Time, window time.Duration) (string, bool) {
	return taskboardtelemetry.ReviewReady(card, now, window)
}

// leadWakeReviewWindow bounds how late a completed run may be and still wake the
// lead. The attention sweep walks every open delegation, so without this bound
// the first sweep after an upgrade would fire one wake per historical in_review
// card. It also means a card that has been sitting in review for longer than the
// window is assumed to be already known and stays in the passive inbox only.
const leadWakeReviewWindow = 30 * time.Minute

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
	// Ask the session whether a turn is still running. The card's UpdatedAt only
	// moves on coarse bookkeeping, so a worker that has been reading, editing and
	// running tests without touching it looks identical to a hung one. Liveness is
	// the one fact that separates those two cases, and only the session knows it.
	live := s.runningState(executionSessionID(execution))
	reason, detail := executionTrouble(execution, now, reconcileStallThreshold, live)
	if reason == "" {
		// A successful run is not a "trouble" state, but it does need the lead:
		// nobody else is going to read the result and report it. Without this the
		// loop only closes on failure, which is backwards — completed work is the
		// case that actually needs a next step.
		if reviewDetail, ok := reviewReady(card, now, leadWakeReviewWindow); ok {
			reason, detail = "review_ready", reviewDetail
		}
	}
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
