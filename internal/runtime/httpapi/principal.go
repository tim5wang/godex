package httpapi

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/services/accounts"
	"github.com/tim5wang/godex/internal/services/relay"
)

// legacyNodeProxyMatches counts requests that authenticated with the CENTER-WIDE
// nk_ credential rather than a per-node one.
//
// It exists because the per-node migration needs a completion criterion it can
// actually measure. The design says "clear the global value once no node still
// uses it", but before this counter the legacy branch was silent — there was no
// way to tell a converged center from one the old token still drives, and
// clearing on that guess would take every not-yet-migrated node offline. Kept as
// a counter (not just a log) so a test can assert the transitions, and exported
// so a future status endpoint can surface it without re-deriving anything.
var legacyNodeProxyMatches atomic.Int64

// NodeProxyLegacyMatchCount reports how many requests have used the center-wide
// nk_ credential since this process started.
//
// Zero is the precondition for retiring that credential (migration plan §4/§6
// P4a). A non-zero value names a deployment that still has nodes on the old path.
//
// Today an operator reads the progress from the journal, where each match logs a
// WARN with this running count; nothing exposes the number over HTTP yet.
func NodeProxyLegacyMatchCount() int64 { return legacyNodeProxyMatches.Load() }

// recordLegacyNodeProxyMatch counts and reports one legacy match.
//
// The volume is bounded by design: a legacy hit requires presenting the
// center-wide value, so only nodes that have not rotated yet can produce one, at
// their poll cadence — not once per proxied request. Logging each hit is
// therefore affordable, and it is what makes "has this deployment converged?"
// answerable from the journal.
func recordLegacyNodeProxyMatch() {
	n := legacyNodeProxyMatches.Add(1)
	logger.Warnf("node proxy credential: request authenticated with the legacy center-wide nk_ (count=%d); "+
		"a node has not rotated to its per-node credential yet", n)
}

// Auth method labels recorded on the resolved Principal. They are what the
// audit trail shows, so they name the credential, not the route.
const (
	AuthMethodWebToken       = "web_token"
	AuthMethodNodeProxyToken = "node_proxy_token"
	AuthMethodRelayTrust     = "relay_trust"
	// AuthMethodBizKey is a machine credential issued by the operator for the
	// Agent Step Platform surface. Recorded so audit entries name the key rather
	// than implying a human caller.
	AuthMethodBizKey = "biz_key"
	// AuthMethodProxyKey is a gdx_ usage-gateway key. Recorded for the same
	// reason as the biz key: so the audit entry names the credential instead of
	// leaving the caller anonymous.
	AuthMethodProxyKey = "proxy_key"
	// AuthMethodWatch is a paired watch device credential. Same reason again:
	// name the device rather than record an anonymous caller.
	AuthMethodWatch = "watch_device"
	// AuthMethodSession is a browser/app login session (email + password). Recorded
	// so the audit trail distinguishes a signed-in person from the shared web token,
	// which grants a very different set of capabilities.
	AuthMethodSession = "session"
)

// principalContextKey carries the authenticated Principal down the handler
// chain (design §3.2). Unexported so only this package can populate it — a
// handler must not be able to install its own identity.
type principalContextKey struct{}

// WithPrincipal attaches the authenticated principal to ctx.
func WithPrincipal(ctx context.Context, principal identity.Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, principal)
}

// PrincipalFromContext returns the principal attached by withPrincipalAuth, or
// ok=false when the route was not behind that middleware.
func PrincipalFromContext(ctx context.Context) (identity.Principal, bool) {
	principal, ok := ctx.Value(principalContextKey{}).(identity.Principal)
	return principal, ok
}

// withPrincipalAuth wraps an auth middleware so that, on the requests that auth
// already allowed, the caller's identity is attached to the context before the
// handler runs.
//
// Deliberately layered this way: `next` performs the allow/deny decision and
// this only *records* who was let in. Classification therefore cannot widen
// access — a bug here yields a wrong audit entry, not an unauthorized request.
// The handler runs only if `next` invoked it, which is why the principal is
// always present downstream of a protected route.
func withPrincipalAuth(next func(http.Handler) http.Handler, principalFor func(*http.Request) identity.Principal) func(http.Handler) http.Handler {
	return func(handler http.Handler) http.Handler {
		return next(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal := principalFor(r)
			ctx := memory.WithOwner(WithPrincipal(r.Context(), principal), memory.Owner{TenantID: principal.TenantID, UserID: principal.UserID})
			handler.ServeHTTP(w, r.WithContext(ctx))
		}))
	}
}

// nodeProxyMatch is the outcome of resolving a presented nk_ credential.
//
// A bare "matched / not matched" is not enough to describe the caller: a
// per-node token names the node it was issued to (and therefore that node's
// tenant), while the center-wide legacy token names nobody. Carrying the
// distinction here is what lets classification attach a real identity instead
// of the placeholder "relay-node".
type nodeProxyMatch struct {
	Matched bool
	// NodeID and TenantID are set only for a per-node token. The legacy
	// center-wide token has no node behind it, so both stay empty.
	NodeID   string
	TenantID string
	// Legacy records that the center-wide token matched. Kept so a caller can
	// tell "this node has converged" from "this node is still on the old value".
	Legacy bool
}

// bearerValue returns the credential presented in the Authorization header, or
// "" when the header is absent or not a bearer.
//
// Deliberately narrower than extractProxyKeySecret: the nk_ credential is only
// ever read from the Authorization header. Accepting it via x-api-key as well
// would widen where a machine credential is honoured for no benefit, so the two
// helpers are kept separate rather than reusing the broader one.
func bearerValue(r *http.Request) string {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(strings.ToLower(header), "bearer ") {
		return ""
	}
	return strings.TrimSpace(header[len("Bearer "):])
}

// AuthenticateResourceRelay verifies the human bearer for a scoped resource hop.
func AuthenticateResourceRelay(r *http.Request, manager *config.Manager, accountsService *accounts.Service) (identity.Principal, bool) {
	token := bearerValue(r)
	if token != "" && token == strings.TrimSpace(manager.Current().WebToken) {
		return operatorPrincipal(), true
	}
	if accountsService != nil {
		return accountsService.Authenticate(token)
	}
	return identity.Principal{}, false
}

// resolveNodeProxyToken decides whether the request presents a valid nk_
// credential, and whose it is.
//
// Per-node is consulted FIRST, then the center-wide value. Both are valid during
// the migration (design §9 R2), and a credential that names a node is strictly
// more informative, so a node's own token must not be shadowed by the legacy
// one.
//
// This is the single implementation behind both the authenticator
// (nodeProxyTokenChecker) and the classifier (via principalForRequest). Splitting
// them is how "was this credential accepted?" and "whose was it?" would drift
// apart.
func resolveNodeProxyToken(r *http.Request, legacyToken string, lookup nodeProxyTokenLookup) nodeProxyMatch {
	cred := bearerValue(r)
	// Every nk_ credential is minted with this prefix (relay.GenerateNodeProxyToken),
	// and the center-wide legacy value has it too. Checking it first keeps ordinary
	// web-token traffic from hashing and scanning the registry on every request.
	if cred == "" || !strings.HasPrefix(cred, "nk_") {
		return nodeProxyMatch{}
	}
	if lookup != nil {
		if node, ok := lookup.NodeByProxyTokenHash(relay.HashCredential(cred)); ok {
			return nodeProxyMatch{Matched: true, NodeID: node.ID, TenantID: node.TenantID}
		}
	}
	legacyToken = strings.TrimSpace(legacyToken)
	if legacyToken != "" && cred == legacyToken {
		return nodeProxyMatch{Matched: true, Legacy: true}
	}
	return nodeProxyMatch{}
}

// classifyPrincipal maps a request that has ALREADY passed authentication onto
// a Principal.
//
// Pure (no manager/HTTP side effects) so the capability boundaries that matter
// are directly testable. Credential matching happens in resolveNodeProxyToken;
// this only consumes the verdict, plus the request the session resolver needs.
//
// Order is significant, and in two ways:
//
//  1. a node-originated credential must be classified before the operator
//     default, otherwise a node would inherit the center operator's capabilities;
//  2. a session token must ALSO be classified before the operator default —
//     otherwise every signed-in tenant user would be classified as the platform
//     superadmin. That is a privilege escalation, not a display bug, which is why
//     the session resolver is consulted before the default rather than after.
func classifyPrincipal(r *http.Request, nodeProxy nodeProxyMatch, trustedRelay bool, session func(*http.Request) (identity.Principal, bool)) identity.Principal {
	if trustedRelay {
		// A forward over this node's own authenticated relay channel. The center
		// may have asserted WHOSE request this is (VouchIdentityHeader, set from
		// the identity IT authenticated); honour it so per-owner surfaces resolve
		// the real user rather than collapsing every remote caller onto the
		// placeholder. No vouch — or a malformed one — keeps the placeholder,
		// which owns nothing: an un-attributable caller gets an empty per-owner
		// surface instead of someone else's data.
		//
		// Kind stays KindNode: the vouch conveys ownership, not extra authority, so
		// naming a user must not widen any capability gate (it must not, for
		// instance, hand the caller center execution).
		principal := identity.Principal{
			UserID:       "relay-node",
			Kind:         identity.KindNode,
			Entitlements: identity.NormalizeEntitlements([]string{identity.EntitlementRelayOnly}),
			AuthMethod:   AuthMethodRelayTrust,
		}
		if vouch, ok := relay.DecodeVouch(r.Header.Get(relay.VouchIdentityHeader)); ok {
			principal.TenantID = vouch.TenantID
			principal.UserID = vouch.UserID
		}
		return principal
	}
	if nodeProxy.Matched {
		// The restricted nk_ credential is what a joined node presents. It is
		// explicitly NOT the operator: granting it center_execution would mean
		// one compromised node could run agents on the center, which is exactly
		// the boundary the nk_ token exists to draw.
		//
		// A per-node token additionally names its node and tenant, so the node's
		// identity is the node itself rather than a placeholder. The legacy
		// center-wide token has no node behind it and keeps the historical
		// placeholder id with an empty tenant — which is exactly what preserves
		// single-tenant behaviour for nodes that have not converged yet.
		userID := "relay-node"
		if nodeProxy.NodeID != "" {
			userID = nodeProxy.NodeID
		}
		return identity.Principal{
			TenantID:     nodeProxy.TenantID,
			UserID:       userID,
			Kind:         identity.KindNode,
			Entitlements: identity.NormalizeEntitlements([]string{identity.EntitlementRelayOnly}),
			AuthMethod:   AuthMethodNodeProxyToken,
		}
	}
	if session != nil {
		if principal, ok := session(r); ok {
			return principal
		}
	}
	// Single-tenant default (decision ⑨): the holder of the single web token IS
	// the platform superadmin, and is the only principal that may execute an
	// agent on the center. This preserves today's single-operator behaviour
	// exactly; multi-tenant sign-in replaces this branch with a real lookup.
	return operatorPrincipal()
}

// operatorPrincipal is the principal for the single web-token holder.
//
// Extracted because three authentication paths converge on "the operator
// presented the web token": the header path (classifyPrincipal), the
// query-parameter path used by WebSocket/iframe clients, and the preview cookie.
// Keeping one constructor means the capability set cannot drift between them — a
// drift here would silently grant or remove center execution on one entry point
// only, which is exactly the kind of bug that is invisible until it matters.
func operatorPrincipal() identity.Principal {
	return identity.Principal{
		UserID:       "local-operator",
		PlatformRole: identity.RolePlatformAdmin,
		Kind:         identity.KindPlatform,
		Entitlements: identity.NormalizeEntitlements([]string{
			identity.EntitlementCenterExecution,
			identity.EntitlementRelayOnly,
		}),
		AuthMethod: AuthMethodWebToken,
	}
}

// principalForRequest builds the classifier bound to this instance's config.
//
// The relay-trust and node-proxy checkers are the same functions the auth
// middleware uses, so "was this credential accepted?" has one implementation.
//
// session resolves a login-session token, or nil when multi-tenant sign-in is not
// wired (single-tenant nodes, the relay proxy). Passing it here rather than
// checking sessions elsewhere keeps "who is calling?" in exactly one function.
func principalForRequest(manager *config.Manager, relayTrust func(*http.Request) bool, lookup nodeProxyTokenLookup, session func(*http.Request) (identity.Principal, bool)) func(*http.Request) identity.Principal {
	return func(r *http.Request) identity.Principal {
		cfg := manager.Current()
		trustedRelay := relayTrust != nil && relayTrust(r)
		match := resolveNodeProxyToken(r, strings.TrimSpace(cfg.Control.NodeProxyToken), lookup)
		if match.Legacy {
			recordLegacyNodeProxyMatch()
		}
		return classifyPrincipal(r, match, trustedRelay, session)
	}
}

// NewPrincipalResolver returns a resolver that maps an already-authenticated
// request onto its Principal, using this instance's relay-trust and node-proxy
// checkers.
//
// Exported for the center's relay proxy, which lives in internal/services/relay
// and therefore cannot import this package (httpapi imports relay). Resolving
// identity in one place keeps the relay path and the HTTP path from drifting on
// questions like "is the nk_ credential the operator?" (it is not).
//
// The session resolver is part of the same call for a security reason, not just
// for tidiness: classification falls through to the platform operator when no
// checker claims the request, so a caller that ACCEPTS a session token but
// resolves without this resolver would classify every signed-in tenant user as
// the superadmin. Accepting the credential and naming it must therefore be wired
// together, which is why this is one constructor rather than two knobs.
func NewPrincipalResolver(manager *config.Manager, accountsService *accounts.Service, lookup nodeProxyTokenLookup) func(*http.Request) identity.Principal {
	return principalForRequest(manager, relayTrustChecker(manager), lookup, sessionPrincipal(accountsService))
}

// NodeProxyTokenLookupFrom extracts the per-node nk_ resolver from a control
// registry, or nil when the registry cannot resolve per-node tokens.
//
// Type assertion rather than a method on controlNodeRegistry: the interface is
// implemented by test fakes and by narrow wrappers that have no business
// carrying node-credential lookup, and the established pattern here (see
// nodeOverviewProvider) is to detect optional capabilities rather than widen the
// interface for every implementer.
//
// A nil result is safe during the migration: resolveNodeProxyToken then falls
// back to the center-wide value, which is exactly the pre-migration behaviour.
func NodeProxyTokenLookupFrom(registry controlNodeRegistry) nodeProxyTokenLookup {
	if lookup, ok := registry.(nodeProxyTokenLookup); ok {
		return lookup
	}
	return nil
}

// NewSessionTokenChecker exposes the login-session credential check for callers
// outside this package.
//
// cmd/godex's relay proxy gate needs the same answer to "is this a valid login
// session?", and duplicating the check there would let the two paths drift: one
// accepting a token the other rejects turns a working sign-in into an
// intermittent 401 that depends on which surface the request happened to hit.
func NewSessionTokenChecker(accountsService *accounts.Service) func(*http.Request) bool {
	return sessionTokenChecker(accountsService)
}

// sessionTokenChecker accepts a valid login-session token as an authentication
// credential, for use as an additional checker in withBearerAuthProvider.
//
// It only decides "may this request in?"; the identity it yields is resolved by
// sessionPrincipal via classifyPrincipal. Both consult the same service, so a
// token cannot be accepted by one and unrecognized by the other.
func sessionTokenChecker(accountsService *accounts.Service) func(*http.Request) bool {
	if accountsService == nil {
		return nil
	}
	return func(r *http.Request) bool {
		_, ok := accountsService.Authenticate(extractProxyKeySecret(r))
		return ok
	}
}

// sessionPrincipal resolves a login-session token into its Principal.
//
// Returns ok=false for anything that is not a valid session, which lets
// classifyPrincipal fall through to its other branches.
func sessionPrincipal(accountsService *accounts.Service) func(*http.Request) (identity.Principal, bool) {
	if accountsService == nil {
		return nil
	}
	return func(r *http.Request) (identity.Principal, bool) {
		return accountsService.Authenticate(extractProxyKeySecret(r))
	}
}
