package tools

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/mcp"
)

// TestLiveCuaDriverImageBecomesArtifact proves the whole fix end to end against
// a real cua-driver install: an MCP screenshot must survive CallTool, be written
// to disk, and land in ToolResult.ArtifactPaths so the UI/model pipeline sees it.
//
// Skipped unless GODEX_MCP_REAL_CONFIG points at a real mcp.json.
func TestLiveCuaDriverImageBecomesArtifact(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live MCP call in short mode")
	}
	configPath := os.Getenv("GODEX_MCP_REAL_CONFIG")
	if configPath == "" {
		t.Skip("set GODEX_MCP_REAL_CONFIG to a real mcp.json to run this check")
	}

	workspace := t.TempDir()
	manager := mcp.NewManager(configPath, workspace, filepath.Join(workspace, ".tmp"))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	result, err := manager.CallTool(ctx, "cua-driver", "get_desktop_state", map[string]any{})
	if err != nil {
		t.Fatalf("call get_desktop_state: %v", err)
	}
	if result.IsError {
		t.Fatalf("driver returned an error: %s", result.Text)
	}
	if len(result.Images) == 0 {
		t.Fatalf("REGRESSION: image block dropped at the MCP boundary; text=%q", result.Text)
	}

	// The production wrapper is what every MCP tool result goes through.
	out := mcpResultToolResult(result)
	if len(out.ArtifactPaths) == 0 {
		t.Fatal("image was not persisted as an artifact")
	}
	path := out.ArtifactPaths[0]
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(path)) })

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("artifact unreadable: %v", err)
	}
	if len(raw) < 8 || !bytes.Equal(raw[:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}) {
		t.Fatalf("artifact is not a valid PNG (len=%d)", len(raw))
	}
	t.Logf("artifact: %s (%d bytes)", path, len(raw))

	// The model must be told the screenshot exists and where to find it.
	if !bytes.Contains([]byte(out.Text), []byte("image(s) returned")) {
		t.Fatalf("model-visible text missing the image note: %q", out.Text)
	}
	t.Logf("model-visible text: %q", out.Text)
}
