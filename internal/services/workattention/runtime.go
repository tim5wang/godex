package workattention

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

// Dependencies are the host capabilities used by the attention runtime.
type Dependencies struct {
	WorkContexts       func() (*workcontext.Store, error)
	TaskboardLedger    func() *taskboard.Ledger
	Now                func() time.Time
	OnExecutionTrouble func(context.Context, *workcontext.Store, workcontext.Scope, workcontext.OpenDelegation, taskboard.Card, time.Time)
}

type Runtime struct {
	deps Dependencies

	attentionMu     sync.Mutex
	attentionCancel context.CancelFunc
	attentionDone   chan struct{}
	nudgeMu         sync.Mutex
	nudgeNotifier   Notifier
}

func New(deps Dependencies) *Runtime {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &Runtime{deps: deps}
}

func (s *Runtime) WorkContexts() (*workcontext.Store, error) {
	if s == nil || s.deps.WorkContexts == nil {
		return nil, fmt.Errorf("work context storage unavailable")
	}
	return s.deps.WorkContexts()
}

func (s *Runtime) TaskboardLedger() *taskboard.Ledger {
	if s == nil || s.deps.TaskboardLedger == nil {
		return nil
	}
	return s.deps.TaskboardLedger()
}

func (s *Runtime) now() time.Time {
	if s == nil || s.deps.Now == nil {
		return time.Now()
	}
	return s.deps.Now()
}

func (s *Runtime) executionTrouble(ctx context.Context, store *workcontext.Store, scope workcontext.Scope, link workcontext.OpenDelegation, card taskboard.Card, now time.Time) {
	if s == nil || s.deps.OnExecutionTrouble == nil {
		return
	}
	s.deps.OnExecutionTrouble(ctx, store, scope, link, card, now)
}

const (
	DefaultDailyCap          = 12
	DefaultPerStreamDailyCap = 4
	DefaultAgingFloor        = 24 * time.Hour
	DefaultAgingCeiling      = 14 * 24 * time.Hour
	DefaultAgingMinSamples   = 3
	NudgeEventKind           = "nudge"
)

func ThresholdsFromStamps(stamps []workcontext.EventStamp) map[string]time.Duration {
	return thresholdsFromStamps(stamps)
}

func InQuietHours(now time.Time) bool {
	return inQuietHours(now)
}

func InDigestCatchUpWindow(now time.Time) bool {
	return inDigestCatchUpWindow(now)
}
