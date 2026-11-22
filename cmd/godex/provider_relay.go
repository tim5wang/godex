package main

import (
	"net/http"
	"slices"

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

func registerProviderRelay(root *http.ServeMux, proxy *relay.ProxyHandler, manager *config.Manager, registry nodeGetter, policy identity.Policy, accountStore *accounts.Service) {
	// A tenant's delegated read grant cannot authorize a new billable operation.
	policy.DelegatedRead = nil
	root.Handle("POST /control/nodes/{id}/provider/v1/messages", proxy.ProviderHandler(func(r *http.Request, id string) (identity.Decision, int) {
		actor, ok := httpapi.AuthenticateResourceRelay(r, manager, accountStore)
		if !ok {
			return identity.Decision{}, http.StatusUnauthorized
		}
		callID, err := uuid.Parse(r.Header.Get(protocol.ProviderCallIDHeader))
		if err != nil {
			return identity.Decision{}, http.StatusBadRequest
		}
		node, err := registry.Get(r.Context(), id)
		if err != nil {
			return identity.Decision{}, http.StatusNotFound
		}
		decision := policy.Authorize(actor, node.NodeRef())
		logger.Infof("provider relay: call_id=%s attempt=1 target=%q actor=%q tenant=%q allowed=%t", callID, id, actor.UserID, actor.TenantID, decision.Allowed)
		if !decision.Allowed {
			return decision, http.StatusForbidden
		}
		if !slices.Contains(node.Capabilities, noderegistry.CapabilityProviderRelay) {
			return decision, http.StatusServiceUnavailable
		}
		return decision, 0
	}))
}
