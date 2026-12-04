package backend

import (
	"context"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/services/commands"
)

// sideQueryCommandName is the slash command that starts a side question.
const sideQueryCommandName = "btw"

// handleSideQueryCommand runs /btw for one session.
//
// It is called BEFORE the session's command lock is taken (see ExecuteCommand):
// session.acquire blocks while a turn is running, so a /btw that reached it after
// the lock would wait for the main task exactly like a queued message, which is
// the one thing a side question must never do.
//
// Surface degradation follows the per-entrypoint table: a Web session gets an id
// and streams into the Inspector panel, every other entrypoint (TUI/CLI and the
// IM gateways) has no ephemeral channel, so it waits for the answer and returns
// one annotated reply that is never added to history.
func (s *Service) handleSideQueryCommand(ctx context.Context, session *sessionState, cmd commands.Command) (commands.Result, error) {
	question := strings.TrimSpace(strings.Join(cmd.Args, " "))
	if question == "" {
		return commands.Result{}, fmt.Errorf("usage: /btw <question>")
	}
	streamsToPanel := sessionStreamsSideQuery(session)
	opts := SideQueryOptions{
		Wait:   !streamsToPanel,
		Source: sideQuerySourceForChannel(session.locator.Channel),
	}
	result, err := s.SubmitSideQuery(ctx, session.id, question, opts)
	if err != nil {
		return commands.Result{}, err
	}
	if streamsToPanel {
		return commands.Result{
			Name:        cmd.Name,
			SideQueryID: result.SideQueryID,
			Output:      "Side question " + result.SideQueryID + " started; the answer streams into the side-question panel and is not added to history.",
		}, nil
	}
	// Annotated one-off reply for surfaces without an ephemeral overlay. The
	// prefix is what tells a channel user this text is not part of the
	// conversation the model will see next.
	if result.Status == SideQueryFailed {
		return commands.Result{
			Name:      cmd.Name,
			Output:    "[侧问] 失败：" + result.Error,
			Diagnostics: []string{result.Error},
		}, nil
	}
	return commands.Result{
		Name:        cmd.Name,
		SideQueryID: result.SideQueryID,
		Output:      "[侧问] " + strings.TrimSpace(result.Answer),
	}, nil
}

// sessionStreamsSideQuery reports whether this session's entrypoint can render a
// live side-question panel. Only the Web chat has one today; a channel session
// (feishu/weixin/gateway) and the local TUI/CLI entrypoint get the annotated
// reply instead.
func sessionStreamsSideQuery(session *sessionState) bool {
	if session == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(session.locator.Channel)) {
	case string(message.SourceWeb):
		return true
	default:
		return false
	}
}

// sideQuerySourceForChannel maps a session channel onto the envelope source the
// agent uses for prompt-section decisions, so a side question sees the same
// environment sections the same surface's main turn sees.
func sideQuerySourceForChannel(channel string) string {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case string(message.SourceWeb):
		return string(message.SourceWeb)
	case string(message.SourceFeishu):
		return string(message.SourceFeishu)
	case string(message.SourceWeixin):
		return string(message.SourceWeixin)
	case "":
		return string(message.SourceCLI)
	default:
		return string(message.SourceGateway)
	}
}
