package mcp

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRealCuaDriverLiveCall exercises the whole path against a real, running
// cua-driver: godex's Manager must both discover the tools and preserve the
// image content blocks (the regression this work fixes).
//
// Gated on GODEX_MCP_REAL_CONFIG so CI never depends on a local install.
func TestRealCuaDriverLiveCall(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live MCP call in short mode")
	}
	configPath := os.Getenv("GODEX_MCP_REAL_CONFIG")
	if configPath == "" {
		t.Skip("set GODEX_MCP_REAL_CONFIG to a real mcp.json to run this check")
	}

	workspace := t.TempDir()
	manager := NewManager(configPath, workspace, filepath.Join(workspace, ".tmp"))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	// 1) Read-only call: the permission gate must be open.
	size, err := manager.CallTool(ctx, "cua-driver", "get_screen_size", map[string]any{})
	if err != nil {
		t.Fatalf("get_screen_size: %v", err)
	}
	if size.IsError {
		t.Fatalf("get_screen_size returned an error: %s", size.Text)
	}
	t.Logf("get_screen_size: %s", size.Text)

	// 2) The image path: a screenshot must arrive as an image block, not be
	//    dropped at the content-block boundary.
	shot, err := manager.CallTool(ctx, "cua-driver", "get_desktop_state", map[string]any{})
	if err != nil {
		t.Fatalf("get_desktop_state: %v", err)
	}
	if shot.IsError {
		t.Fatalf("get_desktop_state returned an error: %s", shot.Text)
	}
	if len(shot.Images) == 0 {
		t.Fatalf("REGRESSION: image block dropped; text=%q", shot.Text)
	}
	img := shot.Images[0]
	if img.MimeType != "image/png" {
		t.Fatalf("mime = %q, want image/png", img.MimeType)
	}
	if len(img.Data) == 0 {
		t.Fatal("image payload empty")
	}
	t.Logf("image preserved: mime=%s base64_len=%d text=%q", img.MimeType, len(img.Data), shot.Text)

	// 3) Element addressing: list windows, then snapshot one.
	windows, err := manager.CallTool(ctx, "cua-driver", "list_windows", map[string]any{})
	if err != nil {
		t.Fatalf("list_windows: %v", err)
	}
	if windows.IsError {
		t.Fatalf("list_windows returned an error: %s", windows.Text)
	}
	if len(bytes.TrimSpace([]byte(windows.Text))) == 0 {
		t.Fatal("list_windows returned empty output")
	}
	t.Logf("list_windows: %d bytes", len(windows.Text))
}
