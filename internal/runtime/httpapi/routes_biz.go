package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/services/usage"
)

// bizKeyContextKey is the request-context key carrying the authenticated
// business key for a biz-protected route.
type bizKeyContextKey struct{}
type bizKeyCurrentContextKey struct{}

// withBizKeyAuth wraps a handler with business-key authentication. The
// presented `Authorization: Bearer biz_xxx` is verified against the usage
// service; on success the resolved BizAPIKey is stored in the request context
// (via BizKeyFromContext) for downstream handlers.
//
// A Principal is attached as well, so the biz-key family stops being an identity
// hole in the model: the key's OWN whitelist (MCP servers, tools, models, budget)
// remains the authorization mechanism for these routes, but anything reading the
// caller's identity now sees one instead of "unknown".
//
// The principal deliberately holds NO entitlements, so any future gate that
// requires one denies it by default rather than inheriting the operator's
// capabilities.
func withBizKeyAuth(usageService *usage.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secret := extractProxyKeySecret(r)
		if !strings.HasPrefix(secret, usage.BizKeyPrefix) {
			writeError(w, http.StatusUnauthorized, fmt.Errorf("missing or invalid biz key"))
			return
		}
		key, err := usageService.AuthenticateBizKey(secret)
		if err != nil {
			writeError(w, http.StatusUnauthorized, err)
			return
		}
		ctx := context.WithValue(r.Context(), bizKeyContextKey{}, key)
		ctx = context.WithValue(ctx, bizKeyCurrentContextKey{}, func() bool {
			current, err := usageService.GetBizKey(key.ID)
			return err == nil && current != nil && current.Enabled && current.KeyHash == key.KeyHash && current.UpdatedAt.Equal(key.UpdatedAt)
		})
		ctx = WithPrincipal(ctx, bizKeyPrincipal(key))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// bizKeyPrincipal builds the Principal for an authenticated business key.
//
// UserID is the key id (not a human identity): a biz key is a machine credential
// the operator issued, and naming it as its own subject keeps audit entries
// honest instead of attributing the key's calls to the operator who created it.
//
// TenantID stays empty because BizAPIKey has no tenant binding yet (§3.1
// requires "key → 租户" eventually). Leaving it empty is the fail-safe reading:
// Authorize treats an unscoped non-operator principal as cross-tenant, so a key
// cannot reach tenant-scoped nodes by omission.
func bizKeyPrincipal(key *usage.BizAPIKey) identity.Principal {
	id := "biz-key"
	if key != nil && strings.TrimSpace(key.ID) != "" {
		id = key.ID
	}
	return identity.Principal{
		UserID:     id,
		Kind:       identity.KindBizKey,
		AuthMethod: AuthMethodBizKey,
	}
}

// BizKeyFromContext returns the authenticated business key stored by
// withBizKeyAuth, or nil if the route was not biz-authenticated.
func BizKeyFromContext(ctx context.Context) *usage.BizAPIKey {
	key, _ := ctx.Value(bizKeyContextKey{}).(*usage.BizAPIKey)
	return key
}

// registerBizRoutes registers the Agent Step Platform business-key admin API.
// These endpoints are admin-only (web-token protected), mirroring the usage
// key management surface in routes_usage.go. The backend service is needed by
// the M4 P1 migration endpoint (generates a template from a key's whitelist).
func registerBizRoutes(mux *http.ServeMux, protected func(http.Handler) http.Handler, usageService *usage.Service, service *backend.Service) {
	if usageService == nil {
		return
	}
	// Biz keys are the operator-issued credentials for the Agent Step Platform:
	// minted here, handed to a business system, and used to authenticate machine
	// callers on /v1/agent-steps and /v1/gateway. Creating, listing, DELETING or
	// REVEALING one is platform administration.
	//
	// Measured 2026-11-10 with a TENANT MEMBER's session, before this gate:
	//
	//	GET    /v1/biz/keys              -> 200 (the operator's key list)
	//	POST   /v1/biz/keys              -> 201 (created one)
	//	POST   /v1/biz/keys/{id}/reveal  -> 200 WITH THE PLAINTEXT SECRET
	//	DELETE /v1/biz/keys/{id}         -> 204, and the key was really gone
	//
	// So any signed-in user of any tenant could read, mint, reveal and destroy the
	// platform's machine credentials. Reveal is the sharpest edge: it returns the
	// plaintext, so the pin check it relies on protects nothing when the caller could
	// simply mint their own key instead.
	//
	// Node actors stay admitted, as on the other instance-wide surfaces: with a
	// remote node selected, the request is proxied to it.
	centerLocal := requireCenterLocalData(protected)
	mux.Handle("POST /v1/biz/keys", centerLocal(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req usage.BizKeyCreateRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		resp, err := usageService.CreateBizKey(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusCreated, resp)
	})))
	mux.Handle("GET /v1/biz/keys", centerLocal(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys, err := usageService.ListBizKeys()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, keys)
	})))
	mux.Handle("GET /v1/biz/keys/{id}", centerLocal(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, err := usageService.GetBizKey(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, http.StatusOK, key)
	})))
	mux.Handle("PATCH /v1/biz/keys/{id}", centerLocal(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req usage.BizKeyUpdateRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		key, err := usageService.UpdateBizKey(r.PathValue("id"), req)
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, http.StatusOK, key)
	})))
	mux.Handle("DELETE /v1/biz/keys/{id}", centerLocal(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := usageService.DeleteBizKey(r.PathValue("id")); err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})))
	mux.Handle("POST /v1/biz/keys/{id}/reset", centerLocal(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reset rotates the secret and returns the new plaintext exactly once
		// (mirrors /usage/keys/{id}/reset).
		resp, err := usageService.ResetBizKey(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})))
	mux.Handle("POST /v1/biz/keys/{id}/reveal", centerLocal(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reveal returns the plaintext secret after pin verification (bounded
		// wrong-pin attempts lock the reveal until a reset).
		var req usage.BizKeyRevealRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		resp, err := usageService.RevealBizKey(r.PathValue("id"), req)
		if err != nil {
			writeError(w, http.StatusForbidden, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})))
	mux.Handle("POST /v1/biz/keys/{id}/migrate-template", centerLocal(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// M4 P1 convergence: generate a template from the key's whitelist
		// fields (single source of truth), then pin the key to it. The
		// generated template is a normal user template so the admin can
		// refine it afterwards; the key's whitelist fields become the
		// override layer.
		if service == nil {
			writeError(w, http.StatusInternalServerError, fmt.Errorf("template service unavailable"))
			return
		}
		key, err := usageService.GetBizKey(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		if tid := strings.TrimSpace(key.TemplateID); tid != "" {
			writeError(w, http.StatusConflict, fmt.Errorf("key already pinned to template %q", tid))
			return
		}
		tpl := usage.TemplateFromBizKey(key)
		if err := service.SaveAgentTemplate(tpl); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		tid := tpl.ID
		updated, err := usageService.UpdateBizKey(key.ID, usage.BizKeyUpdateRequest{TemplateID: &tid})
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"template": tpl, "key": updated})
	})))
}
