// Package taskboardtelemetry derives Taskboard execution health from stable
// session records.
package taskboardtelemetry

import (
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

// TurnObservation is the stable subset of one session turn used to explain a
// Taskboard execution. It deliberately excludes backend session types.
type TurnObservation struct {
	ID             string
	Status         string
	CanRetry       bool
	LastToolName   string
	Error          string
	UpdatedAt      time.Time
	PendingRequest string
	DeliveryID     string
}

// Snapshot is the stable execution view consumed by Taskboard reconciliation.
type Snapshot struct {
	Running           bool
	ActiveTurnID      string
	ActiveTurnStarted time.Time
	ActivePhase       string
	PendingApprovalID string
	PendingApprovals  int
	Turns             []TurnObservation
}

// Observe projects a session into a stable Taskboard execution observation.
func Observe(snapshot Snapshot) (taskboard.ExecutionObservation, bool) {
	obs := taskboard.ExecutionObservation{}
	if strings.TrimSpace(snapshot.PendingApprovalID) != "" && snapshot.PendingApprovals > 0 {
		obs.Stage = taskboard.StageWaitingApproval
	}

	phase := strings.TrimSpace(snapshot.ActivePhase)
	switch phase {
	case conversation.PhaseModelRequest:
		if obs.Stage == "" {
			obs.Stage = taskboard.StageThinking
		}
	case conversation.PhaseAwaitingTools:
		if obs.Stage == "" {
			obs.Stage = taskboard.StageToolCall
		}
	case conversation.PhaseFinalResponse:
		if obs.Stage == "" {
			obs.Stage = taskboard.StageFinalResponse
		}
	case conversation.PhaseError:
		obs.Stage = taskboard.StageError
		obs.ErrorType = taskboard.ErrTypeProvider
	case conversation.PhaseInterrupted:
		obs.Stage = taskboard.StageInterrupted
		obs.ErrorType = taskboard.ErrTypeInterrupted
	}

	if len(snapshot.Turns) > 0 {
		last := snapshot.Turns[len(snapshot.Turns)-1]
		if strings.TrimSpace(last.LastToolName) != "" {
			obs.LastTool = strings.TrimSpace(last.LastToolName)
		}
		if strings.TrimSpace(last.Error) != "" {
			obs.LastError = strings.TrimSpace(last.Error)
		}
		status := strings.TrimSpace(last.Status)
		if status == "pending_approval" {
			obs.Stage = taskboard.StageWaitingApproval
		}
		if obs.ErrorType == "" && status == "error" {
			obs.ErrorType = classifyError(obs.LastTool)
			if obs.Stage == "" {
				obs.Stage = taskboard.StageError
			}
		}
		if obs.LastTool != "" && obs.ErrorType == "" && status == "error" {
			obs.ErrorType = taskboard.ErrTypeTool
		}
		if status == "canceled" {
			obs.ErrorType = taskboard.ErrTypeCancelled
			obs.Stage = taskboard.StageInterrupted
		}
	}

	live := snapshot.Running || strings.TrimSpace(snapshot.ActiveTurnID) != ""
	if !live && obs.Stage == "" {
		obs.Stage = taskboard.StageIdle
	}
	if obs.ErrorType == "" && obs.Stage == taskboard.StageError {
		obs.ErrorType = taskboard.ErrTypeUnknown
	}
	return obs, live
}

// Stalled reports a non-live execution whose persisted turn activity is older
// than the threshold. Retryable turns are intentionally paused, not stalled.
func Stalled(startedAt, now time.Time, threshold time.Duration, snapshot Snapshot) bool {
	if snapshot.Running || strings.TrimSpace(snapshot.ActiveTurnID) != "" {
		return false
	}
	if RetryableTurnID(snapshot.Turns) != "" {
		return false
	}
	last := LastTurnUpdatedAt(snapshot.Turns)
	if last.IsZero() {
		return now.Sub(startedAt) > threshold
	}
	return now.Sub(last) > threshold
}

// LastTurnUpdatedAt returns the most recent turn update, if any.
func LastTurnUpdatedAt(turns []TurnObservation) time.Time {
	var last time.Time
	for _, turn := range turns {
		if turn.UpdatedAt.After(last) {
			last = turn.UpdatedAt
		}
	}
	return last
}

// RetryableTurnID returns the latest turn that can be retried.
func RetryableTurnID(turns []TurnObservation) string {
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].CanRetry {
			return turns[i].ID
		}
	}
	return ""
}

// ObservationChanged reports whether a ledger write would change visible
// execution health. No-op passes are not duplicates worth writing.
func ObservationChanged(previous, next taskboard.ExecutionObservation) bool {
	return previous.Stage != next.Stage ||
		previous.ErrorType != next.ErrorType ||
		previous.LastTool != next.LastTool ||
		previous.LastError != next.LastError
}

func classifyError(lastTool string) string {
	if strings.TrimSpace(lastTool) != "" {
		return taskboard.ErrTypeTool
	}
	return taskboard.ErrTypeProvider
}
