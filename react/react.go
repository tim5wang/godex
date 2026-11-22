// Package react runs a provider-independent assistant/tool turn. Hosts supply
// their model, tool permissions, event handling, and snapshot storage.
package react

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/turnloop"
)

type Caller interface {
	Call(context.Context, Request) (Response, error)
}

type CallerFunc func(context.Context, Request) (Response, error)

func (f CallerFunc) Call(ctx context.Context, req Request) (Response, error) {
	return f(ctx, req)
}

type Request struct {
	Model        string
	Instructions string
	MaxTokens    int
	Messages     []Message
	Tools        []ToolSpec
}

type Response struct {
	Blocks []Block
}

type ToolSpec struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

type Tool struct {
	Spec ToolSpec
	Run  func(context.Context, json.RawMessage) (string, error)
}

type Event struct {
	Kind   string
	Step   int
	CallID string
	Tool   string
	Failed bool
}

type Options struct {
	Model        string
	Instructions string
	MaxTokens    int
	MaxSteps     int
	ToolTimeout  time.Duration
	Tools        []Tool
	// OnEvent runs synchronously in the turn. It may be nil.
	OnEvent func(Event)
}

type Turn struct {
	// Input starts a user turn. Leave it empty when resuming a snapshot.
	Input    string
	Snapshot *Snapshot
}

type Result struct {
	Reply    string
	Snapshot Snapshot
}

// Run performs a turn. On cancellation or an execution error it returns the
// latest complete message groups as a snapshot. A completed group includes
// all tool results, including failures and calls skipped by cancellation.
func Run(ctx context.Context, caller Caller, options Options, turn Turn) (Result, error) {
	if caller == nil {
		return Result{}, errors.New("react: caller is required")
	}
	tools, schema, err := prepareTools(options.Tools)
	if err != nil {
		return Result{}, err
	}
	history, err := startTranscript(turn)
	if err != nil {
		return Result{}, err
	}

	step := 0
	emit := func(event Event) {
		event.Step = step
		if options.OnEvent != nil {
			options.OnEvent(event)
		}
	}
	var pending protocol.Message
	maxSteps := options.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 8
	}
	model := modelCaller{caller: caller, history: &history}
	loop := turnloop.Runner{
		Caller: model,
		BuildRequest: func(ctx context.Context) (protocol.Request, error) {
			return turnloop.NewRequest(options.Model, options.MaxTokens, "", options.Instructions, history, schema), ctx.Err()
		},
		AppendAssistant: func(message protocol.Message) {
			if protocol.HasToolUse(message.Content) {
				pending = message
				return
			}
			history = append(history, message)
		},
		AppendToolResults: func(message protocol.Message) {
			history = append(history, pending, message)
			pending = protocol.Message{}
		},
		AppendRuntimeFeedback: func(message protocol.Message) {
			history = append(history, message)
		},
		ExecuteTool: func(ctx context.Context, name string, input map[string]any) (turnloop.ToolExecutionResult, error) {
			run, ok := tools[name]
			if !ok {
				return turnloop.ToolExecutionResult{}, fmt.Errorf("react: tool %q is not registered", name)
			}
			if err := ctx.Err(); err != nil {
				return turnloop.ToolExecutionResult{}, err
			}
			args, err := marshalObject(input)
			if err != nil {
				return turnloop.ToolExecutionResult{}, err
			}
			output, err := run(ctx, args)
			return turnloop.ToolExecutionResult{Output: output}, err
		},
		OnPhase: func(event turnloop.PhaseEvent) {
			if event.Phase == turnloop.PhaseModelRequest {
				step = event.Iteration
				emit(Event{Kind: "model_request"})
			}
		},
		OnToolStarted: func(block protocol.Block) {
			emit(Event{Kind: "tool_started", CallID: block.ID, Tool: block.Name})
		},
		OnToolFinished: func(tool turnloop.ExecutedTool) {
			emit(Event{Kind: "tool_finished", CallID: tool.ID, Tool: tool.Name, Failed: tool.Error != ""})
		},
		MaxTurns:            maxSteps,
		ToolTimeout:         options.ToolTimeout,
		MaxNoMutationRounds: -1,
	}
	outcome, runErr := loop.Run(ctx)
	result := Result{Snapshot: Snapshot{Version: snapshotVersion}}
	result.Snapshot.Messages, err = exportTranscript(history)
	if err != nil {
		return Result{}, errors.Join(runErr, err)
	}
	if outcome != nil {
		result.Reply = outcome.LastAssistantText
		result.Snapshot.Completed = outcome.Completed
	}
	switch {
	case runErr == nil:
		emit(Event{Kind: "completed"})
	case errors.Is(runErr, context.Canceled), errors.Is(runErr, context.DeadlineExceeded):
		emit(Event{Kind: "interrupted", Failed: true})
	default:
		emit(Event{Kind: "failed", Failed: true})
	}
	return result, runErr
}

type modelCaller struct {
	caller  Caller
	history *[]protocol.Message
}

func (m modelCaller) Call(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// The core's provider sanitizer rebuilds tool-result blocks. Preserve
	// failure markers from the portable transcript for embedded callers.
	failed := make(map[string]bool)
	calls := make(map[string]bool)
	for _, msg := range *m.history {
		for _, block := range msg.Content {
			switch block.Type {
			case protocol.BlockToolUse:
				calls[block.ID] = true
			case protocol.BlockToolResult:
				failed[block.ToolUseID] = block.IsError
			}
		}
	}
	history := make([]protocol.Message, len(req.Messages))
	for i, msg := range req.Messages {
		history[i] = protocol.NewMessage(msg.Role, msg.Content...)
		for j, block := range history[i].Content {
			if block.Type == protocol.BlockToolResult {
				history[i].Content[j].IsError = failed[block.ToolUseID]
			}
		}
	}
	messages, err := exportTranscript(history)
	if err != nil {
		return nil, err
	}
	tools := make([]ToolSpec, 0, len(req.Tools))
	for _, tool := range req.Tools {
		raw, err := marshalObject(tool.InputSchema)
		if err != nil {
			return nil, err
		}
		tools = append(tools, ToolSpec{Name: tool.Name, Description: tool.Description, InputSchema: raw})
	}
	resp, err := m.caller.Call(ctx, Request{Model: req.Model, Instructions: strings.TrimSpace(req.System + "\n\n" + req.RuntimeTail),
		MaxTokens: req.MaxTokens, Messages: messages, Tools: tools})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	blocks, err := importMessage(Message{Role: RoleAssistant, Blocks: resp.Blocks})
	if err != nil {
		return nil, err
	}
	for _, block := range blocks.Content {
		if block.Type == protocol.BlockToolUse {
			if calls[block.ID] {
				return nil, fmt.Errorf("react: repeated tool call ID %q", block.ID)
			}
			calls[block.ID] = true
		}
	}
	return &protocol.Response{Content: blocks.Content}, nil
}

func prepareTools(tools []Tool) (map[string]func(context.Context, json.RawMessage) (string, error), []protocol.ToolSchema, error) {
	executors := make(map[string]func(context.Context, json.RawMessage) (string, error), len(tools))
	schema := make([]protocol.ToolSchema, 0, len(tools))
	for _, tool := range tools {
		name := tool.Spec.Name
		if name == "" || strings.TrimSpace(name) != name || tool.Run == nil || executors[name] != nil {
			return nil, nil, fmt.Errorf("react: invalid or duplicate tool %q", name)
		}
		input, err := unmarshalObject(tool.Spec.InputSchema)
		if err != nil {
			return nil, nil, fmt.Errorf("react: schema for tool %q: %w", name, err)
		}
		executors[name] = tool.Run
		schema = append(schema, protocol.ToolSchema{Name: name, Description: tool.Spec.Description, InputSchema: input})
	}
	return executors, schema, nil
}
