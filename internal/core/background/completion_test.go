package background

import (
	"os/exec"
	"sync"
	"testing"
	"time"
)

// One Manager serves every conversation in the process. An unfiltered peek
// handed a session another session's task output, so the model reasoned about
// work it never started — exactly what happened while validating this change.
func TestPeekNotificationsForSessionFiltersByOwner(t *testing.T) {
	manager := NewManager()

	first, err := manager.StartWithOptions("task-a", exec.Command("sh", "-c", "printf aaa"), 0,
		OutputOptions{SessionID: "session-one"})
	if err != nil {
		t.Fatalf("start first: %v", err)
	}
	second, err := manager.StartWithOptions("task-b", exec.Command("sh", "-c", "printf bbb"), 0,
		OutputOptions{SessionID: "session-two"})
	if err != nil {
		t.Fatalf("start second: %v", err)
	}
	<-first.Done
	<-second.Done

	mine := manager.PeekNotificationsForSession("session-one")
	if len(mine) != 1 || mine[0].TaskID != "task-a" {
		t.Fatalf("session-one should see only its own task, got %+v", mine)
	}
	if mine[0].SessionID != "session-one" {
		t.Fatalf("notification should carry its owner, got %q", mine[0].SessionID)
	}

	theirs := manager.PeekNotificationsForSession("session-two")
	if len(theirs) != 1 || theirs[0].TaskID != "task-b" {
		t.Fatalf("session-two should see only its own task, got %+v", theirs)
	}

	// The unfiltered form stays available for process-wide callers.
	if all := manager.PeekNotifications(); len(all) != 2 {
		t.Fatalf("unfiltered peek should see both, got %d", len(all))
	}
	if none := manager.PeekNotificationsForSession("session-three"); len(none) != 0 {
		t.Fatalf("a session with no tasks should see nothing, got %+v", none)
	}
}

// The completion callback is what lets a finished task reach an owner that
// already ended its turn. Before it existed, a completion only surfaced on the
// next unrelated turn.
func TestCompletionHandlerFiresOnceWithTerminalState(t *testing.T) {
	manager := NewManager()

	var mu sync.Mutex
	var got []Notification
	done := make(chan struct{})
	manager.SetCompletionHandler(func(n Notification) {
		mu.Lock()
		got = append(got, n)
		first := len(got) == 1
		mu.Unlock()
		if first {
			close(done)
		}
	})

	task, err := manager.StartWithOptions("task-hook", exec.Command("sh", "-c", "printf hello"), 0,
		OutputOptions{SessionID: "session-hook"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	<-task.Done

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("completion handler was not called")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("handler should fire exactly once, got %d", len(got))
	}
	if got[0].TaskID != "task-hook" || got[0].SessionID != "session-hook" {
		t.Fatalf("unexpected notification: %+v", got[0])
	}
	if got[0].Status != string(StatusCompleted) {
		t.Fatalf("expected completed status, got %q", got[0].Status)
	}
	if got[0].Result != "hello" {
		t.Fatalf("expected task output in the notification, got %q", got[0].Result)
	}
}

// A failed task must announce too: silence on error is the case a caller most
// needs to hear about.
func TestCompletionHandlerReportsFailureStatus(t *testing.T) {
	manager := NewManager()

	done := make(chan Notification, 1)
	manager.SetCompletionHandler(func(n Notification) { done <- n })

	task, err := manager.StartWithOptions("task-fail", exec.Command("sh", "-c", "exit 3"), 0,
		OutputOptions{SessionID: "session-fail"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	<-task.Done

	select {
	case n := <-done:
		if n.Status != string(StatusError) {
			t.Fatalf("expected error status, got %q", n.Status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("failure was never announced")
	}
}
