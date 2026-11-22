package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/services/accounts"
	"github.com/tim5wang/godex/internal/services/noderegistry"
	"github.com/tim5wang/godex/internal/services/relay"
)

func TestWorkspaceToolRelayRequiresCurrentNodeOwner(t *testing.T) {
	ctx := t.Context()
	store, err := accounts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	member, err := store.Register(accounts.RegisterInput{Email: "alice@example.test", Password: "fixture-password"})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := noderegistry.New(filepath.Join(t.TempDir(), "nodes.json"), 0)
	if err != nil {
		t.Fatal(err)
	}
	const node = "tool"
	if _, err := registry.Register(ctx, noderegistry.NodeInput{ID: node, Capabilities: []string{noderegistry.CapabilityWorkspaceTool}}); err != nil {
		t.Fatal(err)
	}
	assign := func(ownerID string) {
		t.Helper()
		if _, err := registry.SetOwnership(ctx, node, member.Tenant.ID, ownerID, identity.VisibilityTenant); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GODEX_WEB_TOKEN", "operator-fixture")
	manager, err := config.NewManager(config.Options{WorkspaceDir: t.TempDir(), HomeDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	hub := relay.NewHub(nil)
	defer hub.Shutdown(ctx)
	mux := http.NewServeMux()
	policy := identity.Policy{DelegatedRead: func(_, _ string) (string, bool) { return "fixture-grant", true }}
	registerWorkspaceToolRelay(mux, relay.NewProxyHandler(hub, nil), manager, registry, policy, store)
	id := uuid.NewString()
	check := func(method, token string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, "/control/nodes/"+node+protocol.WorkspaceToolRoute, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set(protocol.WorkspaceToolCallIDHeader, id)
		r.Header.Set(relay.VouchIdentityHeader, relay.EncodeVouch(member.Tenant.ID, member.User.ID))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: status=%d want=%d headers=%v", method, w.Code, want, w.Header())
		}
	}
	assign(member.User.ID)
	check(http.MethodPost, member.Token, http.StatusServiceUnavailable) // owner reached the offline node
	check(http.MethodGet, "operator-fixture", http.StatusForbidden)
	assign("another-owner")
	check(http.MethodPost, member.Token, http.StatusForbidden)
	check(http.MethodGet, member.Token, http.StatusForbidden)
	if err := store.Logout(member.Token); err != nil {
		t.Fatal(err)
	}
	check(http.MethodGet, member.Token, http.StatusUnauthorized)
}
