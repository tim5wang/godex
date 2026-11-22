package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/tim5wang/godex/react"
)

func calculator() (react.Caller, react.Options) {
	caller := react.CallerFunc(func(_ context.Context, req react.Request) (react.Response, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == react.RoleTool {
			return react.Response{Blocks: []react.Block{{Text: last.Blocks[0].Result.Output}}}, nil
		}
		return react.Response{Blocks: []react.Block{{Call: &react.ToolCall{
			ID: "calculate-1", Name: "multiply", Arguments: json.RawMessage(`{"a":2,"b":3}`),
		}}}}, nil
	})
	options := react.Options{MaxSteps: 3, Tools: []react.Tool{{
		Spec: react.ToolSpec{Name: "multiply", Description: "Multiply two integers",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"integer"},"b":{"type":"integer"}},"required":["a","b"]}`)},
		Run: func(_ context.Context, raw json.RawMessage) (string, error) {
			var args struct{ A, B int }
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", err
			}
			return strconv.Itoa(args.A * args.B), nil
		},
	}}}
	return caller, options
}

func main() {
	caller, options := calculator()
	result, err := react.Run(context.Background(), caller, options, react.Turn{Input: "Multiply two by three."})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(result.Reply)
}
