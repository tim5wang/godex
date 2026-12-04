package backend

import (
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/background"
)

// TestBackgroundTaskViewBoundsTheCommand pins the payload limits: a polled panel
// must not receive a heredoc-sized command line, and truncation must not split a
// multibyte character.
func TestBackgroundTaskViewBoundsTheCommand(t *testing.T) {
	long := strings.Repeat("命令", 500)
	task := &background.Task{
		ID:          "bg-long",
		Command:     long,
		Status:      background.StatusRunning,
		StartTime:   time.Now().Add(-90 * time.Second),
		IdleTimeout: 5 * time.Minute,
	}
	view := backgroundTaskView(task, time.Now(), background.IdleWarningState{})
	if len([]rune(view.Command)) > backgroundCommandSummaryRunes+1 {
		t.Fatalf("command summary = %d runes, want <= %d (+ellipsis)", len([]rune(view.Command)), backgroundCommandSummaryRunes)
	}
	if !strings.HasSuffix(view.Command, "…") {
		t.Fatalf("a truncated command must be marked as a summary: %q", view.Command[len(view.Command)-12:])
	}
	if !strings.ContainsRune(view.Command, '命') {
		t.Fatalf("truncation must keep whole runes: %q", view.Command)
	}
	if view.RunningSeconds < 89 || view.RunningSeconds > 92 {
		t.Fatalf("running_seconds = %d, want ~90", view.RunningSeconds)
	}
	if view.IdleTimeoutSeconds != 300 {
		t.Fatalf("idle_timeout_seconds = %d, want 300", view.IdleTimeoutSeconds)
	}
	// Nothing has written output, so there is no last-output time to report; the
	// panel then shows "no output yet" instead of an invented timestamp.
	if view.LastOutputAt != "" {
		t.Fatalf("last_output_at = %q, want empty for a capture-less task", view.LastOutputAt)
	}
}

// TestBackgroundTaskViewBoundsArgv: argv is bounded by count and by element
// length, so a pathological command line cannot turn one poll into a large
// response.
func TestBackgroundTaskViewBoundsArgv(t *testing.T) {
	argv := make([]string, backgroundArgvLimit+10)
	for i := range argv {
		argv[i] = "arg"
	}
	argv[0] = strings.Repeat("x", backgroundArgvElementRunes*3)
	view := backgroundTaskView(&background.Task{ID: "bg-argv", Argv: argv}, time.Now(), background.IdleWarningState{})
	if len(view.Argv) != backgroundArgvLimit {
		t.Fatalf("argv length = %d, want %d", len(view.Argv), backgroundArgvLimit)
	}
	if len(view.Argv[0]) > backgroundArgvElementRunes+len("…") {
		t.Fatalf("argv[0] = %d bytes, want <= %d", len(view.Argv[0]), backgroundArgvElementRunes)
	}
}

// TestBackgroundTaskViewReportsTheGraceWindow: a pending-termination notice is
// only actionable if the panel can say how long is left and whether the notice
// was delivered at all. Grace without warnings kills silently, so the two are
// reported separately rather than folded into "pending".
func TestBackgroundTaskViewReportsTheGraceWindow(t *testing.T) {
	deadline := time.Now().Add(4 * time.Minute)
	task := &background.Task{
		ID:          "bg-grace",
		Status:      background.StatusRunning,
		StartTime:   time.Now().Add(-10 * time.Minute),
		IdleTimeout: 2 * time.Minute,
		IdleGrace:   5 * time.Minute,
	}
	view := backgroundTaskView(task, time.Now(), background.IdleWarningState{
		Pending:        true,
		GraceEndsAt:    deadline,
		Grace:          5 * time.Minute,
		WarningEnabled: true,
	})
	if !view.IdleWarningPending || !view.IdleWarningEnabled {
		t.Fatalf("pending notice must report both flags: %+v", view)
	}
	if view.IdleGraceSeconds != 300 {
		t.Fatalf("idle_grace_seconds = %d, want 300", view.IdleGraceSeconds)
	}
	if view.IdleGraceEndsAt == "" {
		t.Fatal("a pending notice must carry its kill deadline")
	}
	// The countdown is only meaningful while a notice is pending. A grace window
	// configured but not running must not render as a live deadline.
	quiet := backgroundTaskView(task, time.Now(), background.IdleWarningState{Grace: 5 * time.Minute})
	if quiet.IdleWarningPending || quiet.IdleGraceEndsAt != "" {
		t.Fatalf("no pending notice must not invent a deadline: %+v", quiet)
	}
	if quiet.IdleGraceSeconds != 300 {
		t.Fatalf("configured grace is still reported before it runs: %d", quiet.IdleGraceSeconds)
	}
	// Silence with no grace at all is the legacy immediate kill: no window to show.
	legacy := backgroundTaskView(&background.Task{ID: "bg-legacy", Status: background.StatusRunning}, time.Now(), background.IdleWarningState{})
	if legacy.IdleGraceSeconds != 0 || legacy.IdleGraceEndsAt != "" {
		t.Fatalf("a task with no grace must report none: %+v", legacy)
	}
}
