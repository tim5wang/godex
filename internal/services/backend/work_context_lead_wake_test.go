package backend

import (
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

// The wake-up classifier decides WHEN the lead is interrupted. Getting it wrong in
// either direction is a real failure: too eager and the lead becomes a poller that
// burns its context on ordinary progress; too lax and a dead worker stays silent,
// which is the bug this exists to fix.

func wakeTestNow() time.Time {
	return time.Date(2026, 11, 18, 2, 0, 0, 0, time.UTC)
}

// TestExecutionTroubleQuietWhileHealthy pins the "do not interrupt for progress"
// rule. A run that updated recently, or one that already finished, must classify
// as "" so the sweep records nothing and wakes nobody.
func TestExecutionTroubleQuietWhileHealthy(t *testing.T) {
	now := wakeTestNow()
	cases := map[string]taskboard.Execution{
		"recently updated": {Status: taskboard.ExecutionRunning, StartedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Minute)},
		"completed":        {Status: taskboard.ExecutionCompleted, StartedAt: now.Add(-3 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)},
		"staged but fresh": {Status: taskboard.ExecutionRunning, StartedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute), Stage: "editing"},
	}
	for name, ex := range cases {
		if reason, detail := executionTrouble(ex, now, 30*time.Minute, false); reason != "" {
			t.Errorf("%s: classified as %q/%q, want silence", name, reason, detail)
		}
	}
}

// TestExecutionTroubleReportsFailureCoversthedetailIsCarried is the case that matters
// most: a failed run must surface the error text, or the lead has to re-derive it.
func TestExecutionTroubleReportsFailure(t *testing.T) {
	now := wakeTestNow()
	ex := taskboard.Execution{
		Status:    taskboard.ExecutionFailed,
		StartedAt: now.Add(-10 * time.Minute),
		LastError: "exit status 1: go test ./...",
	}
	reason, detail := executionTrouble(ex, now, 30*time.Minute, false)
	if reason != "failed" {
		t.Fatalf("reason = %q, want failed", reason)
	}
	if detail != "exit status 1: go test ./..." {
		t.Fatalf("detail = %q, want the recorded error", detail)
	}
}

// TestExecutionTroubleFallsBackWhenFailureHasNoMessage: an execution can fail with
// only an error TYPE (a crashed process reports no string). The wake-up must still
// say something actionable rather than an empty line.
func TestExecutionTroubleFallsBackWhenFailureHasNoMessage(t *testing.T) {
	now := wakeTestNow()
	ex := taskboard.Execution{Status: taskboard.ExecutionFailed, StartedAt: now.Add(-time.Minute), ErrorType: "process_exit"}
	if reason, detail := executionTrouble(ex, now, 30*time.Minute, false); reason != "failed" || detail == "" {
		t.Fatalf("got %q/%q, want a non-empty detail", reason, detail)
	}
}

// TestExecutionTroubleSeparatesNeverStartedFromHung keeps the two idle shapes apart:
// they point at different causes (bad dispatch vs the work itself hanging), so
// collapsing them would send the lead looking in the wrong place.
func TestExecutionTroubleSeparatesNeverStartedFromHung(t *testing.T) {
	now := wakeTestNow()
	hung := taskboard.Execution{
		Status: taskboard.ExecutionRunning, StartedAt: now.Add(-time.Hour),
		UpdatedAt: now.Add(-45 * time.Minute), Stage: "tool_call", LastTool: "bash",
	}
	if reason, _ := executionTrouble(hung, now, 30*time.Minute, false); reason != "stalled" {
		t.Fatalf("hung run classified as %q, want stalled", reason)
	}
	never := taskboard.Execution{Status: taskboard.ExecutionRunning, StartedAt: now.Add(-time.Hour)}
	if reason, _ := executionTrouble(never, now, 30*time.Minute, false); reason != "no_turn" {
		t.Fatalf("never-started run classified as %q, want no_turn", reason)
	}
}

// TestExecutionTroubleRespectsThreshold keeps the boundary honest: just under the
// threshold is quiet, just over is not. Without this the sweep's cadence could turn
// a 1-minute slip into a wake-up.
func TestExecutionTroubleRespectsThreshold(t *testing.T) {
	now := wakeTestNow()
	threshold := 30 * time.Minute
	almost := taskboard.Execution{Status: taskboard.ExecutionRunning, StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-threshold + time.Minute)}
	if reason, _ := executionTrouble(almost, now, threshold, false); reason != "" {
		t.Fatalf("just under the threshold classified as %q, want silence", reason)
	}
	past := taskboard.Execution{Status: taskboard.ExecutionRunning, StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-threshold - time.Minute)}
	if reason, _ := executionTrouble(past, now, threshold, false); reason == "" {
		t.Fatal("just over the threshold stayed silent")
	}
}

// TestExecutionTroubleStaysQuietWhileTheSessionIsLive is the regression guard for
// the false "stalled" reports: a run whose card has not been touched for an hour
// but whose session still has a turn running is working, not hung. Before this,
// every long implementation phase woke the lead once per threshold, and six of
// those wakes in this project were false alarms.
func TestExecutionTroubleStaysQuietWhileTheSessionIsLive(t *testing.T) {
	now := wakeTestNow()
	stale := taskboard.Execution{
		Status: taskboard.ExecutionRunning, StartedAt: now.Add(-2 * time.Hour),
		UpdatedAt: now.Add(-90 * time.Minute), Stage: "tool_call", LastTool: "bash",
	}
	if reason, detail := executionTrouble(stale, now, 30*time.Minute, true); reason != "" {
		t.Fatalf("live session classified as %q/%q, want silence", reason, detail)
	}
	// Same record, session gone quiet: now it IS stalled. Liveness is the only
	// difference, which is exactly what this pair is asserting.
	if reason, _ := executionTrouble(stale, now, 30*time.Minute, false); reason != "stalled" {
		t.Fatalf("dead session classified as %q, want stalled", reason)
	}
}

// TestExecutionTroubleLivenessDoesNotMaskFailure: a failed run stays failed even if
// the session happens to be busy with something else. Only RUNNING is excused by
// liveness; a failure is a recorded fact, not an absence of activity.
func TestExecutionTroubleLivenessDoesNotMaskFailure(t *testing.T) {
	now := wakeTestNow()
	ex := taskboard.Execution{
		Status:    taskboard.ExecutionFailed,
		StartedAt: now.Add(-time.Hour),
		LastError: "exit status 1",
	}
	if reason, _ := executionTrouble(ex, now, 30*time.Minute, true); reason != "failed" {
		t.Fatalf("failed run with a live session classified as %q, want failed", reason)
	}
}

// TestLatestExecutionUsesCurrentAttempt: reporting an OLD failure after a successful
// retry would wake the lead about a run that no longer exists.
func TestLatestExecutionUsesCurrentAttempt(t *testing.T) {
	card := taskboard.Card{Executions: []taskboard.Execution{
		{ID: "ex-1", Status: taskboard.ExecutionFailed, LastError: "old"},
		{ID: "ex-2", Status: taskboard.ExecutionRunning},
	}}
	ex, ok := latestExecution(card)
	if !ok || ex.ID != "ex-2" {
		t.Fatalf("latestExecution = %+v ok=%v, want ex-2", ex, ok)
	}
	if _, ok := latestExecution(taskboard.Card{}); ok {
		t.Fatal("a card with no executions reported one")
	}
}
