package httpapi

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/llmcapture"
	"github.com/tim5wang/godex/internal/core/skill"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/services/accounts"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/services/codexnative"
	"github.com/tim5wang/godex/internal/services/commands"
	"github.com/tim5wang/godex/internal/services/metering"
	"github.com/tim5wang/godex/internal/services/noderegistry"
	"github.com/tim5wang/godex/internal/services/relay"
	"github.com/tim5wang/godex/internal/services/usage"
	"github.com/tim5wang/godex/internal/services/watchauth"
	"github.com/tim5wang/godex/internal/version"
)

// Dependencies is the explicit composition boundary for the HTTP runtime.
// Route packages still receive their narrow provider interfaces; this object
// prevents the process entrypoint from depending on constructor argument order.
type Dependencies struct {
	// CodexNative connects only to an existing, node-local shared runtime.
	// Injectable so tests never start a real Codex daemon or model request.
	CodexNative     *codexnative.Service
	Config          *config.Manager
	Backend         *backend.Service
	Channels        statusProvider
	WeixinAuth      weixinAuthProvider
	Cron            cronAutomationProvider
	Heartbeat       heartbeatAutomationProvider
	ServiceRuntime  serviceRuntimeProvider
	Usage           *usage.Service
	ControlRegistry controlNodeRegistry
	// LlmCapture optionally injects the LLM request/response capture sink. When
	// nil, NewHandlerWithDependencies creates one under the config StateDir so
	// the /llm-capture endpoints always work.
	LlmCapture *llmcapture.Capture
	// WatchAuth holds paired wrist devices. When nil it is created under the
	// config StateDir, so the watch pairing surface exists on every node without
	// requiring new configuration.
	WatchAuth *watchauth.Service
	// WatchTTS optionally injects the wrist speech-synthesis bridge (B7). When nil
	// it is built from the config, behind media.audio.voice_enabled — the same
	// switch the ASR bridge uses. Injectable so the route can be tested without a
	// running voice-engine.
	WatchTTS watchTTSProvider
	// WatchASR optionally injects the wrist transcription bridge (W9). Same rationale
	// as WatchTTS: injectable so the route's error mapping can be tested without a
	// running voice-engine.
	WatchASR watchASRProvider
	// CenterBridge optionally injects the local→center bridge. The watch surface
	// uses it to forward remote-control requests aimed at other nodes, so a wrist
	// paired with one node can drive every node the center can reach. Nil means
	// "no center configured", which the forwarder reports as a clear 503.
	CenterBridge *CenterBridge
	// WatchRelay optionally injects this instance's own node proxy handler, which
	// the watch surface reuses to reach other nodes. Preferred over CenterBridge
	// because that handler already implements the local-vs-center decision once —
	// including the case where THIS instance is the center and therefore has no
	// center_url to forward to.
	WatchRelay *WatchRelayHolder
	// Accounts holds tenants, users, memberships and login sessions (design §3.1).
	// When nil it is created under the config StateDir, so email+password sign-in
	// exists on every node without new configuration.
	Accounts *accounts.Service
	// Metering records forwarded-request counters for tenant reconciliation
	// (design §7). When nil the reconciliation routes answer 503; the proxy path
	// simply does not meter, which is why a missing store degrades rather than
	// refusing to start.
	Metering *metering.Service
	// FileCompletion optionally injects the editor's completion provider
	// (POST /files/completion). When nil, one backed by the backend LSP client is
	// created for this handler, shared by every request it serves — the pooled
	// clients own language-server PROCESSES, so constructing one per request would
	// spawn a server per keystroke. Injectable so tests can drive the route without
	// a real gopls.
	FileCompletion fileCompletionProvider
}

func NewHandler(
	manager *config.Manager,
	service *backend.Service,
	channels statusProvider,
	weixinAuth weixinAuthProvider,
	cronRuntime cronAutomationProvider,
	heartbeatRuntime heartbeatAutomationProvider,
	usageService *usage.Service,
) http.Handler {
	return NewHandlerWithDependencies(Dependencies{
		Config: manager, Backend: service, Channels: channels, WeixinAuth: weixinAuth,
		Cron: cronRuntime, Heartbeat: heartbeatRuntime, Usage: usageService,
	})
}

func NewHandlerWithRuntime(
	manager *config.Manager,
	service *backend.Service,
	channels statusProvider,
	weixinAuth weixinAuthProvider,
	cronRuntime cronAutomationProvider,
	heartbeatRuntime heartbeatAutomationProvider,
	serviceRuntime serviceRuntimeProvider,
	usageService *usage.Service,
	controlRegistries ...controlNodeRegistry,
) http.Handler {
	var controlRegistry controlNodeRegistry
	if len(controlRegistries) > 0 {
		controlRegistry = controlRegistries[0]
	}
	return NewHandlerWithDependencies(Dependencies{
		Config: manager, Backend: service, Channels: channels, WeixinAuth: weixinAuth,
		Cron: cronRuntime, Heartbeat: heartbeatRuntime, ServiceRuntime: serviceRuntime,
		Usage: usageService, ControlRegistry: controlRegistry,
	})
}

// NewHandlerWithDependencies builds the API surface from named runtime dependencies.
func NewHandlerWithDependencies(deps Dependencies) http.Handler {
	manager := deps.Config
	service := deps.Backend
	channels := deps.Channels
	weixinAuth := deps.WeixinAuth
	cronRuntime := deps.Cron
	heartbeatRuntime := deps.Heartbeat
	serviceRuntime := deps.ServiceRuntime
	usageService := deps.Usage
	meteringService := deps.Metering
	// One completion provider for the whole handler, because its client pool owns
	// language-server processes (see Dependencies.FileCompletion).
	fileCompletion := deps.FileCompletion
	if fileCompletion == nil {
		fileCompletion = newLSPCompletionProvider()
	}
	// Multi-tenant accounts (design §3.1). Created on demand so email+password
	// sign-in works out of the box; like the watch registry, a failure to open the
	// store must not take the whole API down, so it degrades to "sign-in disabled"
	// (the web token keeps working).
	accountsService := deps.Accounts
	if accountsService == nil && manager != nil {
		if created, err := accounts.New(manager.Current().StateDir); err == nil {
			// Same free-tier wiring as cmd/godex's store opener: an on-demand store must
			// not let a signup outrun the configured allowance. An INJECTED service is
			// left alone on purpose — its owner (a test, or an embedder) decides its own
			// defaults and this package should not overwrite them.
			created.SetFreeTierDefaults(manager.Current().WebFreeTierDefaults())
			accountsService = created
		}
	}
	// One policy instance for every NodeAccess seam in this process, carrying the
	// superadmin's tenant sharing switch (decision ④). Built here rather than inline
	// at each call site so the registry reads and the relay proxy cannot end up with
	// differently shaped policies.
	nodeAccessPolicy := NewNodeAccessPolicy(accountsService)
	mux := http.NewServeMux()
	// Plugin-contributed HTTP surfaces (P-A): mount every registered plugin
	// prefix; plugins activated later are mounted automatically via the
	// manager's route root.
	if service != nil {
		if pm := service.PluginManager(); pm != nil {
			pm.MountRoutes(mux)
		}
	}
	controlRegistry := deps.ControlRegistry
	// The registry object may also carry an observation store (relay.EventStore)
	// that serves aggregated node overviews; detect it by type assertion.
	var overviewProvider nodeOverviewProvider
	if deps.ControlRegistry != nil {
		if provider, ok := deps.ControlRegistry.(nodeOverviewProvider); ok {
			overviewProvider = provider
		}
	}
	mux.Handle("GET /meta", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := manager.Current()
		exec := cfg.Tools.Execution
		writeJSON(w, http.StatusOK, metaResponse{
			LeadName:        cfg.LeadName,
			Model:           cfg.Model,
			WorkspaceDir:    cfg.WorkspaceDir,
			AuthRequired:    strings.TrimSpace(cfg.WebToken) != "",
			AllowSelfSignup: selfSignupAllowed(manager, r),
			Version:         version.Current(),
			ExecutionMode:   exec.Mode,
			SSHTarget:       exec.SSHTarget,
			SSHWorkspace:    exec.SSHWorkspace,
			SSHOptions:      exec.SSHOptions,
			DockerImage:     exec.DockerImage,
			DockerNetwork:   exec.DockerNetwork,
			VoiceEnabled:    cfg.Media.Audio.VoiceEnabled,
		})
	}))
	// rejectProxiedAnonymous wraps both authenticated surfaces: with no web token
	// an anonymous caller IS the operator, so a proxied anonymous request must be
	// refused (design §5 — the case the startup guard cannot see, because a tunnel
	// or nginx makes the exposed instance look loopback).
	anonymousGuard := rejectProxiedAnonymous(manager)
	// The per-node nk_ resolver is threaded through both the authenticator and the
	// classifier so a credential that names a node is both ACCEPTED and NAMED by
	// one implementation. A nil lookup (registry cannot resolve per-node tokens)
	// degrades to the center-wide value, i.e. the pre-migration behaviour.
	nkLookup := NodeProxyTokenLookupFrom(controlRegistry)
	protected := anonymousGuard(withPrincipalAuth(withBearerAuthProvider(func() string {
		return manager.Current().WebToken
	}, relayTrustChecker(manager), sessionTokenChecker(accountsService)), principalForRequest(manager, relayTrustChecker(manager), nkLookup, sessionPrincipal(accountsService))))
	// nodeProxyRead protects the node proxy READ surface (node list / single
	// node / overview) that CenterBridge on joined nodes calls. It accepts the
	// full web token OR the restricted node proxy token (control.node_proxy_token,
	// nk_...) so a compromised node cannot touch config/sessions/files management
	// endpoints — it can only list nodes and read their overview.
	//
	// It also accepts a login session: this surface is what the Web UI's node
	// pages call, and a signed-in tenant user must be able to see (and, per
	// design §3.5, forward to) the nodes in their own tenant. Accepting the
	// credential is only safe together with sessionPrincipal below — the identity
	// would otherwise fall through to the platform operator, which is a privilege
	// escalation rather than a display detail.
	nodeProxyRead := anonymousGuard(withPrincipalAuth(withBearerAuthProvider(func() string {
		return manager.Current().WebToken
	}, relayTrustChecker(manager), nodeProxyTokenChecker(manager, nkLookup), sessionTokenChecker(accountsService)), principalForRequest(manager, relayTrustChecker(manager), nkLookup, sessionPrincipal(accountsService))))
	// centerLocal gates the surfaces whose DATA LIVES ON THIS INSTANCE (the flow
	// store, notes, durable memory, capture logs, cron jobs, templates, MCP /
	// provider config, packages) to the platform operator. Design §6 says the
	// center holds no tenant content, so under the chosen shape (2026-11-09:
	// multi-node platform multi-tenancy) these are the operator's own machine
	// state, not tenant data — see center_local_gate.go.
	//
	// Applied HERE, at the wiring, rather than per route inside each registrar:
	// passing it to a registrar gates that registrar's WHOLE surface in one line,
	// so a route added later cannot be forgotten. The per-route spelling is what
	// let the flow surface leak nineteen routes at once.
	//
	// Deliberately NOT applied to: /files, /git, /terminal, /control/sandbox,
	// /desktop, /voice, /browser, /preview (node-local data, reached through
	// /control/nodes/{id}/proxy and gated by NodeAccess — the correct multi-tenant
	// seam), /usage (node model traffic plus tenant-scoped relay metering), and
	// /config (gated per ITEM, see config_admin_gate.go).
	centerLocal := requireCenterLocalData(protected)
	registerAuthRoutes(mux, manager, accountsService, protected)
	registerAdminRoutes(mux, accountsService, controlRegistry, meteringService, protected)
	// Relay metering (design §7 basic tier). Tenant-scoped and operator-wide views
	// live in one file because they must agree on the window semantics.
	registerMeteringRoutes(mux, meteringService, protected)
	// Operating-access grants (design §3.6): the tenant's grant/revoke/audit view
	// and the operator's own view of what it may read.
	registerTenantDelegationRoutes(mux, accountsService, protected)
	// User centre (design §3.6): the caller's own account, sessions and sign-in
	// history. Self-scoped, so no platform gate applies.
	registerAccountRoutes(mux, accountsService, protected)
	// Member management (design §3.6): a tenant owner/admin manages their tenant,
	// the platform superadmin any tenant. One implementation, two actor paths.
	registerMemberRoutes(mux, accountsService, protected)
	registerConfigRoutes(mux, manager, protected)
	registerRuntimeServiceRoutes(mux, serviceRuntime, protected)
	registerSelfJoinRoute(mux, manager, protected)
	// Tenant enrolment (design §3.5): NOT behind `protected` — the one-time join
	// token is the credential. Requiring the web token as well would reintroduce
	// exactly the master-key-per-tenant problem this replaces.
	registerJoinRoute(mux, manager, controlRegistry, accountsService)
	// Tenant-side enrolment codes: a tenant admin issues codes for their OWN devices
	// without the center's web token, which is what makes "the same user on several
	// devices" self-service rather than operator-mediated.
	registerTenantJoinTokenRoutes(mux, controlRegistry, accountsService, protected)
	registerNodeProxyTokenRoute(mux, manager, protected, controlRegistry)
	registerSelfProxyCredentialRoute(mux, manager, controlRegistry)
	registerControlNodeRoutes(mux, controlRegistry, overviewProvider, protected, nodeProxyRead, nodeAccessPolicy, accountsService)
	registerProviderRoutes(mux, manager, centerLocal)

	registerChannelStatusRoute(mux, channels, protected)
	registerGatewayRoutes(mux, manager, service, usageService, protected, nkLookup)
	registerWorkspaceToolRelay(mux, manager)
	registerServiceCatalogRoutes(mux, service, centerLocal)
	registerPackageManagementRoutes(mux, service, centerLocal)
	registerPromptAndCommandRoutes(mux, service, centerLocal)
	registerPackageCatalogRoutes(mux, service, centerLocal)
	registerWeixinRoutes(mux, weixinAuth, protected)
	registerAutomationRoutes(mux, cronRuntime, heartbeatRuntime, centerLocal)
	registerMemoryRoutes(mux, service, centerLocal)
	registerNoteRoutes(mux, service, centerLocal)
	registerWorkContextRoutes(mux, service, protected)
	registerSessionRoutes(mux, service, protected)
	registerWorkflowRoutes(mux, service, protected)
	registerAgentTemplateRoutes(mux, service, centerLocal)
	registerACPAgentRoutes(mux, service, centerLocal)
	codexConnector := deps.CodexNative
	if codexConnector == nil {
		codexConnector = codexnative.New(codexnative.Options{})
	}
	registerCodexNativeRoutes(mux, codexConnector, centerLocal)
	registerSkillRoutes(mux, service, centerLocal)
	registerTurnRoutes(mux, manager, service, protected)
	registerSideQueryRoutes(mux, service, protected)
	registerUsageRoutes(mux, protected, usageService, manager)
	registerBizRoutes(mux, protected, usageService, service)
	registerStepRoutes(mux, usageService, service)
	registerStepTrackRoutes(mux, usageService, service)
	registerFlowGatewayRoutes(mux, usageService, service)
	registerFlowRoutes(mux, service, centerLocal)
	registerFlowSessionStreamRoute(mux, service, centerLocal, func() string { return manager.Current().WebToken })
	registerNodeLibraryRoutes(mux, service, centerLocal)
	registerMCPRoutes(mux, centerLocal, service.MCPManager())
	// Node-local surfaces. The premise that these are "reached through
	// /control/nodes/{id}/proxy and gated by NodeAccess" describes the PROXY path
	// only — and these routes are ALSO registered right here on the center's own
	// mux, where `protected` accepts a login session. Measured 2026-11-10 with a
	// tenant member's session: /control/sandbox/exec returned 200 and actually ran
	// the command, /files/list and /git/diff returned 200, /v1/terminal/* answered
	// 404 (reachable). So the center's own workspace was readable and its shell was
	// executable by any signed-in user of any tenant.
	//
	// The gate is the right shape for all of them because the intent is already
	// written on those routes ("the node's own web token OR the relay trust
	// header"): requireCenterLocalData admits exactly the platform operator and a
	// node acting for it, and refuses a login session. A node must stay admitted —
	// that relay-trust path is how the center drives a remote node's files/sandbox —
	// so plain requirePlatformAdmin would break remote operation.
	//
	// /preview is the one exception, and deliberately so: it carries its own auth
	// that accepts ONLY the web token (never a login session), so a tenant already
	// gets 401 there. It is left alone rather than wrapped, because the query-token
	// path iframes depend on installs the principal after that check and an outer
	// gate would 401 a legitimate iframe.
	registerFileRoutes(mux, centerLocal, manager, fileCompletion)
	registerSandboxRoutes(mux, manager, centerLocal)
	registerTerminalRoutes(mux, centerLocal)
	registerVoiceRoutes(mux, service, manager, centerLocal, func() string { return manager.Current().WebToken })
	registerBrowserFrameRoutes(mux, service, centerLocal, func() string { return manager.Current().WebToken })
	registerDesktopRoutes(mux, service, centerLocal)
	// Node-local remote-desktop probe (方案 C): whether this machine's own VNC
	// server is listening, and the credential release for an already-authorized
	// viewer. Mounted here rather than at the wiring site because it answers about
	// THIS machine and must sit behind the same centerLocal gate as /desktop.
	registerDesktopVNCRoutes(mux, centerLocal, manager)
	registerPreviewRoutes(mux, manager)
	registerGitRoutes(mux, centerLocal, manager)
	// Watch surface (wrist remote control). The device registry is created on
	// demand so pairing works out of the box; a failure to open it must not take
	// the whole API surface down, so it degrades to "pairing disabled".
	watchAuth := deps.WatchAuth
	if watchAuth == nil && manager != nil {
		if created, err := watchauth.New(watchStatePath(manager.Current().StateDir)); err == nil {
			watchAuth = created
		}
	}
	var watchASR watchASRProvider
	if manager != nil && manager.Current().Media.Audio.VoiceEnabled {
		watchASR = newWatchASRBridge(manager)
	}
	// An injected provider (tests) takes precedence over the config-derived one, so
	// the route can be driven without voice-engine running.
	if deps.WatchASR != nil {
		watchASR = deps.WatchASR
	}
	// B7: speech synthesis shares the same enable switch. Both are optional, and a
	// node with voice disabled must still serve the rest of the watch surface.
	// An injected provider (tests) takes precedence over the config-derived one.
	watchTTS := deps.WatchTTS
	if watchTTS == nil && manager != nil && manager.Current().Media.Audio.VoiceEnabled {
		watchTTS = newWatchTTSBridge(manager)
	}
	registerWatchRoutes(mux, manager, watchAuth, service, protected, controlRegistry, watchASR, watchTTS,
		deps.CenterBridge, relayTrustChecker(manager), selfNodeID(manager),
		deps.WatchRelay, func() string { return manager.Current().WebToken }, accountsService)
	capture := deps.LlmCapture
	if capture == nil {
		capture = llmcapture.New(llmcapture.Options{DumpDir: manager.Current().StateDir})
	}
	registerLlmCaptureRoutes(mux, capture, centerLocal)
	return withGzip(mux)
}

// watchStatePath returns the on-disk location of the paired-watch registry.
// It follows the existing stateDir-bound layout (see noderegistry paths) so a
// node's watch pairings travel with the rest of its state.
func watchStatePath(stateDir string) string {
	return filepath.Join(stateDir, "watch", "devices.json")
}

// selfNodeID resolves this instance's own node id.
//
// Mirrors relayTrustChecker: the configured control.node_id wins, otherwise the
// persisted auto-generated id is used. The watch surface needs it to mark which
// entry of the device list is the machine the wrist is paired with, because that
// list carries real node ids while the node's own sessions are labelled "local".
// Returns "" when neither source is available; callers then omit the flag rather
// than mislabelling a peer as self.
func selfNodeID(manager *config.Manager) string {
	if manager == nil {
		return ""
	}
	cfg := manager.Current()
	if id := strings.TrimSpace(cfg.Control.NodeID); id != "" {
		return id
	}
	if id, err := noderegistry.EnsureNodeID(cfg.StateDir, ""); err == nil {
		return id
	}
	return ""
}

// gzipResponseWriter compresses responses when the client accepts gzip.
// SSE streams are passed through uncompressed (they need streaming flushes),
// as are range requests (compressing would break byte serving).
type gzipResponseWriter struct {
	http.ResponseWriter
	gz       *gzip.Writer
	compress bool
	written  bool
}

func (g *gzipResponseWriter) WriteHeader(status int) {
	if g.written {
		return
	}
	g.written = true
	ct := g.Header().Get("Content-Type")
	if g.Header().Get("Content-Encoding") == "" && !strings.HasPrefix(strings.ToLower(ct), "text/event-stream") {
		g.Header().Del("Content-Length")
		g.Header().Set("Content-Encoding", "gzip")
		g.Header().Add("Vary", "Accept-Encoding")
		g.compress = true
	}
	g.ResponseWriter.WriteHeader(status)
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	if !g.written {
		g.WriteHeader(http.StatusOK)
	}
	if g.compress {
		return g.gz.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

func (g *gzipResponseWriter) Flush() {
	if g.written && g.compress {
		_ = g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *gzipResponseWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

// withGzip wraps a handler with on-the-fly gzip compression for clients that
// advertise Accept-Encoding: gzip.
// WebSocket Upgrade 请求必须原样透传：gzipResponseWriter 不支持 http.Hijacker，
// 包装后 gorilla/websocket 升级必然失败（浏览器握手带 Accept-Encoding: gzip → 500）。
//
// File downloads are exempt for a different reason: gzipResponseWriter DELETES
// Content-Length, so a transfer that dies mid-file would arrive as a short body with
// no declared size — indistinguishable from a complete one, and Content-Range (when
// the client resumes) would not match the bytes on the wire. Leaving the file body
// uncompressed keeps ServeContent's length/range contract intact.
func withGzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWebSocketUpgrade(r) ||
			r.URL.Path == relay.FileDownloadPath ||
			r.Header.Get("Range") != "" ||
			!strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		gz := gzip.NewWriter(w)
		defer gz.Close()
		next.ServeHTTP(&gzipResponseWriter{ResponseWriter: w, gz: gz}, r)
	})
}

// isWebSocketUpgrade 判断是否为 WebSocket 升级请求（Connection: Upgrade + Upgrade: websocket）。
func isWebSocketUpgrade(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") &&
		strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// handleAnthropicWebTokenMessages handles POST /v1/messages requests with web token auth.
// This is used by clients like pi that use ANTHROPIC_BASE_URL pointing to godex.
//
// Unlike the previous implementation, which routed the request to the
// godex AI agent backend (a different product surface that does not
// support streaming, tool calls, or extended thinking), this version
// treats the web token as an admin-level identity and dispatches the
// request through the same Anthropic LLM gateway the proxy-key path
// uses. The admin is implicitly allowed to invoke any model mapping,
// and the budget is treated as unlimited (BudgetCredits == 0 maps to
// the "unlimited" branch in usage.Service.CheckBudget). This makes
// the web-token path a drop-in for Pi and other Anthropic SDK
// clients that configure the web token instead of a gdx_ proxy key.
func handleAnthropicWebTokenMessages(w http.ResponseWriter, r *http.Request, usageService *usage.Service, manager *config.Manager) {
	// Synthesise a virtual "admin" key. We never persist this row;
	// the dispatcher only reads AllowedModels / BudgetCredits /
	// Enabled, and the absence of those fields means "use defaults".
	adminKey := &usage.ProxyAPIKey{
		ID:        "system:web_token",
		Name:      "Web Token Admin",
		KeyPrefix: "web_token",
		Enabled:   true,
		// AllowedModels is nil: the dispatcher treats nil as
		// "allow every model".
		// BudgetCredits is 0: CheckBudget treats 0 as
		// unlimited (the existing contract; see
		// service.CheckBudget in services/usage/service.go).
	}
	dispatchAnthropicMessages(w, r, usageService, manager, adminKey)
}

// anthropicMessagesToText converts Anthropic message format to plain text.
// Retained because the legacy agent-backend path used it; the LLM
// gateway path doesn't need a string projection, but we keep the
// helper exported for the few call sites that still want to dump an
// Anthropic conversation to a single string (e.g. the route-time
// debug log). The conversion is deliberately lossy — it concatenates
// text blocks and drops images / tool_use / tool_result / thinking —
// because the only consumer is the agent backend's text-only prompt.
func anthropicMessagesToText(messages []anthropicMessage) string {
	var parts []string
	for _, msg := range messages {
		for _, block := range msg.Content {
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// collectAnthropicResponse waits for the agent response.
func collectAnthropicResponse(ctx context.Context, service *backend.Service, sessionID, turnID string) (string, error) {
	eventCh := make(chan events.Event, 128)
	unsubscribe, err := service.AttachSink(sessionID, events.SinkFunc(func(event events.Event) {
		select {
		case <-ctx.Done():
		case eventCh <- event:
		default:
		}
	}))
	if err != nil {
		return "", err
	}
	defer unsubscribe()

	var builder strings.Builder
	for {
		select {
		case <-ctx.Done():
			return builder.String(), ctx.Err()
		case event := <-eventCh:
			if event.TurnID != turnID {
				continue
			}
			switch event.Type {
			case events.EventAssistantTextDelta:
				if payload, ok := event.Payload.(events.TextPayload); ok {
					builder.WriteString(payload.Text)
				}
			case events.EventErrorRaised:
				if payload, ok := event.Payload.(events.NoticePayload); ok {
					return builder.String(), fmt.Errorf("error: %s", payload.Message)
				}
			case events.EventTurnCompleted:
				return builder.String(), nil
			}
		}
	}
}

// ---- Usage Gateway Chat Completions ----
// withBearerAuthProvider wraps a handler with web-token auth. When relayTrust
// checkers are supplied, a request carrying a valid relay-channel trust header
// (signed with this instance's own node credential) is allowed without the
// web token — this is what lets the center proxy forward remote operations
// (chat/terminal/files) to a node that has its own web token configured.
func withBearerAuthProvider(token func() string, relayTrust ...func(*http.Request) bool) func(http.Handler) http.Handler {
	return func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, trust := range relayTrust {
				if trust != nil && trust(r) {
					handler.ServeHTTP(w, r)
					return
				}
			}
			if strings.TrimSpace(token()) == "" {
				handler.ServeHTTP(w, r)
				return
			}
			if !bearerAuthorized(r, token()) {
				writeError(w, http.StatusUnauthorized, fmt.Errorf("missing or invalid bearer token"))
				return
			}
			handler.ServeHTTP(w, r)
		})
	}
}

// NewNodeProxyTokenChecker exposes the node-proxy credential check for callers
// outside this package.
//
// cmd/godex's proxy/forward gate needs the same answer to "is this a node
// credential?", and it is a DIFFERENT gate from the read surface above
// (nodeProxyRead). Wiring only the read surface left a rotated node able to list
// nodes (200) while its own bridge proxy path answered 401 — healthy-looking on
// one URL and cut off on the one it actually uses.
func NewNodeProxyTokenChecker(manager *config.Manager, lookup nodeProxyTokenLookup) func(*http.Request) bool {
	return nodeProxyTokenChecker(manager, lookup)
}

// nodeProxyTokenChecker accepts requests carrying a node proxy credential as the
// Bearer credential: a per-node nk_ token, or (during the migration) the
// center-wide legacy value in control.node_proxy_token. Joined nodes present
// this when they read the node list / overview through the center bridge; it
// grants read-only access to the node registry surface and nothing else
// (config / sessions / files stay behind the full web token).
//
// Delegates the decision to resolveNodeProxyToken, the same function the
// classifier uses, so "this credential was accepted" and "whose credential was
// it" cannot drift apart.
func nodeProxyTokenChecker(manager *config.Manager, lookup nodeProxyTokenLookup) func(*http.Request) bool {
	return func(r *http.Request) bool {
		legacy := strings.TrimSpace(manager.Current().Control.NodeProxyToken)
		return resolveNodeProxyToken(r, legacy, lookup).Matched
	}
}

// relayTrustChecker returns a request checker that accepts requests carrying a
// valid X-Godex-Relay-Trusted header signed with this instance's own node
// credential (control.credential + node id). Only the node-side relay agent,
// which holds the credential, can produce a matching signature, so a forged
// header from an unauthorized client is rejected. Instances without a control
// credential configured (pure centers) never trust the header.
func relayTrustChecker(manager *config.Manager) func(*http.Request) bool {
	return func(r *http.Request) bool {
		value := strings.TrimSpace(r.Header.Get(relay.RelayTrustHeader))
		if value == "" {
			return false
		}
		cfg := manager.Current()
		credential := strings.TrimSpace(cfg.Control.Credential)
		if credential == "" {
			return false
		}
		nodeID := strings.TrimSpace(cfg.Control.NodeID)
		if nodeID == "" {
			// Fall back to the persisted auto-generated id.
			if id, err := noderegistry.EnsureNodeID(cfg.StateDir, ""); err == nil {
				nodeID = id
			}
		}
		if nodeID == "" {
			return false
		}
		return relay.ValidateRelayTrust(value, nodeID, credential)
	}
}

// extractProxyKeySecret returns the presented proxy key from whichever
// header the client used, or "" if neither header carries a non-empty
// value. It accepts both Authorization: Bearer <secret> (OpenAI-style
// clients) and x-api-key: <secret> (Anthropic SDK style; required for
// clients such as Pi that send the proxy key without the Bearer prefix).
func extractProxyKeySecret(r *http.Request) string {
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		// Strip optional "Bearer " (case-insensitive) and surrounding whitespace.
		lower := strings.ToLower(auth)
		if strings.HasPrefix(lower, "bearer ") {
			return strings.TrimSpace(auth[len("bearer "):])
		}
		return auth
	}
	if key := strings.TrimSpace(r.Header.Get("x-api-key")); key != "" {
		return key
	}
	return ""
}

func bearerAuthorized(r *http.Request, token string) bool {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" {
		return false
	}
	if !strings.HasPrefix(strings.ToLower(header), "bearer ") {
		return false
	}
	return strings.TrimSpace(header[len("Bearer "):]) == token
}

func decodeJSON(r *http.Request, dest interface{}) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	if r.ContentLength == 0 {
		return nil
	}
	return json.NewDecoder(r.Body).Decode(dest)
}

// gunzipReadCloser wraps a gzip.Reader over the original request body and
// closes both when done (closed body streams must not leak).
type gunzipReadCloser struct {
	*gzip.Reader
	closer io.Closer
}

func (g *gunzipReadCloser) Close() error {
	_ = g.Reader.Close()
	return g.closer.Close()
}

// gunzipBody transparently decompresses a gzip Content-Encoding request body
// (as sent by a godex client with request_gzip enabled) so downstream handlers
// read plain JSON. The Content-Encoding header is stripped so handlers never
// double-decode; the body is treated as chunked (ContentLength unknown) since
// the compressed length differs from the uncompressed one.
func gunzipBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(strings.TrimSpace(r.Header.Get("Content-Encoding")), "gzip") {
			if zr, err := gzip.NewReader(r.Body); err == nil {
				r.Body = &gunzipReadCloser{Reader: zr, closer: r.Body}
				r.Header.Del("Content-Encoding")
				r.ContentLength = -1
			}
		}
		next.ServeHTTP(w, r)
	})
}

func decodeJSONAllowEmpty(r *http.Request, dest interface{}) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	if r.ContentLength == 0 {
		return nil
	}
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(dest); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	return nil
}

func normalizeCommandRequest(req commandRequest) (commands.Command, error) {
	if strings.TrimSpace(req.Command) != "" {
		if cmd, ok := commands.Parse(req.Command); ok {
			cmd.Metadata = cloneStringMap(req.Metadata)
			return cmd, nil
		}
		return commands.Command{}, fmt.Errorf("invalid command: %s", req.Command)
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return commands.Command{}, fmt.Errorf("missing command")
	}
	return commands.Command{
		Name:     strings.ToLower(strings.TrimPrefix(name, "/")),
		Args:     append([]string{}, req.Args...),
		Raw:      "/" + strings.ToLower(strings.TrimPrefix(name, "/")),
		Metadata: cloneStringMap(req.Metadata),
	}, nil
}

func cloneStringMap(value map[string]string) map[string]string {
	if len(value) == 0 {
		return nil
	}
	out := make(map[string]string, len(value))
	for key, item := range value {
		out[key] = item
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, value interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func statusForSessionError(err error) int {
	if err == nil {
		return http.StatusOK
	}
	if errors.Is(err, backend.ErrSessionNotFound) || errors.Is(err, backend.ErrAttachmentNotFound) || errors.Is(err, agent.ErrDurableSubagentNotFound) {
		return http.StatusNotFound
	}
	if errors.Is(err, backend.ErrTurnNotFound) {
		return http.StatusNotFound
	}
	if errors.Is(err, backend.ErrTurnNotRetryable) {
		return http.StatusConflict
	}
	if errors.Is(err, backend.ErrTurnNotResumable) || errors.Is(err, backend.ErrReplayCursorExpired) {
		return http.StatusConflict
	}
	if errors.Is(err, backend.ErrSessionBusy) {
		return http.StatusConflict
	}
	if errors.Is(err, backend.ErrSessionCorrupt) {
		return http.StatusConflict
	}
	if errors.Is(err, skill.ErrSkillNotFound) {
		return http.StatusNotFound
	}
	if errors.Is(err, skill.ErrSkillInvalidRequest) {
		return http.StatusBadRequest
	}
	if errors.Is(err, backend.ErrInvalidWorkspaceDir) || errors.Is(err, backend.ErrInvalidReplayCursor) {
		return http.StatusBadRequest
	}
	var invalidTurn *conversation.NonRetryableTurnError
	if errors.As(err, &invalidTurn) {
		return http.StatusBadRequest
	}
	if errors.Is(err, skill.ErrSkillConflict) {
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

func statusForSubagentActionError(err error) int {
	if errors.Is(err, backend.ErrSessionNotFound) || errors.Is(err, agent.ErrDurableSubagentNotFound) {
		return http.StatusNotFound
	}
	return http.StatusBadRequest
}

// registerTerminalRoutes adds v2.0 terminal endpoints to the mux.
//
// These endpoints spawn a real shell (PTY bash / ssh / docker exec), so they are
// behind the same web-token gate as the rest of the management API. They used to
// be unprotected on the theory that the terminal is only a local development
// tool — but a godex instance that listens on a non-loopback address exposes
// them to the network, which made unauthenticated shell access reachable.
func registerTerminalRoutes(mux *http.ServeMux, protected func(http.Handler) http.Handler) {
	tm := globalTerminalManager
	mux.Handle("POST /v1/terminal/create", protected(http.HandlerFunc(tm.handleCreateTerminal)))
	mux.Handle("GET /v1/terminal/{id}/output", protected(http.HandlerFunc(tm.handleTerminalOutput)))
	mux.Handle("POST /v1/terminal/{id}/input", protected(http.HandlerFunc(tm.handleTerminalInput)))
	mux.Handle("POST /v1/terminal/{id}/resize", protected(http.HandlerFunc(tm.handleTerminalResize)))
	mux.Handle("DELETE /v1/terminal/{id}", protected(http.HandlerFunc(tm.handleTerminalDelete)))
}
