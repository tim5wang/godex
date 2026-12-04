package backend

import (
	"context"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/core/background"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/platform/logger"
)

// handleBackgroundCompletion delivers a finished background task to the
// conversation that started it.
//
// The gap this closes: before, a completion only became visible when some
// unrelated turn happened to build its context, so a session that ended its
// turn while a task was still running parked the result until the user typed
// something. The tool description promised nothing, and the model was expected
// to poll.
//
// Channel choice follows the owner's state rather than a fixed path:
//
//   - busy: do nothing. Every model request of a running turn rebuilds its
//     runtime context, so the notification is picked up there and extends the
//     work already in flight — several completions then cost one step, not one
//     turn each.
//   - idle: open a follow-up turn, which is the only way a finished task can
//     reach an owner with nothing running.
//   - cancelled/interrupted last turn: do not open a turn. Re-running after a
//     user hit stop would turn their interruption into a model request they
//     never asked for; the notification waits for the next real turn instead.
func (s *Service) handleBackgroundCompletion(notif background.Notification) {
	sessionID := strings.TrimSpace(notif.SessionID)
	if sessionID == "" || strings.TrimSpace(notif.TaskID) == "" {
		// A task with no owner cannot be routed. Nothing to do.
		return
	}
	session, err := s.requireSession(sessionID)
	if err != nil {
		return
	}

	session.mu.RLock()
	running := session.running
	session.mu.RUnlock()
	if running {
		// The in-flight turn picks this up on its next request.
		return
	}
	switch strings.TrimSpace(session.newestTurnStatus()) {
	case "canceled", "cancelled", "interrupted":
		return
	}

	text := backgroundCompletionText(notif)
	envelope := message.NewRuntimeEnvelope(message.SourceBackground, sessionID, "background", text, s.now(), map[string]string{
		"task_id":      notif.TaskID,
		"status":       notif.Status,
		"wake_reason":  "background_completed",
		"queue_mode":   string(QueueModeFollowUp),
		"display_text": fmt.Sprintf("后台任务 %s %s", notif.TaskID, notif.Status),
	})
	if _, err := s.SubmitAsync(context.Background(), sessionID, envelope, SubmitOptions{QueueMode: QueueModeFollowUp}); err != nil {
		logger.Warnf("background completion wake: session %s task %s: %v", sessionID, notif.TaskID, err)
	}
}

// handleBackgroundIdleWarning delivers the watchdog's "about to terminate"
// notice to the owning conversation.
//
// Why this is not the completion path: the process is still alive, so the point
// is not to report an outcome but to give the owner a chance to extend the
// window. It also cannot reuse handleBackgroundCompletion's guard — a session
// whose last turn ended canceled/interrupted must still learn about a pending
// kill, because that is a fact about a running process rather than an invitation
// to start a new turn. So the notice is always recorded on the session event
// stream (visible to the user and in the timeline), and a turn is only opened
// when the owner is simply idle and never stopped anything.
func (s *Service) handleBackgroundIdleWarning(notif background.Notification) {
	sessionID := strings.TrimSpace(notif.SessionID)
	if sessionID == "" || strings.TrimSpace(notif.TaskID) == "" {
		return
	}
	session, err := s.requireSession(sessionID)
	if err != nil {
		return
	}

	// Always make it visible, whatever the owner is doing. A busy turn picks it
	// up from the runtime context on its next request (see
	// PendingIdleWarningsForSession); this event is what an idle or stopped owner
	// sees without a new model request being spent.
	session.events.Emit(events.Event{
		SessionID: sessionID,
		Timestamp: s.now(),
		Type:      events.EventWarningRaised,
		Payload: events.NoticePayload{
			Message:      backgroundIdleWarningText(notif),
			Code:         string(background.StatusIdleWarning),
			RecoveryHint: fmt.Sprintf("background action=extend task_id=%s", notif.TaskID),
		},
	})
	_ = s.writeSessionTimeline(session)

	session.mu.RLock()
	running := session.running
	session.mu.RUnlock()
	if running {
		// The in-flight turn folds the notice into the request it is already making.
		return
	}
	switch strings.TrimSpace(session.newestTurnStatus()) {
	case "canceled", "cancelled", "interrupted":
		// The user stopped this turn deliberately. Do not turn their stop into a
		// model request; the timeline event above is the record, and the wake for
		// the eventual termination will wait for a real turn.
		return
	}

	text := backgroundIdleWarningText(notif)
	envelope := message.NewRuntimeEnvelope(message.SourceBackground, sessionID, "background", text, s.now(), map[string]string{
		"task_id":      notif.TaskID,
		"status":       notif.Status,
		"wake_reason":  "background_idle_warning",
		"queue_mode":   string(QueueModeFollowUp),
		"display_text": fmt.Sprintf("后台任务 %s 即将因静默超时被终止", notif.TaskID),
	})
	if _, err := s.SubmitAsync(context.Background(), sessionID, envelope, SubmitOptions{QueueMode: QueueModeFollowUp}); err != nil {
		logger.Warnf("background idle warning wake: session %s task %s: %v", sessionID, notif.TaskID, err)
	}
}

// backgroundCompletionText is deliberately short: the task id, the terminal
// status and enough output to decide whether to read more. The full output is
// still available through the background tool by task id.
//
// A silent-timeout kill is spelled out rather than reported as a plain failure:
// an owner read "canceled" and asked why their job was cancelled when nobody
// had cancelled it, so the text now says what actually ended it and whether a
// grace window was offered first.
func backgroundCompletionText(notif background.Notification) string {
	var builder strings.Builder
	timedOut := notif.Status == string(background.StatusTimedOut)
	if timedOut {
		builder.WriteString("[后台任务因静默超时终止] ")
	} else {
		builder.WriteString("[后台任务完成] ")
	}
	builder.WriteString(notif.TaskID)
	builder.WriteString(" 状态: ")
	builder.WriteString(notif.Status)
	if timedOut {
		builder.WriteString("\n这不是你取消的：进程长时间没有任何输出，被 idle 看门狗按静默超时规则终止。")
		builder.WriteString("如果任务本来就会长时间静默（加载模型、长推理不打日志），下次 action=run 时把 idle_timeout 设大，或在任务里定期打印一行进度。")
		if notif.GraceSeconds > 0 {
			builder.WriteString(fmt.Sprintf("\n本次曾先发出即将终止的提醒并留了 %d 秒宽限期；宽限期内没有收到延长，所以进程已终止。", notif.GraceSeconds))
		} else {
			builder.WriteString("\n本次未开启宽限期（到期直接终止）。")
		}
		builder.WriteString("\n不要把它当成成功，也不要当成你主动取消。")
	}
	if notif.Error != "" {
		builder.WriteString("\n错误: ")
		builder.WriteString(notif.Error)
	}
	if trimmed := strings.TrimSpace(notif.Result); trimmed != "" {
		builder.WriteString("\n输出摘要:\n")
		builder.WriteString(trimmed)
	}
	builder.WriteString("\n需要完整输出时用 background action=check task_id=")
	builder.WriteString(notif.TaskID)
	return builder.String()
}

// backgroundIdleWarningText is the pre-termination notice. It has to arrive
// while the process is still alive, so it is phrased as an offer: extend the
// window, or let the deadline pass.
func backgroundIdleWarningText(notif background.Notification) string {
	var builder strings.Builder
	builder.WriteString("[后台任务即将因静默超时被终止] ")
	builder.WriteString(notif.TaskID)
	builder.WriteString(" 状态: ")
	builder.WriteString(string(background.StatusRunning))
	builder.WriteString(fmt.Sprintf("\n进程仍在运行，但已经 %d 秒没有任何输出（idle_timeout）。", notif.IdleTimeoutSeconds))
	builder.WriteString(fmt.Sprintf("\n%d 秒后将被强制终止。宽限期内你可以：", notif.GraceSeconds))
	builder.WriteString("\n- 任务只是负载重、长推理不打日志：用 background action=extend task_id=")
	builder.WriteString(notif.TaskID)
	builder.WriteString(" 重置 idle 计时（可选 extend_seconds 指定新窗口），任务会继续运行；")
	builder.WriteString("\n- 它确实卡住了：什么都不用做，宽限期到期后会被终止，并以 timed_out 状态通知你。")
	return builder.String()
}

// newestTurnStatus reports the status of the most recent turn, so a wake can
// tell "the user stopped this" from "the agent finished and went idle".
func (s *sessionState) newestTurnStatus() string {
	if s == nil {
		return ""
	}
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	if len(s.turns) == 0 {
		return ""
	}
	return s.turns[len(s.turns)-1].Status
}
