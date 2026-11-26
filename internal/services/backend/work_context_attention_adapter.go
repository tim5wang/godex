package backend

import (
	"context"
	"time"

	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/workattention"
)

type AttentionEntry = workattention.Entry
type AttentionItem = workattention.Item
type AttentionMetrics = workattention.Metrics
type DeferredAttention = workattention.Deferred
type AttentionView = workattention.View
type NudgeNotifier = workattention.Notifier

const (
	attentionDailyCap          = workattention.DefaultDailyCap
	attentionPerStreamDailyCap = workattention.DefaultPerStreamDailyCap
	nudgeEventKind             = workattention.NudgeEventKind
	unreadAgingAfter           = 72 * time.Hour
	unreadAgingFloor           = workattention.DefaultAgingFloor
	unreadAgingCeiling         = workattention.DefaultAgingCeiling
	unreadAgingMinSamples      = workattention.DefaultAgingMinSamples

	AttentionHigh   = "high"
	AttentionNormal = "normal"
	AttentionLow    = "low"

	AttentionKindDelegationReview   = "delegation_review"
	AttentionKindDelegationMissing  = "delegation_missing"
	AttentionKindFactReview         = "fact_review"
	AttentionKindTodoOverdue        = "todo_overdue"
	AttentionKindTodoSoon           = "todo_soon"
	AttentionKindTodoBlocked        = "todo_blocked"
	AttentionKindCheckpointBlocker  = "checkpoint_blocker"
	AttentionKindCheckpointQuestion = "checkpoint_question"
)

func (s *Service) attentionRuntime() *workattention.Runtime {
	if s == nil {
		return workattention.New(workattention.Dependencies{})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attentionRT == nil {
		s.attentionRT = workattention.New(workattention.Dependencies{
			WorkContexts:    s.WorkContexts,
			TaskboardLedger: s.TaskboardLedger,
			Now:             func() time.Time { return s.now() },
			OnExecutionTrouble: func(ctx context.Context, store *workcontext.Store, scope workcontext.Scope, link workcontext.OpenDelegation, card taskboard.Card, now time.Time) {
				s.wakeLeadOnExecutionTrouble(ctx, store, scope, link, card, now)
			},
		})
	}
	return s.attentionRT
}

func (s *Service) SetNudgeNotifier(notifier NudgeNotifier) {
	s.attentionRuntime().SetNotifier(notifier)
}

func (s *Service) RecordAttentionAction(ctx context.Context, scope workcontext.Scope, contextID string, input workcontext.AttentionActionInput) (workcontext.AttentionAction, error) {
	return s.attentionRuntime().RecordAttentionAction(ctx, scope, contextID, input)
}

func (s *Service) AttentionInbox(ctx context.Context, scope workcontext.Scope) (AttentionView, error) {
	return s.attentionRuntime().AttentionInbox(ctx, scope)
}

func (s *Service) StartAttentionSweep(ctx context.Context) error {
	return s.attentionRuntime().StartAttentionSweep(ctx)
}

func (s *Service) StopAttentionSweep(ctx context.Context) {
	s.attentionRuntime().StopAttentionSweep(ctx)
}

func (s *Service) sweepAttentionOnce(ctx context.Context) {
	s.attentionRuntime().SweepOnce(ctx)
}

func thresholdsFromStamps(stamps []workcontext.EventStamp) map[string]time.Duration {
	return workattention.ThresholdsFromStamps(stamps)
}

func inQuietHours(now time.Time) bool {
	return workattention.InQuietHours(now)
}

func inDigestCatchUpWindow(now time.Time) bool {
	return workattention.InDigestCatchUpWindow(now)
}
