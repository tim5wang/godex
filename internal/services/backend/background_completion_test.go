package backend

import (
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/background"
)

func TestBackgroundCompletionTextIsActionable(t *testing.T) {
	text := backgroundCompletionText(background.Notification{
		TaskID: "bg-123",
		Status: "completed",
		Result: "all 39 tests passed",
	})

	// The message must identify the task, its terminal state, and give enough
	// output to decide whether to read more — otherwise the wake spends a turn
	// saying nothing.
	for _, want := range []string{"bg-123", "completed", "all 39 tests passed"} {
		if !strings.Contains(text, want) {
			t.Fatalf("completion text missing %q: %q", want, text)
		}
	}
	// Full output stays reachable by id rather than being inlined.
	if !strings.Contains(text, "background action=check") {
		t.Fatalf("completion text should point at the full-output path: %q", text)
	}
}

func TestBackgroundCompletionTextCarriesError(t *testing.T) {
	text := backgroundCompletionText(background.Notification{
		TaskID: "bg-bad",
		Status: "error",
		Error:  "exit status 3",
	})
	if !strings.Contains(text, "exit status 3") {
		t.Fatalf("failure detail missing from completion text: %q", text)
	}
}

// newestTurnStatus is what separates "the agent finished and went idle" from
// "the user pressed stop": the latter must not be turned into a fresh turn,
// because re-running after an interruption spends a model request the user
// never asked for.
func TestNewestTurnStatusDistinguishesCancelFromCompletion(t *testing.T) {
	session := &sessionState{}
	if got := session.newestTurnStatus(); got != "" {
		t.Fatalf("session with no turns should report empty status, got %q", got)
	}

	now := time.Now()
	session.turns = []TurnRecord{
		{ID: "turn-1", Status: "completed", UpdatedAt: now},
		{ID: "turn-2", Status: "canceled", UpdatedAt: now},
	}
	if got := session.newestTurnStatus(); got != "canceled" {
		t.Fatalf("expected newest turn status, got %q", got)
	}

	session.turns = append(session.turns, TurnRecord{ID: "turn-3", Status: "completed", UpdatedAt: now})
	if got := session.newestTurnStatus(); got != "completed" {
		t.Fatalf("expected latest completed status, got %q", got)
	}
}

// A task with no owner cannot be routed to a conversation; the handler must
// ignore it rather than open a turn somewhere arbitrary.
func TestBackgroundCompletionIgnoresUnownedTask(t *testing.T) {
	cfg := newTestConfig(t)
	service := newTestService(cfg, &stubCaller{})
	// No panic and no turn: nothing to deliver.
	service.handleBackgroundCompletion(background.Notification{TaskID: "bg-orphan", Status: "completed"})
	service.handleBackgroundCompletion(background.Notification{SessionID: "session-x", Status: "completed"})
}

// An idle kill used to arrive as a plain "canceled", which read as if the user
// had cancelled it. The wake text has to say what actually ended the process,
// whether a grace window was offered, and that it is not a success.
func TestBackgroundCompletionTextDistinguishesIdleTimeout(t *testing.T) {
	text := backgroundCompletionText(background.Notification{
		TaskID:       "bg-silent",
		Status:       string(background.StatusTimedOut),
		Error:        "background task terminated: silent for 10m0s (idle timeout)",
		GraceSeconds: 60,
	})

	for _, want := range []string{
		"bg-silent",
		string(background.StatusTimedOut),
		"静默超时",
		"60 秒宽限期",
		"不是你取消的",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("timed-out text missing %q:\n%s", want, text)
		}
	}
	// It must not claim a cancel, and must not read as success.
	if strings.Contains(text, "状态: canceled") {
		t.Fatalf("a timeout must not be reported as canceled:\n%s", text)
	}
	if !strings.Contains(text, "不要把它当成成功") {
		t.Fatalf("a timeout must not read as success:\n%s", text)
	}
}

// Without a grace window the text must say so rather than imply a notice was
// sent that the user could have reacted to.
func TestBackgroundCompletionTextStatesWhenNoGraceWindowWasOffered(t *testing.T) {
	text := backgroundCompletionText(background.Notification{
		TaskID: "bg-silent-2",
		Status: string(background.StatusTimedOut),
	})
	if !strings.Contains(text, "未开启宽限期") {
		t.Fatalf("text should state that no grace window was offered:\n%s", text)
	}
}

// Completed tasks keep their original wording: only the timeout path reworded.
func TestBackgroundCompletionTextUnchangedForCompleted(t *testing.T) {
	text := backgroundCompletionText(background.Notification{TaskID: "bg-ok", Status: "completed", Result: "ok"})
	if !strings.Contains(text, "[后台任务完成]") {
		t.Fatalf("completed text should keep its original header:\n%s", text)
	}
	if strings.Contains(text, "静默超时") {
		t.Fatalf("completed text must not mention an idle timeout:\n%s", text)
	}
}

// The pending-termination notice has to be actionable: it is only useful if the
// reader can extend the window before it closes.
func TestBackgroundIdleWarningTextIsActionable(t *testing.T) {
	text := backgroundIdleWarningText(background.Notification{
		TaskID:             "bg-pending",
		Status:             string(background.StatusIdleWarning),
		GraceSeconds:       90,
		IdleTimeoutSeconds: 600,
	})
	for _, want := range []string{
		"bg-pending",
		"即将因静默超时被终止",
		"600 秒",
		"90 秒后",
		"background action=extend task_id=bg-pending",
		"timed_out",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("idle warning missing %q:\n%s", want, text)
		}
	}
}
