package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/tim5wang/godex/react"
)

func TestResumeFromCompletedToolGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	caller, options := calculator()
	run := options.Tools[0].Run
	executions := 0
	options.Tools[0].Run = func(ctx context.Context, input json.RawMessage) (string, error) {
		executions++
		return run(ctx, input)
	}
	var kinds []string
	options.OnEvent = func(event react.Event) {
		kinds = append(kinds, event.Kind)
		if event.Kind == "tool_finished" {
			cancel()
		}
	}
	stopped, err := react.Run(ctx, caller, options, react.Turn{Input: "Multiply two by three."})
	if !errors.Is(err, context.Canceled) || stopped.Snapshot.Completed || executions != 1 {
		t.Fatalf("canceled turn: %+v, %v, %d executions", stopped, err, executions)
	}
	if want := []string{"model_request", "tool_started", "tool_finished", "interrupted"}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("turn events %v, want %v", kinds, want)
	}
	data, err := json.Marshal(stopped.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var saved react.Snapshot
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	options.OnEvent = nil
	finished, err := react.Run(t.Context(), caller, options, react.Turn{Snapshot: &saved})
	if err != nil || finished.Reply != "6" || !finished.Snapshot.Completed || executions != 1 {
		t.Fatalf("resumed turn: %+v, %v, %d executions", finished, err, executions)
	}
}
