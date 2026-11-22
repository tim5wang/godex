package react_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/tim5wang/godex/react"
)

func TestSnapshotRejectsOrphanedToolCall(t *testing.T) {
	snapshot := react.Snapshot{Version: 1, Messages: []react.Message{
		{Role: react.RoleUser, Blocks: []react.Block{{Text: "calculate"}}},
		{Role: react.RoleAssistant, Blocks: []react.Block{{Call: &react.ToolCall{ID: "one", Name: "calculate"}}}},
	}}
	caller := react.CallerFunc(func(context.Context, react.Request) (react.Response, error) {
		t.Fatal("model called with an incomplete snapshot")
		return react.Response{}, nil
	})
	if _, err := react.Run(t.Context(), caller, react.Options{}, react.Turn{Snapshot: &snapshot}); err == nil {
		t.Fatal("accepted an orphaned tool call")
	}
}

func TestToolFailureAndJSONNumberReachCallerIntact(t *testing.T) {
	caller := react.CallerFunc(func(_ context.Context, req react.Request) (react.Response, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == react.RoleTool {
			result := last.Blocks[0].Result
			if result == nil || result.CallID != "one" || !result.Failed {
				t.Fatalf("lost tool failure: %+v", last)
			}
			return react.Response{Blocks: []react.Block{{Text: "Tool unavailable."}}}, nil
		}
		return react.Response{Blocks: []react.Block{{Call: &react.ToolCall{
			ID: "one", Name: "calculate", Arguments: json.RawMessage(`{"n":9007199254740993}`),
		}}}}, nil
	})
	options := react.Options{Tools: []react.Tool{{Spec: react.ToolSpec{Name: "calculate"},
		Run: func(_ context.Context, args json.RawMessage) (string, error) {
			if string(args) != `{"n":9007199254740993}` {
				return "", errors.New("argument lost precision")
			}
			return "", errors.New("deliberate failure")
		}}}}
	result, err := react.Run(t.Context(), caller, options, react.Turn{Input: "calculate"})
	if err != nil || !result.Snapshot.Completed || result.Reply == "" {
		t.Fatalf("recoverable tool error: %+v, %v", result, err)
	}
	actual := result.Snapshot.Messages[2].Blocks[0].Result
	if actual == nil || !actual.Failed || actual.Output == "" || !containsFailure(actual.Output) {
		t.Fatalf("wrong persisted tool result: %+v", actual)
	}
}

func containsFailure(text string) bool {
	var structured struct{ Error string }
	return json.Unmarshal([]byte(text), &structured) == nil && structured.Error == "deliberate failure"
}
