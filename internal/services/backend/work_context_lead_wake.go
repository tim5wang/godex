package backend

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

// This file closes the delegation loop: when a delegated worker stops making
// progress, the LEAD conversation is woken with a background turn instead of
// waiting for the user to notice a silent badge.
//
// Before this, a delegated task could die quietly. The desktop's attention sweep
// recorded card STATUS changes as events and pushed only the ones needing a human
// decision (in_review), so a worker that crashed, hung, or never produced a single
// turn produced NOTHING — the stream looked calm, and the only way to find out was
// to open the task board and read it. The lead could not track its own delegation.
//
// What this deliberately does NOT do:
//   - It does not wake on ordinary progress. A finished turn already raises the
//     stream's unread badge (recordWorkContextSessionTurn), and the attention
//     discipline pushes only decision-class changes; waking on every step would
//     turn the lead into a poller and burn its context.
//   - It does not try to REPAIR the run. Recovery (recover/retry) stays an explicit
//     act by the lead or the human, because guessing is worse than saying "stuck".
//   - It does not fail when the lead is not resident. Only a resident session can
//     take a turn, so a non-resident lead gets the recorded event only, once.

// executionTrouble classifies why an execution needs the lead's attention, or ""
// when it is healthy.
//
// "no_turn" and "stalled" share one idle threshold but are reported apart because
// they mean different things to whoever reads the wake-up: never-started usually
// points at a bad dispatch (wrong template, unreachable workdir), while
// started-then-silent points at the work itself hanging.
//
// Both are timestamp-based on purpose. Asking the execution session for a live
// snapshot would require it to be resident, and a hung worker is exactly the case
// where assuming residency is wrong.
func executionTrouble(ex taskboard.Execution, now time.Time, threshold time.Duration) (reason, detail string) {
	switch strings.TrimSpace(ex.Status) {
	case taskboard.ExecutionFailed:
		detail = firstNonBlankString(ex.LastError, ex.ErrorType, "执行失败")
		return "failed", detail
	case taskboard.ExecutionRunning:
		lastActivity := ex.UpdatedAt
		if lastActivity.IsZero() {
			lastActivity = ex.StartedAt
		}
		if lastActivity.IsZero() || now.Sub(lastActivity) <= threshold {
			return "", ""
		}
		idle := now.Sub(lastActivity).Round(time.Minute)
		if ex.UpdatedAt.IsZero() && strings.TrimSpace(ex.LastTool) == "" && strings.TrimSpace(ex.Stage) == "" {
			// Never observed doing anything: most often a dispatch that opened a
			// session and never got a turn going.
			return "no_turn", fmt.Sprintf("已开始 %s 仍无任何执行进展", idle)
		}
		stage := strings.TrimSpace(ex.Stage)
		if stage == "" {
			stage = "执行中"
		}
		return "stalled", fmt.Sprintf("已 %s 无进展（%s）", idle, stage)
	}
	return "", ""
}

// firstNonBlankString returns the first trimmed non-empty value.
func firstNonBlankString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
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

// wakeLeadOnExecutionTrouble decides whether this delegated card needs the lead
// woken, and wakes it at most once per trouble.
//
// Deduplication rides RecordEventIfNew with a key naming the execution and the
// reason: the sweep runs every minute, so without it a hanging worker would wake
// the lead once a minute forever. A new execution (or a change of reason) is a new
// key, which is why a retried run can still report.
func (s *Service) wakeLeadOnExecutionTrouble(
	ctx context.Context,
	store *workcontext.Store,
	scope workcontext.Scope,
	link workcontext.OpenDelegation,
	card taskboard.Card,
	now time.Time,
) {
	ex, ok := latestExecution(card)
	if !ok {
		return
	}
	reason, detail := executionTrouble(ex, now, reconcileStallThreshold)
	if reason == "" {
		return
	}
	dedup := "leadwake:" + card.ID + ":" + ex.ID + ":" + reason
	body := fmt.Sprintf("%s · %s：%s", card.Title, troubleLabel(reason), detail)
	isNew, err := store.RecordEventIfNew(ctx, scope, link.ContextID, "execution_"+reason, body,
		"taskboard://"+card.ID, dedup)
	if err != nil || !isNew {
		// Not new means the lead was already told about THIS trouble; recording
		// again would also double the unread badge, which is why the event write is
		// the dedup gate rather than a second table.
		return
	}
	leadID := s.leadSessionFor(ctx, store, scope, link.ContextID)
	if leadID == "" {
		// No lead conversation linked: the stream still shows the event, which is
		// all there is to notify. Not an error — a desktop can exist without a
		// conversation until someone opens one.
		logger.Warnf("lead wake: stream %s has no lead conversation; recorded event only", link.ContextID)
		return
	}
	if _, err := s.requireSession(leadID); err != nil {
		// Only a resident session can take a turn. The event is already recorded, so
		// the badge is honest; failing the sweep here would be noise.
		logger.Infof("lead wake: lead %s not resident; recorded event only (%s)", leadID, body)
		return
	}
	envelope := message.NewRuntimeEnvelope(message.SourceBackground, leadID, "work_context", wakePrompt(card, reason, detail), s.now(), map[string]string{
		"work_context_id": link.ContextID,
		"taskboard_card":  card.ID,
		"execution_id":    ex.ID,
		"wake_reason":     reason,
	})
	if _, err := s.SubmitAsync(ctx, leadID, envelope); err != nil {
		logger.Warnf("lead wake: submit to %s failed: %v", leadID, err)
	}
}

// troubleLabel renders the reason for the wake-up body (the event title the
// desktop list shows).
func troubleLabel(reason string) string {
	switch reason {
	case "failed":
		return "执行失败"
	case "no_turn":
		return "未产生执行"
	default:
		return "长时间无进展"
	}
}

// wakePrompt is what the lead actually reads. Kept short and decision-shaped: the
// lead should look at the card, summarise what is wrong, and either recover it or
// hand the decision to the user — not re-read the worker's transcript.
func wakePrompt(card taskboard.Card, reason, detail string) string {
	var b strings.Builder
	b.WriteString("[工作桌面] 你委派的任务需要你的注意。\n")
	b.WriteString("卡片: " + card.ID + " · " + card.Title + "\n")
	b.WriteString("状态: " + card.Status + " · " + troubleLabel(reason) + "\n")
	if detail != "" {
		b.WriteString("详情: " + detail + "\n")
	}
	b.WriteString("\n下一步（选一个，不要自行验收）：\n")
	b.WriteString("- 用 taskboard action=get 读卡片（含评论与验收清单），判断是重试、改派还是放弃\n")
	b.WriteString("- 需要重跑就用 taskboard action=retry；需要补指令就用 action=comment_add 后在 dispatch\n")
	b.WriteString("- 需要人决定就写进 checkpoint 的 blockers，并在回复里说明选项\n")
	b.WriteString("验收（done）仍然只能由人完成。\n")
	return b.String()
}

// latestExecution returns the most recent execution of a card.
//
// The LAST one is the current attempt: earlier entries are history, and reporting
// an old failure after a successful retry would wake the lead about a run that no
// longer exists.
func latestExecution(card taskboard.Card) (taskboard.Execution, bool) {
	if len(card.Executions) == 0 {
		return taskboard.Execution{}, false
	}
	return card.Executions[len(card.Executions)-1], true
}
