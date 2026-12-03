package mcp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestSDKStdioHelperServer is not a real test: when the test binary is
// re-executed with GODEX_MCP_HELPER=1 it serves the fake tool set over stdio
// using the SDK's own server, so the client's stdio transport is exercised
// against a real MCP peer instead of a hand-written stub.
func TestSDKStdioHelperServer(t *testing.T) {
	if os.Getenv("GODEX_MCP_HELPER") != "1" {
		return
	}
	mark := func(kind string) {
		logPath := os.Getenv("GODEX_MCP_HELPER_LOG")
		if logPath == "" {
			return
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		_, _ = f.WriteString(kind + "\n")
	}
	mark("start")
	// Serve until the client closes stdin.
	_ = newTestServer("fake-stdio").Run(context.Background(), &sdkmcp.StdioTransport{})
	mark("stop")
}

// stdioCommand returns the argv that re-executes this test binary as a stdio
// MCP server. It deliberately omits -test.v: the test framework's verbose
// progress lines go to stdout and would corrupt the newline-delimited JSON-RPC
// stream the transport reads.
func stdioCommand() (string, []string) {
	return os.Args[0], []string{"-test.run", "^TestSDKStdioHelperServer$"}
}

func writeStdioConfig(t *testing.T, workspace, logPath string) string {
	t.Helper()
	command, args := stdioCommand()
	env := map[string]string{"GODEX_MCP_HELPER": "1"}
	if logPath != "" {
		env["GODEX_MCP_HELPER_LOG"] = logPath
	}
	data, err := MarshalConfig(Config{Servers: []ServerConfig{{
		Name:    "fake",
		Type:    ServerTypeStdio,
		Command: command,
		Args:    args,
		Env:     env,
	}}})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	configPath := filepath.Join(workspace, ".godex", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	if err := os.WriteFile(configPath, data, 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return configPath
}

func TestStdioServerListsAndCallsTools(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping stdio MCP integration in short mode")
	}
	workspace := t.TempDir()
	configPath := writeStdioConfig(t, workspace, "")
	manager := NewManager(configPath, workspace, filepath.Join(workspace, ".godex", ".tmp"))
	defer manager.Close()
	ctx := context.Background()

	tools, err := manager.ListTools(ctx)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(tools) != 3 {
		t.Fatalf("expected 3 tools, got %+v", tools)
	}
	if tools[0].Server != "fake" {
		t.Fatalf("tools not attributed to the server: %+v", tools[0])
	}

	result, err := manager.CallTool(ctx, "fake", "echo", map[string]any{"message": "hi"})
	if err != nil {
		t.Fatalf("call echo: %v", err)
	}
	if result.IsError || result.Text != "echo: hi" {
		t.Fatalf("unexpected call result %+v", result)
	}

	failed, err := manager.CallTool(ctx, "fake", "boom", map[string]any{})
	if err != nil {
		t.Fatalf("call boom: %v", err)
	}
	if !failed.IsError {
		t.Fatalf("expected isError for boom, got %+v", failed)
	}
}

// TestStdioCallPreservesImageBlocks guards the path that computer-use servers
// depend on: the image block must survive as base64, and text-only results must
// not gain a spurious image.
func TestStdioCallPreservesImageBlocks(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping stdio MCP integration in short mode")
	}
	workspace := t.TempDir()
	configPath := writeStdioConfig(t, workspace, "")
	manager := NewManager(configPath, workspace, filepath.Join(workspace, ".godex", ".tmp"))
	defer manager.Close()
	ctx := context.Background()

	call, err := manager.CallTool(ctx, "fake", "echo", map[string]any{"message": "screenshot"})
	if err != nil {
		t.Fatalf("call screenshot: %v", err)
	}
	if len(call.Images) != 1 {
		t.Fatalf("expected 1 image block, got %d (%+v)", len(call.Images), call.Images)
	}
	if call.Images[0].MimeType != "image/png" {
		t.Fatalf("mime type = %q, want image/png", call.Images[0].MimeType)
	}
	// \x89PNG base64-encoded; the client must hand back base64, not raw bytes.
	if call.Images[0].Data != "iVBORw==" {
		t.Fatalf("image payload = %q, want iVBORw==", call.Images[0].Data)
	}
	if !strings.Contains(call.Text, "captured") {
		t.Fatalf("text block lost: %q", call.Text)
	}

	plain, err := manager.CallTool(ctx, "fake", "echo", map[string]any{"message": "hi"})
	if err != nil {
		t.Fatalf("call echo: %v", err)
	}
	if len(plain.Images) != 0 {
		t.Fatalf("text-only result must carry no images, got %+v", plain.Images)
	}
}

// TestStdioCallPreservesStructuredContent covers outputSchema/structuredContent,
// which the previous client dropped entirely.
func TestStdioCallPreservesStructuredContent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping stdio MCP integration in short mode")
	}
	workspace := t.TempDir()
	configPath := writeStdioConfig(t, workspace, "")
	manager := NewManager(configPath, workspace, filepath.Join(workspace, ".godex", ".tmp"))
	defer manager.Close()

	result, err := manager.CallTool(context.Background(), "fake", "structured", map[string]any{})
	if err != nil {
		t.Fatalf("call structured: %v", err)
	}
	if !strings.Contains(result.Structured, "42") {
		t.Fatalf("structured content lost: %q", result.Structured)
	}
}

func TestStdioPromptsAndResources(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping stdio MCP integration in short mode")
	}
	workspace := t.TempDir()
	configPath := writeStdioConfig(t, workspace, "")
	manager := NewManager(configPath, workspace, filepath.Join(workspace, ".godex", ".tmp"))
	defer manager.Close()
	ctx := context.Background()

	prompts, err := manager.ListPrompts(ctx)
	if err != nil {
		t.Fatalf("list prompts: %v", err)
	}
	if len(prompts) != 1 || prompts[0].Name != "review" {
		t.Fatalf("unexpected prompts: %+v", prompts)
	}
	if len(prompts[0].Arguments) == 0 {
		t.Fatal("prompt arguments were dropped")
	}

	rendered, err := manager.GetPrompt(ctx, "fake", "review", map[string]any{"file": "main.go"})
	if err != nil {
		t.Fatalf("get prompt: %v", err)
	}
	if len(rendered.Messages) != 2 {
		t.Fatalf("expected 2 messages, got %+v", rendered)
	}
	if rendered.Messages[0].Role != "user" || !strings.Contains(rendered.Messages[0].Content, "review the code") {
		t.Fatalf("unexpected first message: %+v", rendered.Messages[0])
	}

	// A stdio server's resources were previously unreachable: ListResources
	// only understood the filesystem provider.
	resources, err := manager.ListResources(ctx)
	if err != nil {
		t.Fatalf("list resources: %v", err)
	}
	if len(resources) != 1 || resources[0].URI != "file:///docs/readme.md" {
		t.Fatalf("unexpected resources: %+v", resources)
	}
	read, err := manager.ReadResource(ctx, "fake", "file:///docs/readme.md")
	if err != nil {
		t.Fatalf("read resource: %v", err)
	}
	if read.Binary || read.Text != "# project" {
		t.Fatalf("unexpected read result: %+v", read)
	}
}

// TestStdioClientIsReusedAcrossCalls proves the client pool still keeps a
// daemon warm instead of spawning one per request — the behaviour the SDK
// migration had to preserve.
func TestStdioClientIsReusedAcrossCalls(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping stdio MCP integration in short mode")
	}
	workspace := t.TempDir()
	logPath := filepath.Join(workspace, "helper.log")
	configPath := writeStdioConfig(t, workspace, logPath)
	manager := NewManager(configPath, workspace, filepath.Join(workspace, ".godex", ".tmp"))
	defer manager.Close()
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if _, err := manager.CallTool(ctx, "fake", "echo", map[string]any{"message": "hi"}); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read helper log: %v", err)
	}
	if starts := strings.Count(string(raw), "start"); starts != 1 {
		t.Fatalf("expected one server process across three calls, got %d (log %q)", starts, raw)
	}
}

func TestStdioMissingCommandIsRejected(t *testing.T) {
	workspace := t.TempDir()
	data, _ := MarshalConfig(Config{Servers: []ServerConfig{{Name: "bad", Type: ServerTypeStdio}}})
	configPath := filepath.Join(workspace, ".godex", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(configPath, data, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	manager := NewManager(configPath, workspace, workspace)
	defer manager.Close()
	if _, err := manager.ListTools(context.Background()); err == nil {
		t.Fatal("expected an error for a stdio server without a command")
	} else if !strings.Contains(err.Error(), "missing command") {
		t.Fatalf("unexpected error: %v", err)
	}
}
