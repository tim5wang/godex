package background

import (
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// silentAfterStart produces one write and then stops writing, which is what the
// idle watchdog measures. A command that never writes at all is never reaped
// (LastWrite is zero), so the "went silent" case has to be built explicitly.
const silentAfterStart = `sh -c 'printf started; sleep 30'`

// An idle kill used to be recorded as StatusCanceled, which told the owner their
// job was cancelled when nobody had cancelled it. The distinction is the whole
// point of this change.
func TestIdleTimeoutRecordsTimedOutNotCanceled(t *testing.T) {
	manager := NewManager()
	task, err := manager.StartWithOptions("bg-idle", exec.Command("sh", "-c", silentAfterStart), 0,
		OutputOptions{IdleTimeout: time.Second})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	waitDone(t, task, 10*time.Second)

	stored, err := manager.Get(task.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if stored.Status != StatusTimedOut {
		t.Fatalf("idle kill should be %q, got %q", StatusTimedOut, stored.Status)
	}
	if stored.Status == StatusCanceled {
		t.Fatal("an idle kill must never be reported as canceled")
	}
	if stored.Error == nil || !strings.Contains(stored.Error.Error(), "idle timeout") {
		t.Fatalf("error should say it was an idle timeout, got %v", stored.Error)
	}
}

// A user cancel must keep reporting canceled: the new status must not swallow it.
func TestExplicitCancelStillRecordsCanceled(t *testing.T) {
	manager := NewManager()
	task, err := manager.StartWithOptions("bg-cancel", exec.Command("sh", "-c", silentAfterStart), 0,
		OutputOptions{IdleTimeout: time.Hour})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := manager.Cancel(task.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	waitDone(t, task, 10*time.Second)

	stored, _ := manager.Get(task.ID)
	if stored.Status != StatusCanceled {
		t.Fatalf("explicit cancel should stay %q, got %q", StatusCanceled, stored.Status)
	}
}

// The pre-termination notice is the point of the grace window: without it the
// wake only ever arrived after the process was already dead.
func TestIdleWarningFiresBeforeTheProcessIsKilled(t *testing.T) {
	manager := NewManager()

	var mu sync.Mutex
	var warnings []Notification
	warned := make(chan struct{})
	manager.SetIdleWarningHandler(func(n Notification) {
		mu.Lock()
		warnings = append(warnings, n)
		first := len(warnings) == 1
		mu.Unlock()
		if first {
			close(warned)
		}
	})

	task, err := manager.StartWithOptions("bg-warn", exec.Command("sh", "-c", silentAfterStart), 0, OutputOptions{
		SessionID:          "session-warn",
		IdleTimeout:        time.Second,
		IdleGrace:          3 * time.Second,
		IdleWarningEnabled: true,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	select {
	case <-warned:
	case <-time.After(10 * time.Second):
		t.Fatalf("idle warning never fired")
	}

	// The whole point: the task is still running when the notice arrives.
	if !manager.IsRunning(task.ID) {
		t.Fatal("task must still be running when the pending-termination notice is delivered")
	}
	if !manager.IdleWarningPending(task.ID) {
		t.Fatal("the pending warning should be visible until the grace window closes")
	}

	mu.Lock()
	got := warnings[0]
	mu.Unlock()
	if got.Status != string(StatusIdleWarning) {
		t.Fatalf("warning status = %q, want %q", got.Status, StatusIdleWarning)
	}
	if got.SessionID != "session-warn" || got.TaskID != "bg-warn" {
		t.Fatalf("warning should carry owner and task, got %+v", got)
	}
	if got.GraceSeconds != 3 || got.IdleTimeoutSeconds != 1 {
		t.Fatalf("warning should state window and grace, got %+v", got)
	}

	// No extension: the grace window must actually end the process.
	waitDone(t, task, 15*time.Second)
	stored, _ := manager.Get(task.ID)
	if stored.Status != StatusTimedOut {
		t.Fatalf("after grace expiry status = %q, want %q", stored.Status, StatusTimedOut)
	}
	if stored.Error == nil || !strings.Contains(stored.Error.Error(), "grace") {
		t.Fatalf("timeout error should mention the grace window, got %v", stored.Error)
	}

	mu.Lock()
	count := len(warnings)
	mu.Unlock()
	if count != 1 {
		t.Fatalf("a task must be warned exactly once, got %d notices", count)
	}

	// The terminal notification has to carry the watchdog facts, otherwise the
	// wake text cannot tell "a notice was offered" from "it was killed silently"
	// and would report a grace window that never happened.
	terminal := manager.PeekNotificationsForSession("session-warn")
	if len(terminal) != 1 {
		t.Fatalf("expected one terminal notification, got %+v", terminal)
	}
	if terminal[0].GraceSeconds != 3 {
		t.Fatalf("terminal notification should report the offered grace, got %d", terminal[0].GraceSeconds)
	}
	if terminal[0].IdleTimeoutSeconds != 1 {
		t.Fatalf("terminal notification should report the idle window, got %d", terminal[0].IdleTimeoutSeconds)
	}
}

// Extending is how a woken agent actually takes over instead of watching the
// process die.
func TestExtendIdleKeepsTaskRunningAfterWarning(t *testing.T) {
	manager := NewManager()
	warned := make(chan struct{}, 1)
	manager.SetIdleWarningHandler(func(n Notification) {
		select {
		case warned <- struct{}{}:
		default:
		}
	})

	task, err := manager.StartWithOptions("bg-extend", exec.Command("sh", "-c", silentAfterStart), 0, OutputOptions{
		IdleTimeout:        time.Second,
		IdleGrace:          2 * time.Second,
		IdleWarningEnabled: true,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	select {
	case <-warned:
	case <-time.After(10 * time.Second):
		t.Fatal("idle warning never fired")
	}

	extension, err := manager.ExtendIdle(task.ID, 30*time.Second)
	if err != nil {
		t.Fatalf("extend: %v", err)
	}
	if extension.IdleWindow != 30*time.Second {
		t.Fatalf("extension window = %s, want 30s", extension.IdleWindow)
	}
	if manager.IdleWarningPending(task.ID) {
		t.Fatal("extending should clear the pending-termination notice")
	}

	// Past the original grace deadline the task must still be alive, because the
	// extension replaced the deadline rather than just resetting a counter.
	time.Sleep(3 * time.Second)
	if !manager.IsRunning(task.ID) {
		stored, _ := manager.Get(task.ID)
		t.Fatalf("extended task was killed anyway (status %q)", stored.Status)
	}

	if err := manager.Cancel(task.ID); err != nil {
		t.Fatalf("cancel extended task: %v", err)
	}
	waitDone(t, task, 10*time.Second)
}

func TestExtendIdleRejectsUnarmedTask(t *testing.T) {
	manager := NewManager()
	task, err := manager.StartWithOptions("bg-no-idle", exec.Command("sh", "-c", silentAfterStart), 0, OutputOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() {
		_ = manager.Cancel(task.ID)
		<-task.Done
	}()

	if _, err := manager.ExtendIdle(task.ID, time.Minute); err == nil {
		t.Fatal("a task with no idle timeout has nothing to extend")
	}
	if _, err := manager.ExtendIdle("bg-missing", time.Minute); err == nil {
		t.Fatal("extending an unknown task should fail")
	}
}

// Default safety: with no grace and no warning configured, behavior is exactly
// what it was before this feature existed — kill on reaching the threshold,
// announce nothing beforehand.
func TestLegacyDefaultsWarnNobodyAndKillImmediately(t *testing.T) {
	manager := NewManager()
	called := make(chan struct{}, 1)
	manager.SetIdleWarningHandler(func(n Notification) {
		select {
		case called <- struct{}{}:
		default:
		}
	})

	start := time.Now()
	task, err := manager.StartWithOptions("bg-legacy", exec.Command("sh", "-c", silentAfterStart), 0,
		OutputOptions{IdleTimeout: time.Second})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	waitDone(t, task, 10*time.Second)

	select {
	case <-called:
		t.Fatal("no warning may be delivered when the grace window is not configured")
	default:
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("without a grace window the kill should be immediate, took %s", elapsed)
	}
}

// The status change itself is switchable, so an operator can go back to the old
// reporting without reverting the code.
func TestLegacyCanceledStatusRestoresOldReporting(t *testing.T) {
	manager := NewManager()
	manager.SetIdlePolicy(IdlePolicy{LegacyCanceledStatus: true})

	task, err := manager.StartWithOptions("bg-legacy-status", exec.Command("sh", "-c", silentAfterStart), 0,
		OutputOptions{IdleTimeout: time.Second})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	waitDone(t, task, 10*time.Second)

	stored, _ := manager.Get(task.ID)
	if stored.Status != StatusCanceled {
		t.Fatalf("legacy policy should report canceled, got %q", stored.Status)
	}
}

// A warning is not a completion: acknowledging it must not mark the task's
// eventual result as already delivered.
func TestPendingIdleWarningsAreSeparateFromTerminalNotifications(t *testing.T) {
	manager := NewManager()
	warned := make(chan struct{}, 1)
	manager.SetIdleWarningHandler(func(n Notification) {
		select {
		case warned <- struct{}{}:
		default:
		}
	})

	task, err := manager.StartWithOptions("bg-pending", exec.Command("sh", "-c", silentAfterStart), 0, OutputOptions{
		SessionID:          "session-pending",
		IdleTimeout:        time.Second,
		IdleGrace:          3 * time.Second,
		IdleWarningEnabled: true,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	select {
	case <-warned:
	case <-time.After(10 * time.Second):
		t.Fatal("idle warning never fired")
	}

	pending := manager.PendingIdleWarningsForSession("session-pending")
	if len(pending) != 1 || pending[0].TaskID != "bg-pending" {
		t.Fatalf("expected one pending warning for the owner, got %+v", pending)
	}
	if other := manager.PendingIdleWarningsForSession("session-other"); len(other) != 0 {
		t.Fatalf("another session must not see this warning, got %+v", other)
	}
	// A running task is not a completion notification.
	if notifs := manager.PeekNotificationsForSession("session-pending"); len(notifs) != 0 {
		t.Fatalf("a warned but running task must not appear as terminated, got %+v", notifs)
	}

	manager.AckIdleWarnings(pending)
	if again := manager.PendingIdleWarningsForSession("session-pending"); len(again) != 0 {
		t.Fatalf("acknowledged warning should not repeat, got %+v", again)
	}

	waitDone(t, task, 15*time.Second)
	final := manager.PeekNotificationsForSession("session-pending")
	if len(final) != 1 || final[0].Status != string(StatusTimedOut) {
		t.Fatalf("terminal notification must still be delivered after a warning, got %+v", final)
	}
}

func TestIsTerminalStatusTreatsTimedOutAsTerminal(t *testing.T) {
	for _, status := range []Status{StatusCompleted, StatusError, StatusCanceled, StatusTimedOut, StatusInterrupted} {
		if !IsTerminalStatus(string(status)) {
			t.Fatalf("%q should be terminal", status)
		}
	}
	for _, status := range []Status{StatusRunning, StatusIdleWarning} {
		if IsTerminalStatus(string(status)) {
			t.Fatalf("%q should not be terminal", status)
		}
	}
}

func waitDone(t *testing.T, task *Task, timeout time.Duration) {
	t.Helper()
	select {
	case <-task.Done:
	case <-time.After(timeout):
		task.Cancel()
		t.Fatalf("task %s did not finish within %s", task.ID, timeout)
	}
}

// The grace window must be bounded: it exists so an owner can react, not so a
// silent process can be kept alive forever by a typo in configuration.
func TestIdleGraceIsBounded(t *testing.T) {
	manager := NewManager()
	manager.SetIdlePolicy(IdlePolicy{Grace: 100 * time.Hour, WarningEnabled: true, LegacyCanceledStatus: false})

	policy := manager.IdlePolicy()
	if policy.Grace != maxIdleGrace {
		t.Fatalf("grace should be capped at %s, got %s", maxIdleGrace, policy.Grace)
	}
	if !policy.WarningEnabled {
		t.Fatal("warning should stay enabled when a positive grace remains")
	}

	// A notice without a window cannot be acted on, so it must be dropped rather
	// than delivered as noise.
	manager.SetIdlePolicy(IdlePolicy{Grace: 0, WarningEnabled: true})
	if got := manager.IdlePolicy(); got.WarningEnabled {
		t.Fatalf("warning should be disabled when there is no grace window: %+v", got)
	}
}

// An absurd idle window would arm a watchdog that never fires, so it is capped
// like the grace window.
func TestIdleWindowIsBounded(t *testing.T) {
	manager := NewManager()
	task, err := manager.StartWithOptions("bg-bounded", exec.Command("sh", "-c", silentAfterStart), 0,
		OutputOptions{IdleTimeout: 1000 * time.Hour})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() {
		_ = manager.Cancel(task.ID)
		<-task.Done
	}()
	if task.IdleTimeout != maxIdleWindow {
		t.Fatalf("idle window should be capped at %s, got %s", maxIdleWindow, task.IdleTimeout)
	}
}
