package taskboardtelemetry

import (
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

func reviewCard(status string, exec taskboard.Execution) taskboard.Card {
	return taskboard.Card{
		ID:         "t-test-1",
		Title:      "测试卡",
		Status:     status,
		Executions: []taskboard.Execution{exec},
	}
}

// The whole point of the change: a completed run must wake the lead, because
// otherwise the delegation loop only closes on failure.
func TestReviewReadyAcceptsFreshCompletedRun(t *testing.T) {
	now := time.Date(2026, 12, 3, 20, 0, 0, 0, time.Local)
	ended := now.Add(-2 * time.Minute)
	card := reviewCard(taskboard.StatusInReview, taskboard.Execution{
		ID:        "exec-1",
		Status:    taskboard.ExecutionCompleted,
		StartedAt: ended.Add(-10 * time.Minute),
		EndedAt:   ended,
	})

	detail, ok := ReviewReady(card, now, 30*time.Minute)
	if !ok {
		t.Fatal("a card completed 2 minutes ago must be review-ready")
	}
	if !strings.Contains(detail, "等待验收") {
		t.Fatalf("detail should say it awaits review, got %q", detail)
	}
}

// Without the window, the first sweep after an upgrade would wake the lead once
// per historical in_review card.
func TestReviewReadyRejectsStaleCompletedRun(t *testing.T) {
	now := time.Date(2026, 12, 3, 20, 0, 0, 0, time.Local)
	ended := now.Add(-6 * time.Hour)
	card := reviewCard(taskboard.StatusInReview, taskboard.Execution{
		ID:        "exec-old",
		Status:    taskboard.ExecutionCompleted,
		StartedAt: ended.Add(-5 * time.Minute),
		EndedAt:   ended,
	})

	if _, ok := ReviewReady(card, now, 30*time.Minute); ok {
		t.Fatal("a card completed 6 hours ago must not raise a fresh wake")
	}
}

func TestReviewReadyRequiresInReviewStatus(t *testing.T) {
	now := time.Date(2026, 12, 3, 20, 0, 0, 0, time.Local)
	exec := taskboard.Execution{
		ID:        "exec-1",
		Status:    taskboard.ExecutionCompleted,
		StartedAt: now.Add(-10 * time.Minute),
		EndedAt:   now.Add(-time.Minute),
	}
	for _, status := range []string{taskboard.StatusTodo, taskboard.StatusInProgress, taskboard.StatusDone} {
		card := reviewCard(status, exec)
		if _, ok := ReviewReady(card, now, 30*time.Minute); ok {
			t.Fatalf("status %q must not be review-ready", status)
		}
	}
}

// A failed run is reported by ExecutionTrouble as "failed"; it must not also be
// classified as review-ready, or the lead would get two wakes for one event.
func TestReviewReadyIgnoresNonCompletedExecution(t *testing.T) {
	now := time.Date(2026, 12, 3, 20, 0, 0, 0, time.Local)
	for _, status := range []string{taskboard.ExecutionFailed, taskboard.ExecutionRunning} {
		card := reviewCard(taskboard.StatusInReview, taskboard.Execution{
			ID:        "exec-1",
			Status:    status,
			StartedAt: now.Add(-10 * time.Minute),
			EndedAt:   now.Add(-time.Minute),
		})
		if _, ok := ReviewReady(card, now, 30*time.Minute); ok {
			t.Fatalf("execution status %q must not be review-ready", status)
		}
	}
}

// EndedAt can be absent on older records; UpdatedAt is the fallback.
func TestReviewReadyFallsBackToUpdatedAt(t *testing.T) {
	now := time.Date(2026, 12, 3, 20, 0, 0, 0, time.Local)
	card := reviewCard(taskboard.StatusInReview, taskboard.Execution{
		ID:        "exec-1",
		Status:    taskboard.ExecutionCompleted,
		StartedAt: now.Add(-10 * time.Minute),
		UpdatedAt: now.Add(-time.Minute),
	})
	if _, ok := ReviewReady(card, now, 30*time.Minute); !ok {
		t.Fatal("missing EndedAt should fall back to UpdatedAt")
	}
}

// No execution at all means nothing finished, so nothing to report.
func TestReviewReadyRejectsCardWithoutExecution(t *testing.T) {
	now := time.Date(2026, 12, 3, 20, 0, 0, 0, time.Local)
	card := taskboard.Card{ID: "t-1", Status: taskboard.StatusInReview}
	if _, ok := ReviewReady(card, now, 30*time.Minute); ok {
		t.Fatal("card without executions must not be review-ready")
	}
}

// The completion wake is deliberately shorter than the failure wake: there is
// nothing to diagnose, only a result to read.
func TestWakePromptForReviewIsConcise(t *testing.T) {
	card := taskboard.Card{ID: "t-1", Title: "测试卡", Status: taskboard.StatusInReview}
	review := WakePrompt(card, "review_ready", "执行已完成（用时 5m0s），等待验收")
	failure := WakePrompt(card, "failed", "boom")

	if !strings.Contains(review, "等待人工验收") {
		t.Fatalf("review prompt should state it awaits human acceptance, got %q", review)
	}
	if strings.Contains(review, "执行失败") {
		t.Fatalf("review prompt must not carry failure wording, got %q", review)
	}
	if len(review) >= len(failure) {
		t.Fatalf("review prompt should be shorter than failure prompt: %d >= %d", len(review), len(failure))
	}
}

func TestTroubleLabelCoversReviewReady(t *testing.T) {
	if got := TroubleLabel("review_ready"); got != "已完成待验收" {
		t.Fatalf("unexpected label: %q", got)
	}
}
