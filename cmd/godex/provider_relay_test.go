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

func TestProviderRelayRechecksActorAndTarget(t *testing.T) {
	ctx := t.Context()
	accountStore, err := accounts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = accountStore.Close() })
	register := func(name string) accounts.RegisterResult {
		t.Helper()
		result, err := accountStore.Register(accounts.RegisterInput{Email: name + "@example.test", Password: "fixture-password", TenantName: name})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	alice, eve := register("alice"), register("eve")
	registry, err := noderegistry.New(filepath.Join(t.TempDir(), "nodes.json"), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range []noderegistry.NodeInput{
		{ID: "provider", Capabilities: []string{noderegistry.CapabilityProviderRelay}}, {ID: "legacy"},
	} {
		if _, err := registry.Register(ctx, node); err != nil {
			t.Fatal(err)
		}
		if _, err := registry.SetOwnership(ctx, node.ID, alice.Tenant.ID, alice.User.ID, identity.VisibilityPrivate); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GODEX_WEB_TOKEN", "operator-fixture")
	manager, err := config.NewManager(config.Options{WorkspaceDir: t.TempDir(), HomeDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	hub := relay.NewHub(nil)
	t.Cleanup(func() { _ = hub.Shutdown(ctx) })
	mux := http.NewServeMux()
	policy := identity.Policy{DelegatedRead: func(_, _ string) (string, bool) { return "fixture-grant", true }}
	registerProviderRelay(mux, relay.NewProxyHandler(hub, nil), manager, registry, policy, accountStore)
	check := func(nodeID, token, callID string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/control/nodes/"+nodeID+"/provider/v1/messages", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set(protocol.ProviderCallIDHeader, callID)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("node %s: got %d, want %d, body=%q", nodeID, w.Code, want, w.Body.String())
		}
	}
	id := uuid.NewString()
	check("provider", "", id, http.StatusUnauthorized)
	check("provider", "nk_fixture", id, http.StatusUnauthorized)
	check("provider", alice.Token, "bad-id", http.StatusBadRequest)
	check("provider", "operator-fixture", id, http.StatusForbidden)
	check("provider", eve.Token, id, http.StatusForbidden)
	check("legacy", alice.Token, id, http.StatusServiceUnavailable)
	check("provider", alice.Token, id, http.StatusServiceUnavailable)
	if _, err := registry.SetOwnership(ctx, "provider", eve.Tenant.ID, eve.User.ID, identity.VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	check("provider", alice.Token, id, http.StatusForbidden)
	if err := accountStore.Logout(eve.Token); err != nil {
		t.Fatal(err)
	}
	check("provider", eve.Token, id, http.StatusUnauthorized)
}
