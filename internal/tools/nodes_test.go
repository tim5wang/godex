package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/core/placement"
)

// nodeFixtureBody is a center node payload WITH the two secrets the tool must
// never publish. It mirrors the real GET /api/control/nodes response shape,
// which serializes noderegistry.NodeView whole.
const nodeFixtureBody = `[{
	"id": "node-a",
	"name": "MacBook",
	"endpoint": "wss://node-a.example/ws",
	"workspace_dir": "/Users/fixture/project",
	"godex_home": "/Users/fixture/.godex",
	"status": "online",
	"version": "1.6.0",
	"capabilities": ["exec", "forward"],
	"metadata": {"team": "fixture"},
	"source": "config",
	"credential_hash": "ck_credential_hash_must_never_leak",
	"proxy_token_hash": "nk_proxy_token_hash_must_never_leak",
	"relay_status": "connected",
	"trust_level": "local",
	"kind": "pc"
}]`

// nodeSecrets are the literals asserted absent from every tool output.
var nodeSecrets = []string{
	"credential_hash", "proxy_token_hash",
	"ck_credential_hash_must_never_leak", "nk_proxy_token_hash_must_never_leak",
}

func assertNoNodeSecrets(t *testing.T, output string) {
	t.Helper()
	for _, secret := range nodeSecrets {
		if strings.Contains(strings.ToLower(output), strings.ToLower(secret)) {
			t.Fatalf("node output leaked %q: %s", secret, output)
		}
	}
}

func nodeFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer fixture" {
			t.Errorf("unexpected credential %q", got)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/control/nodes":
			_, _ = w.Write([]byte(nodeFixtureBody))
		case "/api/control/nodes/node-a":
			var nodes []map[string]interface{}
			if err := json.Unmarshal([]byte(nodeFixtureBody), &nodes); err != nil {
				t.Errorf("fixture decode: %v", err)
				return
			}
			_ = json.NewEncoder(w).Encode(nodes[0])
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func relayBoundContext(t *testing.T, server *httptest.Server) context.Context {
	t.Helper()
	// AuthorizeRelay matches on the normalized center base, so the grant is
	// attached to the same /api-suffixed URL the tools are configured with.
	return placement.WithRelayAuth(context.Background(), server.URL+"/api", "fixture")
}

// TestNodeListRedactsCredentialHashes pins the security boundary: the center
// returns whole NodeView values including credential_hash and proxy_token_hash,
// and neither the field names nor their values may reach the model.
func TestNodeListRedactsCredentialHashes(t *testing.T) {
	server := nodeFixtureServer(t)
	tool := NewNodeListTool(server.URL)

	out, err := tool.Execute(relayBoundContext(t, server), nil)
	if err != nil {
		t.Fatalf("node_list execute: %v", err)
	}
	assertNoNodeSecrets(t, out)

	var parsed struct {
		Status string        `json:"status"`
		Count  int           `json:"count"`
		Nodes  []nodeSummary `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("node_list output is not JSON: %v (%s)", err, out)
	}
	if parsed.Status != "ok" || parsed.Count != 1 || len(parsed.Nodes) != 1 {
		t.Fatalf("unexpected node_list payload: %s", out)
	}
	node := parsed.Nodes[0]
	if node.ID != "node-a" || node.Status != "online" || node.RelayStatus != "connected" {
		t.Fatalf("redacted summary lost required fields: %+v", node)
	}
	if node.Kind != "pc" || node.TrustLevel != "local" || node.Version != "1.6.0" {
		t.Fatalf("redacted summary lost identity fields: %+v", node)
	}
	// Topology/ownership fields are intentionally not part of the summary.
	for _, absent := range []string{"endpoint", "workspace_dir", "godex_home", "metadata", "tenant_id", "owner_user_id"} {
		if strings.Contains(out, `"`+absent+`"`) {
			t.Fatalf("node_list exposed %q: %s", absent, out)
		}
	}
}

func TestNodeGetRedactsCredentialHashes(t *testing.T) {
	server := nodeFixtureServer(t)
	tool := NewNodeGetTool(server.URL)

	out, err := tool.Execute(relayBoundContext(t, server), map[string]interface{}{"id": "node-a"})
	if err != nil {
		t.Fatalf("node_get execute: %v", err)
	}
	assertNoNodeSecrets(t, out)

	var node nodeSummary
	if err := json.Unmarshal([]byte(out), &node); err != nil {
		t.Fatalf("node_get output is not JSON: %v (%s)", err, out)
	}
	if node.ID != "node-a" {
		t.Fatalf("unexpected node: %+v", node)
	}
}

// TestNodeToolsWithoutCenterReturnGuidance covers the unconfigured deployment:
// no center_url means an explanatory text result, never a panic or an opaque
// transport error.
func TestNodeToolsWithoutCenterReturnGuidance(t *testing.T) {
	for _, center := range []string{"", "   "} {
		listTool := NewNodeListTool(center)
		out, err := listTool.Execute(context.Background(), nil)
		if err != nil {
			t.Fatalf("node_list with center %q returned an error: %v", center, err)
		}
		if !strings.Contains(out, "未配置 center") {
			t.Fatalf("node_list with center %q lacks guidance: %s", center, out)
		}

		getTool := NewNodeGetTool(center)
		out, err = getTool.Execute(context.Background(), map[string]interface{}{"id": "node-a"})
		if err != nil {
			t.Fatalf("node_get with center %q returned an error: %v", center, err)
		}
		if !strings.Contains(out, "未配置 center") {
			t.Fatalf("node_get with center %q lacks guidance: %s", center, out)
		}
	}
}

// TestNodeToolsRejectInsecureCenter keeps the transport rule from
// remote_workspace: plain HTTP is only allowed against loopback.
func TestNodeToolsRejectInsecureCenter(t *testing.T) {
	tool := NewNodeListTool("http://node-a.example.com")
	out, err := tool.Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("insecure center should degrade to text, got error: %v", err)
	}
	if !strings.Contains(out, "未配置 center") {
		t.Fatalf("insecure center should be explained, got: %s", out)
	}
}

// TestNodeListWithoutRelayGrantExplainsItself: a configured center without the
// live turn grant is a session-state problem, so it is reported as text.
func TestNodeListWithoutRelayGrantExplainsItself(t *testing.T) {
	server := nodeFixtureServer(t)
	tool := NewNodeListTool(server.URL)

	out, err := tool.Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("missing grant should be text, got error: %v", err)
	}
	if !strings.Contains(out, "实时授权") {
		t.Fatalf("missing grant guidance absent: %s", out)
	}
}

func TestNodeGetRejectsUnsafeID(t *testing.T) {
	server := nodeFixtureServer(t)
	tool := NewNodeGetTool(server.URL)
	ctx := relayBoundContext(t, server)

	for _, id := range []string{"", "..", "a/b", "a\\b", "a%2Fb"} {
		if _, err := tool.Execute(ctx, map[string]interface{}{"id": id}); err == nil {
			t.Fatalf("node_get accepted unsafe id %q", id)
		}
	}
}

func TestNodeListReportsCenterFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"node access denied"}`))
	}))
	t.Cleanup(server.Close)

	out, err := NewNodeListTool(server.URL).Execute(relayBoundContext(t, server), nil)
	if err == nil {
		t.Fatalf("expected an error for HTTP 403, got %s", out)
	}
	if !strings.Contains(err.Error(), "403") {
		t.Fatalf("error should carry the status: %v", err)
	}
}

func TestNodeListEmptyRegistryIsEmptyNotAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(server.Close)

	out, err := NewNodeListTool(server.URL).Execute(relayBoundContext(t, server), nil)
	if err != nil {
		t.Fatalf("empty registry should not error: %v", err)
	}
	var parsed struct {
		Status string        `json:"status"`
		Count  int           `json:"count"`
		Nodes  []nodeSummary `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, out)
	}
	if parsed.Status != "ok" || parsed.Count != 0 || parsed.Nodes == nil {
		t.Fatalf("empty registry should be ok/count 0/empty list, got %s", out)
	}
}

// TestNodeSummariesNeverCarrySecrets is the DTO-level guard: if someone adds a
// hash field to NodeView (or reuses NodeView here), marshalling the summary
// still cannot emit one.
func TestNodeSummariesNeverCarrySecrets(t *testing.T) {
	data, err := json.Marshal(nodeSummary{ID: "node-a", Status: "online"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	assertNoNodeSecrets(t, string(data))
}
