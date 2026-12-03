package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/tools"
)

// TestNodeObservationBundleIsRegisteredAndDiscoverable is the wiring guard for
// the read-only node tools: they must live in their own opt-in bundle, be
// reachable from natural language through tool_exchange, and answer the
// unconfigured-center case with guidance instead of an error.
func TestNodeObservationBundleIsRegisteredAndDiscoverable(t *testing.T) {
	a := newTestAgent(t, 4096)
	// No center configured: registration must still happen so the capability is
	// discoverable, and calling it must degrade to guidance.
	a.cfg.Control.CenterURL = ""
	a.RegisterTools()

	catalog := a.ToolCatalog()
	for _, name := range []string{"node_list", "node_get", "node_exec"} {
		if !catalogContainsTool(catalog, bundleNodes, name) {
			t.Fatalf("expected %q in bundle %q, got %+v", name, bundleNodes, catalog.Bundles)
		}
		if a.toolHandler.IsActive(name) {
			t.Fatalf("%q must be opt-in, not active by default", name)
		}
	}

	exchange := tools.NewToolExchangeTool(a.toolHandler)
	for _, query := range []string{"节点", "远程机器", "node"} {
		out, err := exchange.Execute(context.Background(), map[string]interface{}{"query": query})
		if err != nil {
			t.Fatalf("tool_exchange query %q: %v", query, err)
		}
		var parsed struct {
			Recommended []struct {
				Name string `json:"name"`
			} `json:"recommended_bundles"`
		}
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("unmarshal %q result: %v", query, err)
		}
		found := false
		for _, rec := range parsed.Recommended {
			if rec.Name == bundleNodes {
				found = true
			}
		}
		if !found {
			t.Fatalf("query %q did not recommend %q: %s", query, bundleNodes, out)
		}
	}

	if _, err := exchange.Execute(context.Background(), map[string]interface{}{
		"enable_bundles": []interface{}{bundleNodes},
	}); err != nil {
		t.Fatalf("enable nodes bundle: %v", err)
	}
	out, err := a.toolHandler.Handle(context.Background(), "node_list", nil)
	if err != nil {
		t.Fatalf("node_list without a center returned an error: %v", err)
	}
	if !strings.Contains(out, "未配置 center") {
		t.Fatalf("node_list without a center should explain itself, got %q", out)
	}
}

// TestNoHighRiskNodeToolsRegistered pins the scope boundary: this phase adds
// remote exec on top of read-only observation, but tunnels, joins and token
// rotation stay unimplemented (P3/P4), so those capabilities must not exist on
// the agent tool surface at all.
func TestNoHighRiskNodeToolsRegistered(t *testing.T) {
	a := newTestAgent(t, 4096)
	a.RegisterTools()

	for _, forbidden := range []string{
		"node_forward", "node_join", "node_rotate_proxy_token",
		"node_delete", "node_register", "node_heartbeat",
	} {
		if a.toolHandler.Get(forbidden) != nil {
			t.Fatalf("high-risk node tool %q must not be registered", forbidden)
		}
	}
}

// TestNodeExecIsRegisteredButOffByDefault is the permission-model guard for
// remote execution: the tool exists in the nodes bundle, but a session that has
// not enabled that bundle cannot reach it.
func TestNodeExecIsRegisteredButOffByDefault(t *testing.T) {
	a := newTestAgent(t, 4096)
	a.RegisterTools()

	if a.toolHandler.Get("node_exec") == nil {
		t.Fatal("node_exec must be registered (otherwise the bundle cannot offer it)")
	}
	if !catalogContainsTool(a.ToolCatalog(), bundleNodes, "node_exec") {
		t.Fatalf("node_exec must belong to bundle %q", bundleNodes)
	}
	if a.toolHandler.IsActive("node_exec") {
		t.Fatal("node_exec must NOT be active before the nodes bundle is enabled")
	}
	if _, err := a.toolHandler.Handle(context.Background(), "node_exec", map[string]interface{}{
		"id": "node-a", "command": "uptime",
	}); err == nil {
		t.Fatal("an inactive node_exec must not be callable")
	}
}

// TestRegisteredBundlesAreAllDeclared runs the whitelist against the real
// registration path: a misspelled ToolMeta.Bundle (e.g. "node" instead of
// "nodes") would otherwise create an isolated bundle that no alias table or
// template ever points at, and nothing would fail.
func TestRegisteredBundlesAreAllDeclared(t *testing.T) {
	a := newTestAgent(t, 4096)
	a.RegisterTools()
	if undeclared := a.toolHandler.UndeclaredBundles(); len(undeclared) > 0 {
		t.Fatalf("registered bundles missing from toolruntime.DeclaredBundles: %v", undeclared)
	}
}
