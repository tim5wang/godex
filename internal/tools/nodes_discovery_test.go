package tools

import (
	"context"
	"encoding/json"
	"testing"
)

// nodesFixtureHandler registers the read-only node observation tools exactly as
// the agent does, so discovery is exercised against the real bundle layout.
func nodesFixtureHandler() *ToolHandler {
	handler := NewToolHandler()
	handler.RegisterWithMeta(fakeTool("node_list"), ToolMeta{
		Bundle:  "nodes",
		Summary: "read-only: list control-center registered nodes as redacted summaries",
	})
	handler.RegisterWithMeta(fakeTool("node_get"), ToolMeta{
		Bundle:  "nodes",
		Summary: "read-only: read one control-center registered node as a redacted summary",
	})
	handler.RegisterWithMeta(fakeTool("remote_workspace_list"), ToolMeta{
		Bundle:  "remote_workspace",
		Summary: "read the configured remote workspace export and replay receipts",
	})
	handler.RegisterWithMeta(fakeTool("bash"), ToolMeta{
		Bundle:        "core_code",
		Summary:       "core tools",
		DefaultActive: true,
	})
	handler.ActivateDefaults()
	return handler
}

func recommendationNames(t *testing.T, payload string) []string {
	t.Helper()
	var parsed struct {
		Recommended []struct {
			Name   string   `json:"name"`
			Reason string   `json:"reason"`
			Tools  []string `json:"tools"`
		} `json:"recommended_bundles"`
	}
	if err := json.Unmarshal([]byte(payload), &parsed); err != nil {
		t.Fatalf("unmarshal tool_exchange result: %v (%s)", err, payload)
	}
	names := make([]string, 0, len(parsed.Recommended))
	for _, rec := range parsed.Recommended {
		names = append(names, rec.Name)
	}
	return names
}

func containsName(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

// TestToolExchangeDiscoversNodesBundleByNaturalLanguage pins the acceptance
// criterion that the bundle is reachable from ordinary Chinese/English wording,
// not only from its exact identifier.
func TestToolExchangeDiscoversNodesBundleByNaturalLanguage(t *testing.T) {
	for _, query := range []string{"节点", "远程机器", "机器", "主机", "node", "host", "machine"} {
		handler := nodesFixtureHandler()
		tool := NewToolExchangeTool(handler)
		out, err := tool.Execute(context.Background(), map[string]interface{}{"query": query})
		if err != nil {
			t.Fatalf("query %q: %v", query, err)
		}
		if !containsName(recommendationNames(t, out), "nodes") {
			t.Fatalf("query %q did not recommend the nodes bundle: %s", query, out)
		}
	}
}

// TestToolExchangeDiscoversRemoteWorkspaceBundle: the bundle existed before this
// change but had no aliases, so natural language could never find it.
func TestToolExchangeDiscoversRemoteWorkspaceBundle(t *testing.T) {
	for _, query := range []string{"远程工作区", "远程目录", "remote workspace", "receipt"} {
		handler := nodesFixtureHandler()
		tool := NewToolExchangeTool(handler)
		out, err := tool.Execute(context.Background(), map[string]interface{}{"query": query})
		if err != nil {
			t.Fatalf("query %q: %v", query, err)
		}
		if !containsName(recommendationNames(t, out), "remote_workspace") {
			t.Fatalf("query %q did not recommend remote_workspace: %s", query, out)
		}
	}
}

// TestToolExchangeCanEnableNodesBundle: discovery is only useful if the bundle
// can then be activated and its tools called.
func TestToolExchangeCanEnableNodesBundle(t *testing.T) {
	handler := nodesFixtureHandler()
	tool := NewToolExchangeTool(handler)
	if handler.IsActive("node_list") {
		t.Fatal("nodes bundle must be opt-in, not default active")
	}
	out, err := tool.Execute(context.Background(), map[string]interface{}{
		"enable_bundles": []interface{}{"nodes"},
	})
	if err != nil {
		t.Fatalf("enable nodes: %v", err)
	}
	if !containsName(func() []string {
		var parsed struct {
			Enabled []string `json:"enabled_bundles"`
		}
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return parsed.Enabled
	}(), "nodes") {
		t.Fatalf("nodes bundle was not enabled: %s", out)
	}
	for _, name := range []string{"node_list", "node_get"} {
		if !handler.IsActive(name) {
			t.Fatalf("%s should be active after enabling nodes", name)
		}
	}
}

// TestEveryAliasedBundleIsRegistered keeps the alias table honest: an alias
// entry for a bundle that no tool registers would keep recommending a phantom.
func TestEveryAliasedBundleIsRegistered(t *testing.T) {
	catalog := nodesFixtureHandler().Catalog()
	known := knownBundleNames(catalog)
	for _, name := range []string{"nodes", "remote_workspace"} {
		if aliases := bundleAliases(name); len(aliases) == 0 {
			t.Fatalf("bundle %q has no aliases", name)
		}
		if _, ok := known[name]; !ok {
			t.Fatalf("bundle %q has aliases but is not registered", name)
		}
	}
}
