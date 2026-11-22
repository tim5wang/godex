package conversation

import (
	"context"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/turnloop"
)

type Runner turnloop.Runner

func (r Runner) Run(ctx context.Context) (*Result, error) {
	loop := turnloop.Runner(r)
	loop.ClassifyProviderError = classifyProviderTurnError
	loop.IsContextOverflow = IsContextLengthError
	return loop.Run(ctx)
}

type (
	LoopGuardMode       = turnloop.LoopGuardMode
	ExecutedTool        = turnloop.ExecutedTool
	ToolExecutionResult = turnloop.ToolExecutionResult
	ToolStuckEvent      = turnloop.ToolStuckEvent
	ToolResultFilter    = turnloop.ToolResultFilter
	PreparedTool        = turnloop.PreparedTool
	ExecuteToolOptions  = turnloop.ExecuteToolOptions
	PhaseEvent          = turnloop.PhaseEvent
	InjectionDrain      = turnloop.InjectionDrain
	Result              = turnloop.Result
)

const (
	LoopGuardModeStrict   = turnloop.LoopGuardModeStrict
	LoopGuardModeBalanced = turnloop.LoopGuardModeBalanced
	LoopGuardModeWarn     = turnloop.LoopGuardModeWarn

	PhaseModelRequest     = turnloop.PhaseModelRequest
	PhaseAwaitingTools    = turnloop.PhaseAwaitingTools
	PhaseToolsCompleted   = turnloop.PhaseToolsCompleted
	PhaseFinalResponse    = turnloop.PhaseFinalResponse
	PhaseError            = turnloop.PhaseError
	PhaseInterrupted      = turnloop.PhaseInterrupted
	PhaseContextSanitized = turnloop.PhaseContextSanitized
	PhaseInjectionDrained = turnloop.PhaseInjectionDrained
	PhaseRecoveryAttempt  = turnloop.PhaseRecoveryAttempt
)

var (
	ErrMaxTurnsReached   = turnloop.ErrMaxTurnsReached
	ErrRepeatedToolCalls = turnloop.ErrRepeatedToolCalls
)

func NewRequest(model string, maxTokens int, reasoningEffort, system string, messages []protocol.Message, tools []protocol.ToolSchema) protocol.Request {
	return turnloop.NewRequest(model, maxTokens, reasoningEffort, system, messages, tools)
}

func NewRequestFromAPIMessages(model string, maxTokens int, reasoningEffort, system string, messages []protocol.APIMessage, tools []protocol.ToolSchema) protocol.Request {
	return turnloop.NewRequestFromAPIMessages(model, maxTokens, reasoningEffort, system, messages, tools)
}

func SanitizeMessagesForProvider(messages []protocol.APIMessage) []protocol.APIMessage {
	return turnloop.SanitizeMessagesForProvider(messages)
}

func ExecuteToolUses(ctx context.Context, blocks []protocol.Block, run func(context.Context, string, map[string]interface{}) (ToolExecutionResult, error),
	onStarted func(protocol.Block), onFinished func(ExecutedTool)) (protocol.Message, []ExecutedTool, error) {
	return turnloop.ExecuteToolUses(ctx, blocks, run, onStarted, onFinished)
}

func ExecuteToolUsesWithFilter(ctx context.Context, blocks []protocol.Block, run func(context.Context, string, map[string]interface{}) (ToolExecutionResult, error),
	onStarted func(protocol.Block), onFinished func(ExecutedTool), filter ToolResultFilter) (protocol.Message, []ExecutedTool, error) {
	return turnloop.ExecuteToolUsesWithFilter(ctx, blocks, run, onStarted, onFinished, filter)
}

func ExecuteToolUsesWithOptions(ctx context.Context, blocks []protocol.Block, run func(context.Context, string, map[string]interface{}) (ToolExecutionResult, error),
	onStarted func(protocol.Block), onFinished func(ExecutedTool), filter ToolResultFilter, options ExecuteToolOptions) (protocol.Message, []ExecutedTool, error) {
	return turnloop.ExecuteToolUsesWithOptions(ctx, blocks, run, onStarted, onFinished, filter, options)
}
