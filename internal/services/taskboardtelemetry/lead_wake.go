package taskboardtelemetry

import (
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

// ExecutionTrouble classifies why an execution needs lead attention, or ""
// when it is healthy. Never-started dispatch and started-then-silent work are
// reported separately because they require different recovery decisions.
//
// live reports whether the execution's session still has a turn running. It
// exists because the card's UpdatedAt is NOT a liveness signal: an agent that
// is reading, editing and testing for half an hour does not touch the execution
// record, so judging progress by that field alone reports a busy worker as hung.
// The caller reads the session's in-memory running flag; when that cannot be
// determined it must pass false, which keeps the old (conservative) behaviour.
func ExecutionTrouble(execution taskboard.Execution, now time.Time, threshold time.Duration, live bool) (reason, detail string) {
	switch strings.TrimSpace(execution.Status) {
	case taskboard.ExecutionFailed:
		detail = FirstNonBlank(execution.LastError, execution.ErrorType, "执行失败")
		return "failed", detail
	case taskboard.ExecutionRunning:
		// A live turn makes progress by definition, however stale the card looks.
		if live {
			return "", ""
		}
		lastActivity := execution.UpdatedAt
		if lastActivity.IsZero() {
			lastActivity = execution.StartedAt
		}
		if lastActivity.IsZero() || now.Sub(lastActivity) <= threshold {
			return "", ""
		}
		idle := now.Sub(lastActivity).Round(time.Minute)
		if execution.UpdatedAt.IsZero() && strings.TrimSpace(execution.LastTool) == "" && strings.TrimSpace(execution.Stage) == "" {
			return "no_turn", fmt.Sprintf("已开始 %s 仍无任何执行进展", idle)
		}
		stage := strings.TrimSpace(execution.Stage)
		if stage == "" {
			stage = "执行中"
		}
		return "stalled", fmt.Sprintf("已 %s 无进展（%s）", idle, stage)
	default:
		return "", ""
	}
}

// ReviewReady reports whether a card is waiting on a human accept and the run
// that produced it finished recently enough to be worth waking the lead.
//
// The window is the whole reason this is not just a status check: the sweep
// walks every open delegation, so without a recency bound the first sweep after
// an upgrade would wake the lead once per historical in_review card.
func ReviewReady(card taskboard.Card, now time.Time, window time.Duration) (detail string, ok bool) {
	if card.Status != taskboard.StatusInReview {
		return "", false
	}
	execution, found := LatestExecution(card)
	if !found || execution.Status != taskboard.ExecutionCompleted {
		return "", false
	}
	ended := execution.EndedAt
	if ended.IsZero() {
		ended = execution.UpdatedAt
	}
	if ended.IsZero() || now.Sub(ended) > window {
		return "", false
	}
	detail = "执行已完成，等待验收"
	if !execution.StartedAt.IsZero() && ended.After(execution.StartedAt) {
		detail = fmt.Sprintf("执行已完成（用时 %s），等待验收", ended.Sub(execution.StartedAt).Round(time.Minute))
	}
	return detail, true
}

// FirstNonBlank returns the first trimmed non-empty value.
func FirstNonBlank(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// TroubleLabel renders the user-facing reason for an attention event.
func TroubleLabel(reason string) string {
	switch reason {
	case "failed":
		return "执行失败"
	case "no_turn":
		return "未产生执行"
	case "review_ready":
		return "已完成待验收"
	default:
		return "长时间无进展"
	}
}

// WakePrompt builds the short, decision-shaped lead message.
func WakePrompt(card taskboard.Card, reason, detail string) string {
	// A completed run needs a much smaller message than a broken one: there is
	// nothing to diagnose, only a result to read and report. Keeping the failure
	// copy out of this path is most of the noise reduction.
	if reason == "review_ready" {
		var done strings.Builder
		done.WriteString("[工作桌面] 委派卡已完成，等待人工验收。\n")
		done.WriteString("卡片: " + card.ID + " · " + card.Title + "\n")
		if detail != "" {
			done.WriteString("状态: " + detail + "\n")
		}
		done.WriteString("\n下一步: 读卡片结论与评论，向用户汇报做了什么、改动、自验结果与剩余风险。\n")
		done.WriteString("需要重跑用 action=retry，需要补指令用 action=comment_add 后再 dispatch。验收(done)只能由人完成。\n")
		return done.String()
	}
	var builder strings.Builder
	builder.WriteString("[工作桌面] 你委派的任务需要你的注意。\n")
	builder.WriteString("卡片: " + card.ID + " · " + card.Title + "\n")
	builder.WriteString("状态: " + card.Status + " · " + TroubleLabel(reason) + "\n")
	if detail != "" {
		builder.WriteString("详情: " + detail + "\n")
	}
	builder.WriteString("\n下一步（选一个，不要自行验收）：\n")
	builder.WriteString("- 用 taskboard action=get 读卡片（含评论与验收清单），判断是重试、改派还是放弃\n")
	builder.WriteString("- 需要重跑就用 taskboard action=retry；需要补指令就用 action=comment_add 后再 dispatch\n")
	builder.WriteString("- 需要人决定就写进 checkpoint 的 blockers，并在回复里说明选项\n")
	builder.WriteString("验收（done）仍然只能由人完成。\n")
	return builder.String()
}

// LatestExecution returns the current (last) attempt of a card.
func LatestExecution(card taskboard.Card) (taskboard.Execution, bool) {
	if len(card.Executions) == 0 {
		return taskboard.Execution{}, false
	}
	return card.Executions[len(card.Executions)-1], true
}
