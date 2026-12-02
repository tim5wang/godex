package mcp

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRealCuaDriverDiscovery verifies the operator-facing wiring end to end:
// godex's own Manager, reading the user's real ~/.godex/mcp.json, must discover
// the cua-driver MCP tool catalog (including the env configuration).
//
// Skipped unless GODEX_MCP_REAL_CONFIG names an existing config file, so normal
// test runs never depend on a machine-specific install.
func TestRealCuaDriverDiscovery(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real MCP discovery in short mode")
	}
	configPath := os.Getenv("GODEX_MCP_REAL_CONFIG")
	if configPath == "" {
		t.Skip("set GODEX_MCP_REAL_CONFIG to a real mcp.json to run this check")
	}
	if _, err := os.Stat(configPath); err != nil {
		t.Skipf("config not found: %v", err)
	}

	workspace := t.TempDir()
	manager := NewManager(configPath, workspace, filepath.Join(workspace, ".tmp"))

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// The server must exist in the config at all.
	servers := manager.ListToolServers()
	found := false
	for _, name := range servers {
		if name == "cua-driver" {
			found = true
		}
	}
	if !found {
		t.Fatalf("cua-driver not in configured tool servers: %v", servers)
	}

	tools, err := manager.ListServerTools(ctx, "cua-driver")
	if err != nil {
		t.Fatalf("list cua-driver tools: %v", err)
	}
	if len(tools) == 0 {
		t.Fatal("cua-driver exposed zero tools")
	}
	t.Logf("godex discovered %d cua-driver tools", len(tools))

	// Spot-check the capabilities that motivated this integration: element
	// addressing and window screenshots, which the native implementation lacks.
	have := map[string]bool{}
	for _, tool := range tools {
		have[tool.Name] = true
	}
	for _, want := range []string{"get_window_state", "click", "drag"} {
		if !have[want] {
			t.Fatalf("expected cua-driver tool %q, got %d tools", want, len(tools))
		}
	}
}
