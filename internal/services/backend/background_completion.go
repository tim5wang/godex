package backend

import (
	"context"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/core/background"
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

// backgroundCompletionText is deliberately short: the task id, the terminal
// status and enough output to decide whether to read more. The full output is
// still available through the background tool by task id.
func backgroundCompletionText(notif background.Notification) string {
	var builder strings.Builder
	builder.WriteString("[后台任务完成] ")
	builder.WriteString(notif.TaskID)
	builder.WriteString(" 状态: ")
	builder.WriteString(notif.Status)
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
