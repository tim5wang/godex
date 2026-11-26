package taskboardtelemetry

import "github.com/tim5wang/godex/internal/core/conversation"

// SessionPhase identifies the active ReAct phase exposed by a session snapshot.
func SessionPhase(phase string) string {
	return phase
}

// IsModelPhase groups phases that mean the model is working rather than a tool.
func IsModelPhase(phase string) bool {
	switch phase {
	case conversation.PhaseModelRequest, conversation.PhaseFinalResponse:
		return true
	default:
		return false
	}
}
