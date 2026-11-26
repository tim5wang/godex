package taskboardtelemetry

import (
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

func TestObserveUsesLivePhaseAndLatestFailure(t *testing.T) {
	obs, live := Observe(Snapshot{
		Running:      true,
		ActiveTurnID: "turn-1",
		ActivePhase:  conversation.PhaseAwaitingTools,
		Turns: []TurnObservation{{
			ID:           "turn-1",
			Status:       "error",
			LastToolName: "bash",
			Error:        "permission denied",
		}},
	})
	if !live {
		t.Fatal("running turn must be live")
	}
	if obs.Stage != taskboard.StageToolCall {
		t.Fatalf("stage = %q, want %q", obs.Stage, taskboard.StageToolCall)
	}
	if obs.ErrorType != taskboard.ErrTypeTool || obs.LastTool != "bash" || obs.LastError != "permission denied" {
		t.Fatalf("unexpected failure observation: %+v", obs)
	}
}

func TestStalledTreatsRetryableTurnAsPaused(t *testing.T) {
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	if Stalled(now.Add(-2*time.Hour), now, 30*time.Minute, Snapshot{
		Turns: []TurnObservation{{ID: "turn-1", CanRetry: true, UpdatedAt: now.Add(-2 * time.Hour)}},
	}) {
		t.Fatal("retryable turn must not be marked stalled")
	}
	if !Stalled(now.Add(-2*time.Hour), now, 30*time.Minute, Snapshot{
		Turns: []TurnObservation{{ID: "turn-1", Status: "running", UpdatedAt: now.Add(-2 * time.Hour)}},
	}) {
		t.Fatal("non-live turn without retry must be stalled")
	}
}
