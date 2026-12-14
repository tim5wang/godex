// godex-feature: relay
// 远程桌面看屏（方案 C）：中心终结 WebSocket，字节经 relay TCP 流送到节点的 5900。
// 入口：POST /desktop/vnc/session（会话创建/授权/审计）、GET /desktop/vnc（媒体 WS）
// 文档：docs/desktop-remote-view-design.md
//
// 为什么 WS 必须在中心终结：relay 的转发路径上只有 streamWriter，没有 Hijack，
// 把 WS 升级透传给节点是不可能的。链路因此是
//
//	浏览器 WS → 中心 handler → relay tcp_data/tcp_open → 节点 dial 127.0.0.1:5900
//
// 节点侧不做任何协议理解，只 dial TCP；relay 帧协议不加新帧类型。
package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/platform/idgen"
	"github.com/tim5wang/godex/internal/platform/logger"
)

// DesktopVNCDefaultTarget is the RFB endpoint of a machine's VNC server. On macOS
// that server ships with the OS: seeing it listen is exactly what "System Settings →
// General → Sharing → Screen Sharing" turns on, with no extra install. On Linux and
// Windows it is a third-party server an operator has to install (see
// ScreenSharingHint), which is why the port number is the stable part, not the way
// it gets opened.
const DesktopVNCDefaultTarget = "127.0.0.1:5900"

// DesktopVNCStatusPath is the node-local route that reports whether the node's
// own RFB server is listening. The center never probes the node's loopback
// itself (it cannot: the port lives on the node's machine), so the answer has to
// come from the node and be forwarded like any other node-scoped read.
const DesktopVNCStatusPath = "/desktop/vnc/status"

// DesktopCredentialsPath is the node-local route that releases the RFB
// credential to an already-authorized caller. Kept on the node on purpose: the
// center forwards bytes and never has to hold the secret.
const DesktopCredentialsPath = "/desktop/vnc/credentials"

// DesktopAudit is one remote-desktop viewing session as seen by the center.
//
// Two records are emitted per session — one when it is created, one when it ends
// (EndedAt non-zero). forward_audit cannot express that shape: it records a
// single attempt with a target and no notion of a session that later closes, so
// "who watched which node's screen, from when to when" was unanswerable.
//
// Carries no framebuffer bytes and no RFB credential: an audit row must not
// become the place that either accumulates.
type DesktopAudit struct {
	SessionID string
	// TenantID/UserID come from the NodeAccess decision, never from headers: a
	// caller must not be able to choose whose audit trail its session is filed
	// under.
	TenantID string
	UserID   string
	NodeID   string
	Target   string
	Allowed  bool
	Reason   string
	At       time.Time
	// EndedAt is zero on the creation record and set on the end record.
	EndedAt time.Time
	// Outcome explains how a session finished (e.g. "client closed", "node
	// closed", "shutdown"). Empty while open.
	Outcome string
}

// DesktopSession is the value returned by a successful session creation. It is
// the only thing the browser needs besides its web token: the WS itself carries
// media bytes only.
type DesktopSession struct {
	SessionID string    `json:"session_id"`
	NodeID    string    `json:"node_id"`
	Target    string    `json:"target"`
	ExpiresAt time.Time `json:"expires_at"`
	// TicketTTLSeconds is how long the ticket may be redeemed. Short on purpose:
	// it stands in for A's TURN short-TTL constraint, now bound to the godex
	// web-token authorization chain instead of a media-relay allocation.
	TicketTTLSeconds int `json:"ticket_ttl_seconds"`
	// ReachableThrough names the hop this session will dial: "local" (this machine),
	// "hub" (a node connected to this instance), "center" (a node of the center this
	// instance belongs to), or "none" when none of the three can reach it.
	//
	// It is answered HERE, on the signal half, because the media half's refusal never
	// reaches the browser: a WebSocket that is refused before the upgrade surfaces as
	// code 1006 with no body, whatever the server wrote. The panel therefore used to
	// infer the cause from "the node says 5900 is listening, yet the socket died" and
	// blamed control.forward_allow — the one setting that was already correct. An
	// answer this response can carry is the only one the panel is able to read.
	//
	// "none" is an EXPLICIT value rather than an omitted field so that absent keeps its
	// only safe meaning: "this server does not answer that question" (an older instance
	// across a version skew). The panel falls back to its previous wording then, instead
	// of inventing a topology claim from a missing field.
	ReachableThrough string `json:"reachable_through,omitempty"`
}

type desktopTicket struct {
	nodeID   string
	tenantID string
	userID   string
	expires  time.Time
}

// has reports whether the ticket store holds this id (used to decide whether the
// WS may rely on the ticket as its credential).
func (h *DesktopVNCHandler) ticketKnown(sessionID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.tickets[sessionID]
	return ok
}

// DesktopVNCHandler serves the center-side remote-desktop surface.
type DesktopVNCHandler struct {
	hub *Hub
	// authorize proves "some valid credential" (web token, node proxy token or a
	// login session). Same checker the /control/nodes/{id}/proxy gate uses.
	authorize func(*http.Request) bool
	// AuthorizeNode decides whether the caller may reach THIS node. nil skips the
	// check, matching ForwardHandler's seam so tests can drive the bridge alone.
	AuthorizeNode func(r *http.Request, nodeID string) identity.Decision
	// AuditRecorder receives the creation and end records. nil skips auditing.
	AuditRecorder func(DesktopAudit)
	// DialLocal, when set, is used instead of the relay hub for targetNodeID —
	// the center IS that machine, so there is no relay connection to ride and the
	// loopback dial is the same one the node would have performed. Without it,
	// viewing the center's own screen (the macOS-first case) would need a node to
	// connect to its own hub.
	DialLocal    func(ctx context.Context, target string) (io.ReadWriteCloser, error)
	targetNodeID string
	// CenterDial, when set, is the THIRD path: this instance is a client of a
	// center (control.center_url points elsewhere) and the target node is connected
	// to that center, not to this instance's own hub. The call opens the node's RFB
	// stream through the center (POST /control/nodes/{id}/forward + WS upgrade) so an
	// operator watching from a node's own Web UI sees the same screen the center does.
	//
	// Without it, dial() had exactly two answers — in-process and this hub — so a
	// node's UI could list a center-connected node (via the bridge) as online and
	// still be unable to open its screen. nil means "no center", which is the
	// center's own case.
	CenterDial func(ctx context.Context, nodeID, target string) (io.ReadWriteCloser, error)
	// centerNode reports whether the center knows nodeID. Used only to CLASSIFY a
	// failure: "the center has this node, this instance cannot reach it" needs a
	// different instruction from "nobody has this node". nil skips the lookup.
	centerNode func(ctx context.Context, nodeID string) bool
	// Target is the RFB endpoint dialed on the target node.
	Target string
	// TicketTTL bounds how long a created session may be redeemed by the WS.
	TicketTTL time.Duration
	// IdleTimeout closes a session whose client stopped sending anything. RFB is
	// client-driven (a viewer sends update requests), so a silent viewer means a
	// dead tab rather than an idle-but-healthy session.
	IdleTimeout time.Duration

	mu      sync.Mutex
	tickets map[string]desktopTicket
	now     func() time.Time
}

// NewDesktopVNCHandler creates the center-side handler. authorize may be nil to
// accept every caller (tests, and the token-less single-tenant deployment).
func NewDesktopVNCHandler(hub *Hub, authorize func(*http.Request) bool) *DesktopVNCHandler {
	return &DesktopVNCHandler{
		hub:         hub,
		authorize:   authorize,
		Target:      DesktopVNCDefaultTarget,
		TicketTTL:   60 * time.Second,
		IdleTimeout: 5 * time.Minute,
		tickets:     map[string]desktopTicket{},
		now:         time.Now,
	}
}

// SetLocalNode marks nodeID as the machine this process runs on, with dial opened
// in-process instead of over the relay.
func (h *DesktopVNCHandler) SetLocalNode(nodeID string, dial func(ctx context.Context, target string) (io.ReadWriteCloser, error)) {
	h.targetNodeID = strings.TrimSpace(nodeID)
	h.DialLocal = dial
}

// SetCenterDial installs the center fallback used when the target node is not
// connected to this instance's own hub. known, when non-nil, answers whether the
// center holds the node, so the refusal can name the topology instead of guessing.
func (h *DesktopVNCHandler) SetCenterDial(dial func(ctx context.Context, nodeID, target string) (io.ReadWriteCloser, error), known func(ctx context.Context, nodeID string) bool) {
	h.CenterDial = dial
	h.centerNode = known
}

// SetNow injects the clock (tests).
func (h *DesktopVNCHandler) SetNow(now func() time.Time) {
	if now != nil {
		h.now = now
	}
}

// SessionsPath is the center-side route that creates a viewing session.
const DesktopVNCSessionPath = "/desktop/vnc/session"

// ServeHTTP dispatches the two center-side routes:
//
//	POST /desktop/vnc/session → create (the signaling half)
//	GET  /desktop/vnc         → WebSocket bridge (the media half)
//
// The credential gate is applied to the SIGNALING half only. The media half is
// authorized by the single-use ticket that half minted: a browser cannot set an
// Authorization header on a WebSocket upgrade, and putting the web token in the
// query string (the /browser/frames, /voice workaround) would leave a long-lived
// credential in URLs, access logs and Referer headers. A 60-second, single-use,
// node-bound ticket is the narrower capability — and it exists BECAUSE the full
// gate ran, seconds earlier, under a real principal. It cannot be used to reach a
// node the caller was not authorized for: the ticket records the node it was
// minted for and the WS refuses a mismatch.
func (h *DesktopVNCHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	isCreate := r.URL.Path == DesktopVNCSessionPath || strings.HasSuffix(r.URL.Path, DesktopVNCSessionPath)
	if isCreate {
		if h.authorize != nil && !h.authorize(r) {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
			return
		}
		h.serveCreate(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/desktop/vnc") || r.URL.Path == "/desktop/vnc" {
		// A caller that presents no ticket still needs a credential, so a plain
		// authenticated probe (or a script) behaves like every other relay surface.
		if !h.ticketKnown(strings.TrimSpace(r.URL.Query().Get("session"))) && h.authorize != nil && !h.authorize(r) {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		h.serveWS(w, r)
		return
	}
	http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
}

// nodeIDFromRequest resolves the target node from ?node= (the documented shape)
// or, for a proxied call, from the /control/nodes/{id}/... prefix.
func nodeIDFromRequest(r *http.Request) string {
	if node := strings.TrimSpace(r.URL.Query().Get("node")); node != "" {
		return node
	}
	rest := strings.TrimPrefix(r.URL.Path, "/control/nodes/")
	if id, _, ok := strings.Cut(rest, "/"); ok {
		return id
	}
	return ""
}

// resolveNode returns the node the request targets, defaulting to the machine
// this process runs on.
//
// The default matters for the macOS-first case: the operator watching the
// center's own screen has no second node to name, and demanding one would force
// a loopback relay connection the machine already doesn't need (SetLocalNode
// dials in-process instead).
func (h *DesktopVNCHandler) resolveNode(r *http.Request) string {
	if node := nodeIDFromRequest(r); node != "" {
		return node
	}
	return h.targetNodeID
}

// reachableThrough names the hop dial() will use for nodeID, so the panel can word a
// failure correctly instead of guessing. It performs no dial and makes no network call:
// the questions it asks are all local lookups (an id comparison and a map read).
//
// "none" is returned as an explicit answer (not "") when no hop can reach the node. The
// distinction matters on the wire: an OMITTED field tells the panel this instance is too
// old to answer, and it keeps its previous wording, while "none" is this instance
// stating that the node is on neither its own hub nor its center.
//
// "local" only when the dial will actually take the in-process path, which means
// DialLocal is wired — a bare targetNodeID match with no dial is not that path.
func (h *DesktopVNCHandler) reachableThrough(nodeID string) string {
	if h.DialLocal != nil && h.targetNodeID != "" && nodeID == h.targetNodeID {
		return "local"
	}
	if h.hub != nil && h.hub.IsOnline(nodeID) {
		return "hub"
	}
	if h.CenterDial != nil {
		return "center"
	}
	return "none"
}

// serveCreate mints one short-lived, single-use ticket for the WS.
//
// This is the SIGNALING half, and it is deliberately an ordinary HTTP request
// behind the same credential + NodeAccess gate as /control/nodes/{id}/proxy/...
// The WebSocket below only ever carries media bytes, so a WS client cannot reach
// a node's screen without first passing this gate.
func (h *DesktopVNCHandler) serveCreate(w http.ResponseWriter, r *http.Request) {
	nodeID := h.resolveNode(r)
	if nodeID == "" {
		http.Error(w, `{"error":"missing node"}`, http.StatusBadRequest)
		return
	}
	var caller identity.Decision
	if h.AuthorizeNode != nil {
		caller = h.AuthorizeNode(r, nodeID)
		if !caller.Allowed {
			logger.Warnf("desktop vnc: denied node=%s reason=%s user=%s", nodeID, caller.Reason, caller.UserID)
			// A refusal is the event the trail exists for, so it is recorded
			// before the response — same rule ForwardHandler follows.
			h.recordAudit(DesktopAudit{
				SessionID: idgen.New("dvs_", 12),
				TenantID:  caller.TenantID,
				UserID:    caller.UserID,
				NodeID:    nodeID,
				Target:    h.Target,
				Allowed:   false,
				Reason:    caller.Reason,
				At:        h.now(),
			})
			http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
			return
		}
	}

	sessionID := idgen.New("dv_", 16)
	expires := h.now().Add(h.ticketTTL())
	h.mu.Lock()
	h.pruneLocked()
	h.tickets[sessionID] = desktopTicket{
		nodeID:   nodeID,
		tenantID: caller.TenantID,
		userID:   caller.UserID,
		expires:  expires,
	}
	h.mu.Unlock()

	h.recordAudit(DesktopAudit{
		SessionID: sessionID,
		TenantID:  caller.TenantID,
		UserID:    caller.UserID,
		NodeID:    nodeID,
		Target:    h.Target,
		Allowed:   true,
		Reason:    "session created",
		At:        h.now(),
	})
	logger.Infof("desktop vnc: session created node=%s session=%s user=%s", nodeID, sessionID, caller.UserID)

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(DesktopSession{
		SessionID:        sessionID,
		NodeID:           nodeID,
		Target:           h.Target,
		ExpiresAt:        expires,
		TicketTTLSeconds: int(h.ticketTTL() / time.Second),
		ReachableThrough: h.reachableThrough(nodeID),
	})
}

// serveWS upgrades and bridges the WebSocket to the node's RFB port.
//
// Order is deliberate: credential → ticket → NodeAccess → upgrade → dial. Every
// refusal happens as an ordinary HTTP status BEFORE the upgrade, so the browser
// gets a readable code instead of an upgraded-then-closed socket.
func (h *DesktopVNCHandler) serveWS(w http.ResponseWriter, r *http.Request) {
	nodeID := h.resolveNode(r)
	if nodeID == "" {
		http.Error(w, `{"error":"missing node"}`, http.StatusBadRequest)
		return
	}
	sessionID := strings.TrimSpace(r.URL.Query().Get("session"))
	if sessionID == "" {
		http.Error(w, `{"error":"missing session"}`, http.StatusBadRequest)
		return
	}
	ticket, ok := h.redeem(sessionID)
	switch {
	case !ok:
		http.Error(w, `{"error":"session expired or already used"}`, http.StatusGone)
		return
	case ticket.nodeID != nodeID:
		// The ticket names the node it was minted for. A caller must not be able to
		// take a ticket for a node it was allowed to see and point it at another.
		http.Error(w, `{"error":"session does not match node"}`, http.StatusForbidden)
		return
	}
	// No second NodeAccess decision here on purpose: it was made at signaling time
	// under a real principal (the request that minted this ticket), and the ticket
	// carries the node it applies to. Re-deriving the principal from an
	// upgrade-only request would be the weaker check, not the stronger one —
	// a token-less WS request classifies as the platform operator.
	if h.AuthorizeNode != nil && ticket.tenantID == "" && ticket.userID == "" {
		// A ticket minted without a resolved identity can only have come from a
		// deployment where NodeAccess was not wired; keep the transport honest by
		// falling back to the live decision in that case.
		if caller := h.AuthorizeNode(r, nodeID); !caller.Allowed {
			logger.Warnf("desktop vnc: ws denied node=%s session=%s reason=%s", nodeID, sessionID, caller.Reason)
			// Same rule as the dial failure below: the ticket was minted and then the
			// view was refused, so this CLOSES the row the creation event opened
			// instead of reporting a second open state that would never be closed.
			h.recordAudit(DesktopAudit{
				SessionID: sessionID,
				NodeID:    nodeID,
				Target:    h.Target,
				Allowed:   false,
				Reason:    caller.Reason,
				At:        h.now(),
				EndedAt:   h.now(),
				Outcome:   "denied at upgrade",
			})
			http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
			return
		}
	}

	stream, err := h.dial(r.Context(), nodeID, h.target())
	if err != nil {
		logger.Warnf("desktop vnc: dial node=%s target=%s failed: %v", nodeID, h.target(), err)
		// A dial failure ENDS the session: it is recorded as an end event (EndedAt
		// set, outcome naming the dial), not as a second start event. That matches
		// what happened — the ticket was minted, then the view never opened — and it
		// is what closes the row the creation event opened, so no viewer is left
		// looking at a session that is still "open" after it was refused.
		h.recordAudit(DesktopAudit{
			SessionID: sessionID,
			TenantID:  ticket.tenantID,
			UserID:    ticket.userID,
			NodeID:    nodeID,
			Target:    h.Target,
			Allowed:   false,
			Reason:    err.Error(),
			At:        h.now(),
			EndedAt:   h.now(),
			Outcome:   "dial failed",
		})
		// 409 rather than 502 for the common macOS case: "the node is reachable,
		// its Screen Sharing server is not running" is an operator-actionable
		// state, not a transport failure. The hint must name the ACTUAL cause —
		// an allowlist refusal sent the operator to the Sharing pane, which is
		// where a screen-sharing problem is fixed but a config problem is not.
		//
		// The topology refusal (the node lives on the center, not here) gets its own
		// code and its own sentence for the same reason: it is not a configuration
		// problem at all, and answering it with forward_allow advice is what sent an
		// operator to look at a setting that was already correct.
		hint := ScreenSharingHint(h.nodeOS(nodeID))
		status := http.StatusConflict
		code := "dial_failed"
		switch {
		case errors.Is(err, ErrDesktopNodeNotLocal):
			hint = DesktopNodeNotLocalHint(nodeID)
			status = http.StatusServiceUnavailable
			code = "node_not_local"
		case errors.Is(err, ErrDesktopForwardNotAllowed):
			hint = ForwardAllowHint(h.target())
			code = "forward_denied"
		}
		http.Error(w, fmt.Sprintf(`{"error":%q,"hint":%q,"code":%q,"target":%q}`,
			err.Error(), hint, code, h.target()), status)
		return
	}

	upgrader := websocket.Upgrader{
		HandshakeTimeout: 10 * time.Second,
		// The caller is authenticated by the token/ticket above, not by Origin, so
		// a cross-origin page cannot use this to read a screen: it still needs the
		// web token to mint a session.
		CheckOrigin: func(*http.Request) bool { return true },
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		_ = stream.Close()
		return
	}
	logger.Infof("desktop vnc: session open node=%s session=%s user=%s", nodeID, sessionID, ticket.userID)

	outcome, bytesToNode, bytesToClient := h.bridge(conn, stream)
	_ = conn.Close()
	_ = stream.Close()
	h.recordAudit(DesktopAudit{
		SessionID: sessionID,
		TenantID:  ticket.tenantID,
		UserID:    ticket.userID,
		NodeID:    nodeID,
		Target:    h.target(),
		Allowed:   true,
		Reason:    "session created",
		At:        h.now(),
		EndedAt:   h.now(),
		Outcome:   outcome,
	})
	logger.Infof("desktop vnc: session end node=%s session=%s outcome=%s to_node=%d to_client=%d",
		nodeID, sessionID, outcome, bytesToNode, bytesToClient)
}

// bridge pumps bytes both ways until either side ends, and reports how it ended.
//
// No protocol understanding on purpose: RFB is the browser's business, so the
// center moves opaque bytes and never parses a framebuffer.
func (h *DesktopVNCHandler) bridge(conn *websocket.Conn, stream io.ReadWriteCloser) (string, int64, int64) {
	type result struct {
		dir string
		err error
	}
	done := make(chan result, 2)
	finished := make(chan struct{})
	var once sync.Once
	// A single writer is allowed at a time in gorilla, so the ping loop and the
	// stream→client pump share this mutex.
	var writeMu sync.Mutex
	writeBinary := func(payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(20 * time.Second))
		return conn.WriteMessage(websocket.BinaryMessage, payload)
	}

	// Ping keeps intermediaries (and WebView idle timers) from dropping a view
	// that legitimately has no frame to send while the screen is static.
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-finished:
				return
			case <-ticker.C:
				_ = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second))
			}
		}
	}()

	var muCounters sync.Mutex
	var bytesToNode, bytesToClient int64

	go func() {
		for {
			// A viewer that stops sending its update requests is gone (RFB is
			// client-driven), so a read timeout is the honest idle detector.
			if h.idleTimeout() > 0 {
				_ = conn.SetReadDeadline(time.Now().Add(h.idleTimeout()))
			}
			_, payload, err := conn.ReadMessage()
			if err != nil {
				done <- result{"client closed", err}
				return
			}
			if len(payload) == 0 {
				continue
			}
			if _, err := stream.Write(payload); err != nil {
				done <- result{"node write failed", err}
				return
			}
			muCounters.Lock()
			bytesToNode += int64(len(payload))
			muCounters.Unlock()
		}
	}()

	go func() {
		buffer := make([]byte, 64*1024)
		for {
			n, err := stream.Read(buffer)
			if n > 0 {
				if writeErr := writeBinary(buffer[:n]); writeErr != nil {
					done <- result{"client write failed", writeErr}
					return
				}
				muCounters.Lock()
				bytesToClient += int64(n)
				muCounters.Unlock()
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					done <- result{"node closed", err}
				} else {
					done <- result{"node read failed", err}
				}
				return
			}
		}
	}()

	// The first side to finish decides the outcome; the other goroutine is
	// released by closing the socket and the stream below.
	first := <-done
	once.Do(func() { close(finished) })
	_ = conn.Close()
	_ = stream.Close()
	// Second result is drained so a blocked goroutine cannot outlive the handler.
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	outcome := first.dir
	if first.err != nil && !errors.Is(first.err, io.EOF) {
		outcome = fmt.Sprintf("%s: %v", first.dir, first.err)
	}
	muCounters.Lock()
	defer muCounters.Unlock()
	return outcome, bytesToNode, bytesToClient
}

// recordAudit reports one event to the wired recorder, if any.
func (h *DesktopVNCHandler) recordAudit(event DesktopAudit) {
	if h == nil || h.AuditRecorder == nil {
		return
	}
	h.AuditRecorder(event)
}

// target returns the RFB endpoint, defaulting to macOS Screen Sharing's port.
func (h *DesktopVNCHandler) target() string {
	if strings.TrimSpace(h.Target) == "" {
		return DesktopVNCDefaultTarget
	}
	return strings.TrimSpace(h.Target)
}

func (h *DesktopVNCHandler) ticketTTL() time.Duration {
	if h.TicketTTL <= 0 {
		return 60 * time.Second
	}
	return h.TicketTTL
}

func (h *DesktopVNCHandler) idleTimeout() time.Duration { return h.IdleTimeout }

// redeem consumes a ticket: single use, TTL-bounded.
func (h *DesktopVNCHandler) redeem(sessionID string) (desktopTicket, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked()
	ticket, ok := h.tickets[sessionID]
	if !ok {
		return desktopTicket{}, false
	}
	delete(h.tickets, sessionID)
	if h.now().After(ticket.expires) {
		return desktopTicket{}, false
	}
	return ticket, true
}

// pruneLocked drops expired tickets so an unredeemed session cannot accumulate.
func (h *DesktopVNCHandler) pruneLocked() {
	now := h.now()
	for id, ticket := range h.tickets {
		if now.After(ticket.expires) {
			delete(h.tickets, id)
		}
	}
}

// dial opens the byte stream to the node's RFB port. Three paths, in the order a
// deployment can actually use them:
//
//  1. in-process, when the target IS this machine (the center's own screen);
//  2. this instance's own relay hub, when the node is connected HERE;
//  3. the center bridge, when this instance is itself a node of a center and the
//     target is connected THERE.
//
// Path 3 is why a node's own Web UI can show a center-connected node's screen at
// all. Skip it and the UI lists the node as online (that read goes through the
// bridge) while every view attempt answers "relay node offline" — the topology bug
// this function now closes.
func (h *DesktopVNCHandler) dial(ctx context.Context, nodeID, target string) (io.ReadWriteCloser, error) {
	if h.DialLocal != nil && h.targetNodeID != "" && nodeID == h.targetNodeID {
		return h.DialLocal(ctx, target)
	}
	if h.hub != nil {
		connID := idgen.New("dvc_", 8)
		stream, err := h.hub.OpenTCPStream(ctx, nodeID, connID, target)
		if err == nil {
			return stream, nil
		}
		// Only a node this hub does not hold may fall through to the center. Any
		// other failure (the node ACKed and then refused, a broken frame, a dead
		// write) is this hop's own answer and must not be retried a second hop away.
		if !errors.Is(err, ErrNodeOffline) {
			return nil, h.classifyDialError(err, target)
		}
	}
	if h.CenterDial != nil {
		stream, err := h.CenterDial(ctx, nodeID, target)
		if err == nil {
			logger.Infof("desktop vnc: node=%s target=%s reached through the center bridge", nodeID, target)
			return stream, nil
		}
		// The center is authoritative: if it has the node, its refusal is the real
		// reason and this hop's "offline" was only ever a local-view fact.
		if h.centerHasNode(ctx, nodeID) {
			return nil, h.classifyDialError(err, target)
		}
	}
	return nil, fmt.Errorf("%w: node %q is not connected to this instance and %s", ErrDesktopNodeNotLocal, nodeID, h.topologyAdvice())
}

// classifyDialError translates a node's tcp_close reason into the error the caller
// must report.
//
// The node refuses an unlisted target with relay/agent.go's fixed string; translated
// here so the caller gets the allowlist hint instead of the Screen Sharing one. Both
// are "this did not connect", but only one is fixed in the Sharing pane.
func (h *DesktopVNCHandler) classifyDialError(err error, target string) error {
	if strings.Contains(err.Error(), desktopForwardNotAllowedReason) {
		return fmt.Errorf("%w: %s", ErrDesktopForwardNotAllowed, target)
	}
	return err
}

// centerHasNode asks the center whether it knows this node. A nil seam, a failed
// lookup or an empty answer all return false: the classification may only be
// strengthened by evidence, never assumed.
func (h *DesktopVNCHandler) centerHasNode(ctx context.Context, nodeID string) bool {
	if h.centerNode == nil {
		return false
	}
	return h.centerNode(ctx, nodeID)
}

// topologyAdvice names the hop the operator can actually use.
func (h *DesktopVNCHandler) topologyAdvice() string {
	if h.CenterDial != nil {
		return "the center could not reach it either"
	}
	return "this instance has no center configured"
}

// desktopForwardNotAllowedReason is the reason string the node-side agent sends
// in tcp_close when forward_allow refuses a target (relay/agent.go handleTCPOpen).
// Duplicated as a constant rather than exported from the agent because the frame
// protocol deliberately carries free-form text, not an enum.
const desktopForwardNotAllowedReason = "forward target not allowed"

// DialLocalTCP is the default in-process dial used for the center's own node.
func DialLocalTCP(ctx context.Context, target string) (io.ReadWriteCloser, error) {
	dialer := net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", target, err)
	}
	return conn, nil
}

// ErrDesktopForwardNotAllowed marks a dial the node's (or the center's own)
// forward_allow allowlist refused. Distinguished from a transport failure
// because the two need opposite advice: an allowlist refusal is fixed by editing
// configuration, a closed port by starting Screen Sharing. Reporting one as the
// other sends the operator to the wrong settings screen.
var ErrDesktopForwardNotAllowed = errors.New("forward target not allowed")

// ErrDesktopNodeNotLocal marks a dial refused because the target node is connected
// to the CENTER while this instance is only a node of that center and could not
// reach it through the bridge.
//
// A separate error, and a separate HTTP status, because it was being reported as an
// allowlist refusal: the panel saw "the node still says 5900 is listening" plus a dead
// socket and concluded "control.forward_allow does not permit it", sending the
// operator to edit a correct configuration on the one machine that was never
// involved. Nothing in that configuration is wrong; the view has to go through the
// center.
var ErrDesktopNodeNotLocal = errors.New("desktop node is not reachable from this instance")

// DesktopNodeNotLocalHint explains the topology limit in one actionable sentence.
func DesktopNodeNotLocalHint(nodeID string) string {
	return fmt.Sprintf("node %s is connected to the center, not to this instance: open its screen from the center's Web UI, or start the relay connection from this instance so the node is reachable here", nodeID)
}

// ScreenSharingHint is the actionable text shown when the node's RFB port is
// closed.
//
// goos is the TARGET machine's OS; "" means unknown. The fix is platform-specific
// and that is the whole point of the parameter: macOS SHIPS a VNC server, so the
// only step is switching it on, while a Linux desktop usually has none installed at
// all (krfb/x11vnc/vino are not part of a stock KDE/GNOME image) and Windows ships
// none either. Sending a Linux operator to "System Settings → General → Sharing →
// Screen Sharing" is not merely vague: that pane does not exist there, so it sends
// them looking for a setting that cannot be found.
func ScreenSharingHint(goos string) string {
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "darwin":
		return "Screen Sharing is off on the target machine: enable System Settings → General → Sharing → Screen Sharing, then retry"
	case "linux":
		return "No VNC server is listening on the target machine, and most Linux desktops do not install one: install and start one (x11vnc -localhost -forever, or krfb / wl0vncserver on Wayland), set a password there, then retry"
	case "windows":
		return "No VNC server is listening on the target machine, and Windows does not ship one: install TightVNC or UltraVNC, run it as a service, set a password, then retry"
	default:
		// Unknown target OS: name each platform's fix rather than assume the macOS
		// one. A wrong-but-specific instruction is what caused the original report.
		return "No VNC server is listening on the target machine. macOS: enable System Settings → General → Sharing → Screen Sharing. Linux: install and start one (x11vnc or krfb). Windows: install TightVNC or UltraVNC. Then retry"
	}
}

// nodeOS reports the target machine's OS when it is knowable.
//
// Only the center's own machine is knowable: the relay hello frame carries a version
// and capabilities, not an OS, so for a remote node the answer is honestly "unknown"
// and ScreenSharingHint names every platform instead of guessing.
func (h *DesktopVNCHandler) nodeOS(nodeID string) string {
	if h.targetNodeID != "" && nodeID == h.targetNodeID {
		return runtime.GOOS
	}
	return ""
}

// ForwardAllowHint explains an allowlist refusal and names the exact entry to add.
func ForwardAllowHint(target string) string {
	return fmt.Sprintf("forwarding to %s is denied by control.forward_allow on the target machine (default-deny): add %q there and restart or hot-reload the node", target, target)
}
