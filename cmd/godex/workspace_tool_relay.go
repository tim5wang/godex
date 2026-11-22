package main

import (
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/runtime/httpapi"
	"github.com/tim5wang/godex/internal/services/accounts"
	"github.com/tim5wang/godex/internal/services/noderegistry"
	"github.com/tim5wang/godex/internal/services/relay"
)

func registerWorkspaceToolRelay(root *http.ServeMux, proxy *relay.ProxyHandler, manager *config.Manager, registry nodeGetter, policy identity.Policy, accountStore *accounts.Service) {
	policy.DelegatedRead = nil
	handler := proxy.WorkspaceToolHandler(func(r *http.Request, id string) (identity.Decision, int) {
		actor, ok := httpapi.AuthenticateResourceRelay(r, manager, accountStore)
		if !ok {
			return identity.Decision{}, http.StatusUnauthorized
		}
		callID, err := uuid.Parse(r.Header.Get(protocol.WorkspaceToolCallIDHeader))
		if err != nil || callID == uuid.Nil || r.ContentLength != 0 || r.URL.RawQuery != "" {
			return identity.Decision{}, http.StatusBadRequest
		}
		node, err := registry.Get(r.Context(), id)
		if err != nil {
			return identity.Decision{}, http.StatusNotFound
		}
		ref := node.NodeRef()
		decision := policy.Authorize(actor, ref)
		// Tenant visibility covers node discovery. Exports require the node owner.
		decision.Allowed = decision.Allowed && (ref.TenantID == "" || decision.UserID == strings.TrimSpace(ref.OwnerUserID))
		logger.Infof("workspace tool relay: call_id=%s method=%s target=%q actor=%q tenant=%q allowed=%t",
			callID, r.Method, id, actor.UserID, actor.TenantID, decision.Allowed)
		if !decision.Allowed {
			return decision, http.StatusForbidden
		}
		if !slices.Contains(node.Capabilities, noderegistry.CapabilityWorkspaceTool) {
			return decision, http.StatusServiceUnavailable
		}
		return decision, 0
	})
	route := "/control/nodes/{id}" + protocol.WorkspaceToolRoute
	noStore := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		handler.ServeHTTP(w, r)
	}
	root.HandleFunc("POST "+route, noStore)
	root.HandleFunc("GET "+route, noStore)
}
