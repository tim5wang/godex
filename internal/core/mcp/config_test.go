package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 配置格式兼容的回归测试。
//
// 这层曾经是个静默失败点：用户把生态标准写法（{"mcpServers":{...}}，也就是
// playwright-mcp / Claude Desktop / Cursor 官方文档给的那一段）粘进 mcp.json，
// json.Unmarshal 忽略未知键、err 仍为 nil，结果 Servers 为空且没有任何报错——
// 现象和「agent 决定不用这个工具」一模一样，极难排查。

func writeTempConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestLoadConfigAcceptsNativeServersShape(t *testing.T) {
	path := writeTempConfig(t, `{
	  "servers": [
	    {"name": "pw", "type": "stdio", "command": "npx", "args": ["@playwright/mcp@latest"]}
	  ]
	}`)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Name != "pw" || cfg.Servers[0].Command != "npx" {
		t.Fatalf("unexpected servers: %+v", cfg.Servers)
	}
}

func TestLoadConfigAcceptsEcosystemMcpServersShape(t *testing.T) {
	// 生态标准写法：名字是 map 的 key，通常不带 type（靠字段推断）。
	path := writeTempConfig(t, `{
	  "mcpServers": {
	    "playwright": {"command": "npx", "args": ["@playwright/mcp@latest"]}
	  }
	}`)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.Servers) != 1 {
		t.Fatalf("expected the ecosystem config to yield 1 server, got %d (%+v)", len(cfg.Servers), cfg.Servers)
	}
	server := cfg.Servers[0]
	if server.Name != "playwright" {
		t.Fatalf("expected the map key to become the server name, got %q", server.Name)
	}
	if server.Type != ServerTypeStdio {
		t.Fatalf("expected transport inferred as stdio, got %q", server.Type)
	}
	if server.Command != "npx" || len(server.Args) != 1 || server.Args[0] != "@playwright/mcp@latest" {
		t.Fatalf("unexpected command/args: %+v", server)
	}
}

func TestLoadConfigInfersHTTPFromURL(t *testing.T) {
	path := writeTempConfig(t, `{
	  "mcpServers": {
	    "remote": {"url": "https://example.test/mcp", "headers": {"Authorization": "Bearer t"}}
	  }
	}`)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Type != ServerTypeHTTP {
		t.Fatalf("expected an http server inferred from url, got %+v", cfg.Servers)
	}
	if cfg.Servers[0].Headers["Authorization"] != "Bearer t" {
		t.Fatalf("expected headers to survive, got %+v", cfg.Servers[0].Headers)
	}
}

func TestLoadConfigEcosystemIsDeterministicallyOrdered(t *testing.T) {
	path := writeTempConfig(t, `{
	  "mcpServers": {
	    "zeta": {"command": "z"},
	    "alpha": {"command": "a"},
	    "mid": {"command": "m"}
	  }
	}`)
	first, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	// map 迭代顺序随机，但工具注册顺序会跟着它变，所以必须排序稳定。
	want := []string{"alpha", "mid", "zeta"}
	if len(first.Servers) != len(want) {
		t.Fatalf("expected %d servers, got %d", len(want), len(first.Servers))
	}
	for i, name := range want {
		if first.Servers[i].Name != name {
			t.Fatalf("server %d: expected %q, got %q", i, name, first.Servers[i].Name)
		}
	}
	for i := 0; i < 5; i++ {
		again, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("reload: %v", err)
		}
		for j, name := range want {
			if again.Servers[j].Name != name {
				t.Fatalf("order changed across reloads at %d: %q", j, again.Servers[j].Name)
			}
		}
	}
}

func TestLoadConfigRejectsUnknownTopLevelKey(t *testing.T) {
	// 关键回归：拼错或用了不认识的形状时必须报错，而不是静默变成 0 个 server。
	path := writeTempConfig(t, `{"mcp_servers": {"x": {"command": "npx"}}}`)
	_, err := LoadConfig(path)
	if err == nil {
		t.Fatalf("expected an error for an unknown top-level key, got nil")
	}
	if !strings.Contains(err.Error(), "unknown top-level key") {
		t.Fatalf("expected the error to name the problem, got %v", err)
	}
	if !strings.Contains(err.Error(), "mcpServers") {
		t.Fatalf("expected the error to suggest the accepted shapes, got %v", err)
	}
}

func TestLoadConfigRejectsSSETransport(t *testing.T) {
	// SSE 是另一条长连接传输，本客户端不支持；必须明说，而不是注册一个永远连不上的 server。
	path := writeTempConfig(t, `{
	  "mcpServers": {"legacy": {"type": "sse", "url": "https://example.test/sse"}}
	}`)
	_, err := LoadConfig(path)
	if err == nil {
		t.Fatalf("expected an explicit error for the sse transport")
	}
	if !strings.Contains(err.Error(), "SSE") {
		t.Fatalf("expected the error to name the sse transport, got %v", err)
	}
}

func TestLoadConfigRejectsServerWithoutTransport(t *testing.T) {
	path := writeTempConfig(t, `{"mcpServers": {"empty": {}}}`)
	if _, err := LoadConfig(path); err == nil {
		t.Fatalf("expected an error for a server declaring neither command, url nor root")
	}
}

func TestLoadConfigRejectsDuplicateNames(t *testing.T) {
	path := writeTempConfig(t, `{
	  "servers": [
	    {"name": "dup", "type": "stdio", "command": "a"},
	    {"name": "dup", "type": "stdio", "command": "b"}
	  ]
	}`)
	if _, err := LoadConfig(path); err == nil {
		t.Fatalf("expected duplicate names to be rejected")
	}
}

func TestLoadConfigAcceptsBothShapesTogether(t *testing.T) {
	path := writeTempConfig(t, `{
	  "servers": [{"name": "native", "type": "stdio", "command": "a"}],
	  "mcpServers": {"eco": {"command": "b"}}
	}`)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.Servers) != 2 {
		t.Fatalf("expected both shapes to contribute, got %+v", cfg.Servers)
	}
}

func TestLoadConfigToleratesEmptyAndMissingFile(t *testing.T) {
	if cfg, err := LoadConfig(""); err != nil || len(cfg.Servers) != 0 {
		t.Fatalf("empty path should be empty config, got %+v %v", cfg, err)
	}
	missing := filepath.Join(t.TempDir(), "absent.json")
	if cfg, err := LoadConfig(missing); err != nil || len(cfg.Servers) != 0 {
		t.Fatalf("missing file should be empty config, got %+v %v", cfg, err)
	}
	empty := writeTempConfig(t, "  \n")
	if cfg, err := LoadConfig(empty); err != nil || len(cfg.Servers) != 0 {
		t.Fatalf("blank file should be empty config, got %+v %v", cfg, err)
	}
	// 允许只用 $schema 做编辑器提示，不该被当成未知键拒绝。
	schemaOnly := writeTempConfig(t, `{"$schema": "https://example.test/schema.json"}`)
	if cfg, err := LoadConfig(schemaOnly); err != nil || len(cfg.Servers) != 0 {
		t.Fatalf("$schema-only config should load empty, got %+v %v", cfg, err)
	}
}

func TestSaveConfigWritesNativeShape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	if err := SaveConfig(path, Config{Servers: []ServerConfig{
		{Name: "pw", Type: ServerTypeStdio, Command: "npx"},
	}}); err != nil {
		t.Fatalf("save: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !strings.Contains(string(data), `"servers"`) {
		t.Fatalf("expected the native servers shape on write, got %s", data)
	}
	// 写出去的必须能被自己读回来。
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("reload after save: %v", err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Name != "pw" {
		t.Fatalf("round-trip lost the server: %+v", cfg.Servers)
	}
}
