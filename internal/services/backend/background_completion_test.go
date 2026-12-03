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
