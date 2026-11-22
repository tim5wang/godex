package httpapi

import (
	"net/http"
	"strings"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/services/accounts"
	"github.com/tim5wang/godex/internal/services/relay"
	"github.com/tim5wang/godex/internal/services/usage"
)

// AuthenticateProviderRelay verifies the human bearer at the center. Node and
// model credentials cannot stand in for a user's authority to route an attempt.
func AuthenticateProviderRelay(r *http.Request, manager *config.Manager, accountsService *accounts.Service) (identity.Principal, bool) {
	token := bearerValue(r)
	if token != "" && token == strings.TrimSpace(manager.Current().WebToken) {
		return operatorPrincipal(), true
	}
	if accountsService != nil {
		return accountsService.Authenticate(token)
	}
	return identity.Principal{}, false
}

func registerProviderRelayMessages(mux *http.ServeMux, manager *config.Manager, usageService *usage.Service) {
	trusted := relayTrustChecker(manager)
	mux.HandleFunc("POST "+protocol.RelayedProviderMessagesPath, func(w http.ResponseWriter, r *http.Request) {
		actor, ok := relay.DecodeVouch(r.Header.Get(relay.VouchIdentityHeader))
		if !trusted(r) || !ok {
			writeAnthropicError(w, http.StatusUnauthorized, "authentication_error", "Provider call requires a trusted relay actor.")
			return
		}
		if usageService == nil {
			writeAnthropicError(w, http.StatusServiceUnavailable, "unavailable", "Provider gateway not configured.")
			return
		}
		key, err := usageService.AuthenticateKey(strings.TrimSpace(r.Header.Get("X-Api-Key")))
		if err != nil {
			writeAnthropicError(w, http.StatusUnauthorized, "authentication_error", "Invalid model key.")
			return
		}
		if r.Header.Get(protocol.ProviderCallIDHeader) == "" {
			writeAnthropicError(w, http.StatusBadRequest, "invalid_request", "Provider call ID is required.")
			return
		}
		principal := identity.Principal{TenantID: actor.TenantID, UserID: actor.UserID, Kind: identity.KindNode, AuthMethod: AuthMethodRelayTrust}
		gunzipBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dispatchAnthropicMessages(w, r, usageService, manager, key)
		})).ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
	})
}
