package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// testTools is the fixed tool set the fake servers expose. "boom" always
// reports a tool-level error and "shot" returns a text plus an image block;
// together they cover the flattening the client must do.
func newTestServer(name string) *sdkmcp.Server {
	srv := sdkmcp.NewServer(&sdkmcp.Implementation{Name: name, Version: "1.0.0"}, nil)

	srv.AddTool(&sdkmcp.Tool{
		Name:        "echo",
		Title:       "Echo",
		Description: "echo the message back",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"message": map[string]any{"type": "string"}},
			"required":   []string{"message"},
		},
	}, func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		var args struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(req.Params.Arguments, &args)
		if args.Message == "screenshot" {
			// Mimics a computer-use server: a caption plus an image block. The
			// client must preserve both and keep base64 off the text path.
			return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{
				&sdkmcp.TextContent{Text: "captured"},
				&sdkmcp.ImageContent{MIMEType: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}},
			}}, nil
		}
		return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{
			&sdkmcp.TextContent{Text: "echo: " + args.Message},
		}}, nil
	})

	srv.AddTool(&sdkmcp.Tool{
		Name:        "boom",
		Description: "always errors",
		InputSchema: map[string]any{"type": "object"},
	}, func(context.Context, *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		return &sdkmcp.CallToolResult{
			IsError: true,
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "boom failed"}},
		}, nil
	})

	srv.AddTool(&sdkmcp.Tool{
		Name:        "structured",
		Description: "returns structured output",
		InputSchema: map[string]any{"type": "object"},
		OutputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"answer": map[string]any{"type": "number"}},
		},
	}, func(context.Context, *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		return &sdkmcp.CallToolResult{StructuredContent: map[string]any{"answer": 42}}, nil
	})

	srv.AddPrompt(&sdkmcp.Prompt{
		Name:        "review",
		Description: "review the code",
		Arguments:   []*sdkmcp.PromptArgument{{Name: "file", Required: true}},
	}, func(_ context.Context, req *sdkmcp.GetPromptRequest) (*sdkmcp.GetPromptResult, error) {
		return &sdkmcp.GetPromptResult{
			Description: "review the code",
			Messages: []*sdkmcp.PromptMessage{
				{Role: "user", Content: &sdkmcp.TextContent{Text: "Please review the code."}},
				{Role: "assistant", Content: &sdkmcp.TextContent{Text: "Here is my review."}},
			},
		}, nil
	})

	srv.AddResource(&sdkmcp.Resource{
		URI:      "file:///docs/readme.md",
		Name:     "readme.md",
		MIMEType: "text/markdown",
	}, func(_ context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return &sdkmcp.ReadResourceResult{Contents: []*sdkmcp.ResourceContents{{
			URI:      req.Params.URI,
			MIMEType: "text/markdown",
			Text:     "# project",
		}}}, nil
	})
	return srv
}

// fakeHTTPServer serves the test server over the Streamable HTTP transport
// using the SDK's own handler, so the client is exercised against a real
// implementation of the transport rather than a hand-rolled stub.
func fakeHTTPServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := newTestServer("fake-http")
	handler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return srv }, nil)
	httpSrv := httptest.NewServer(handler)
	t.Cleanup(httpSrv.Close)
	return httpSrv
}

// unreachableHTTPServer answers every request with an error status, exercising
// the client's failure path without relying on a closed port.
func unreachableHTTPServer(t *testing.T, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", status)
	}))
	t.Cleanup(srv.Close)
	return srv
}
