package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/tools"
)

// browserFrameProvider is the subset of tools.BrowserService the frame-stream
// endpoint depends on. Declared as an interface so tests can inject a fake.
type browserFrameProvider interface {
	ListPages(sessionID string) []tools.BrowserPage
	ValidateFramePage(sessionID, pageID string) error
	SubscribeFrames(sessionID, pageID string) (<-chan tools.BrowserFrame, func())
}

// externalPageAdopter is implemented by the real BrowserService only. The
// frame endpoint calls it before resolving a page so pages created by an
// external driver (playwright-mcp over a shared CDP endpoint) enter the session
// registry — otherwise those pages 404 before SubscribeFrames is ever reached.
// Declared separately from browserFrameProvider so test fakes stay trivial.
type externalPageAdopter interface {
	AdoptExternalPages(ctx context.Context, sessionID string) []tools.BrowserPage
}

// frameViewportProvider is implemented by the real BrowserService. The frame
// endpoint prefers it so a client can announce the box it renders the page into:
// the page viewport is applied once at subscribe time and again only when the
// client reports a size belonging to a different encoding tier.
//
// Declared as a separate optional interface so simple test fakes keep working
// through the base browserFrameProvider (they just never negotiate a size).
type frameViewportProvider interface {
	SubscribeFramesWithViewport(sessionID, pageID string, viewport tools.FrameViewport) (<-chan tools.BrowserFrame, func())
	UpdateFrameViewport(sessionID, pageID string, viewport tools.FrameViewport) error
}

// framePageOpener is implemented by the real BrowserService only: after the idle
// reclaimer removed the page the panel was watching, "reopen" needs a NEW page,
// which is a page-lifecycle call rather than a frame concern. Optional so test
// fakes stay trivial (they answer 501 instead of pretending to open a page).
type framePageOpener interface {
	Open(ctx context.Context, sessionID, rawURL string) (tools.BrowserPage, error)
}

// framePageReclaimedCode is the machine-readable half of "that page is gone".
//
// A single flat 403 text cannot be acted on: "you may not watch this page" and
// "the page you WERE watching was reclaimed after being idle" are different
// problems with different fixes, and the panel used to show its generic
// "frame stream unavailable" for both. The status code stays what callers
// already branch on (403 for an explicit page, 404 when the session has no pages
// at all); the body gains this code plus the session's surviving page IDs so a
// client can recover instead of guessing.
const framePageReclaimedCode = "page_reclaimed"

// framePageStates are the machine-readable answers of GET /browser/frames/status.
const (
	framePageLive        = "live"
	framePageReclaimed   = "reclaimed"
	framePageUnavailable = "unavailable"
)

// browserFrameStatus is the body of GET /browser/frames/status: whether the page
// the panel is holding can still stream, and which pages the session still has.
type browserFrameStatus struct {
	Session string   `json:"session"`
	PageID  string   `json:"page_id,omitempty"`
	State   string   `json:"state"`
	Code    string   `json:"code,omitempty"`
	Pages   []string `json:"pages"`
}

// frameUplinkMessage is the accepted WS uplink message shape. Today the only
// type is "viewport" (the client's display box changed). Shape is mirrored by
// ui/web/src/features/browser/frameViewport.ts.
type frameUplinkMessage struct {
	Type   string `json:"type"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// registerBrowserFrameRoutes mounts the frame-stream WebSocket endpoint:
//
//	GET /browser/frames?session=<sessionID>&page=<pageID>&width=<cssPx>&height=<cssPx>
//
// Note the path has NO /api prefix: webui.NewHandler strips the /api prefix
// before delegating to the API handler, so every route here must be
// registered prefix-free (like /sessions, /preview/static, ...).
//
// Size negotiation ("the picture follows the display"): width/height declare the
// display box at subscribe time so the first frame already has the right layout
// and encoding tier; later changes (fullscreen enter/exit, dock resize) arrive as
// WS uplink {"type":"viewport",...} messages and re-tier the stream in place — the
// page is never recreated and the socket is never rebuilt.
//
// Auth reuses the web token (Bearer header or ?token= query, like the voice
// endpoint — browsers cannot set an Authorization header on WebSocket
// upgrades). Session ownership is enforced with a strong check: the requested
// page must belong to the requested session (a page lives in exactly one
// session's registry, so cross-session page IDs are rejected). When page is
// omitted, the session's most recently used page is streamed.
func registerBrowserFrameRoutes(mux *http.ServeMux, service *backend.Service, protected func(http.Handler) http.Handler, tokenProvider func() string) {
	registerBrowserFrameRoutesWithProvider(mux, func() browserFrameProvider {
		if service == nil {
			return nil
		}
		return service.BrowserService()
	}, protected, tokenProvider)
	// The manual-input + takeover channel (P2) is mounted here rather than at the
	// wiring site because it is the SAME surface as the frame stream (same browser
	// service, same web-token gate, same session ownership rule) and this package's
	// allowed-file boundary keeps the browser routes together. A split that mounted
	// the read-only picture one place and its input channel another is how the two
	// drift onto different auth.
	registerBrowserInputRoutes(mux, service, protected, tokenProvider)
}

// registerBrowserFrameRoutesWithProvider is the injectable core of the
// frame-stream endpoint (tests pass a fake provider).
func registerBrowserFrameRoutesWithProvider(mux *http.ServeMux, provider func() browserFrameProvider, protected func(http.Handler) http.Handler, tokenProvider func() string) {
	if provider == nil {
		return
	}
	auth := voiceQueryTokenAuth(protected, tokenProvider)

	// Status probe: "can the page I am holding still stream?". The panel calls this
	// when its socket fails so it can tell a reclaimed page (reopen it) apart from a
	// transport failure (show a connection error, no point reopening).
	mux.Handle("GET /browser/frames/status", auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		browser := provider()
		if browser == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("browser service unavailable"))
			return
		}
		sessionID := strings.TrimSpace(r.URL.Query().Get("session"))
		pageID := strings.TrimSpace(r.URL.Query().Get("page"))
		if sessionID == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("missing session query param"))
			return
		}
		pages := listPagesWithAdoption(r.Context(), browser, sessionID)
		status := browserFrameStatus{Session: sessionID, PageID: pageID, Pages: pageIDsOf(pages)}
		switch {
		case pageID == "" && len(pages) == 0:
			// The session never had a page (or all of them are gone): nothing to reopen.
			status.State = framePageUnavailable
		case pageID == "":
			status.State = framePageLive
			status.PageID = pages[0].PageID
		case browser.ValidateFramePage(sessionID, pageID) != nil:
			// The panel is holding a page ID this session no longer has: reclaimed.
			status.State = framePageReclaimed
			status.Code = framePageReclaimedCode
		default:
			status.State = framePageLive
		}
		writeJSON(w, http.StatusOK, status)
	})))

	// Reopen: the panel's recovery path for a reclaimed page. It is a separate
	// endpoint rather than an implicit side effect of GET /browser/frames because a
	// handshake that silently opens tabs would make every reconnect (a resize, a
	// remount, a retry) create one more page. The panel calls this ONLY from the
	// user's "reopen" action, so a reopen always has a human behind it.
	mux.Handle("POST /browser/frames/reopen", auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		browser := provider()
		if browser == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("browser service unavailable"))
			return
		}
		var req framePageReopenRequest
		if err := decodeJSONAllowEmpty(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		sessionID := strings.TrimSpace(req.Session)
		if sessionID == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("missing session"))
			return
		}
		// Reuse a live page when the session still has one: opening a second tab to
		// recover from a reclaim would leave the user looking at a fresh page while
		// the agent keeps working on the old one.
		if pages := listPagesWithAdoption(r.Context(), browser, sessionID); len(pages) > 0 {
			writeJSON(w, http.StatusOK, framePageReopenResponse{PageID: pages[0].PageID, URL: pages[0].URL, Reused: true})
			return
		}
		target := strings.TrimSpace(req.URL)
		if target == "" {
			// Nothing to open and nothing left to reuse. Refused here rather than
			// passed to Open, which would answer with a confusing "invalid URL".
			writeError(w, http.StatusConflict, fmt.Errorf("no browser page to reopen and no URL to open"))
			return
		}
		opener, ok := browser.(framePageOpener)
		if !ok {
			writeError(w, http.StatusNotImplemented, fmt.Errorf("this browser service cannot open pages"))
			return
		}
		page, err := opener.Open(r.Context(), sessionID, target)
		if err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, http.StatusOK, framePageReopenResponse{PageID: page.PageID, URL: page.URL})
	})))

	// SSE frame stream: the transport the dock panel actually uses.
	//
	// Why this exists next to the WebSocket below: the node proxy path
	// (/control/nodes/{id}/proxy/...) carries ordinary requests and FLUSHED
	// response chunks, but it cannot carry a WebSocket upgrade. The forward path
	// drops Connection/Upgrade/Sec-WebSocket-* from its header allowlist, and the
	// node-side relay agent serves the request with a writer that has no Hijack —
	// so a remote panel's upgrade failed at the node's own upgrader with a 400
	// (verified: remote dock frames were dead, while the HTTP halves
	// /browser/frames/status and /browser/frames/reopen worked). A flushed
	// text/event-stream response needs neither: it travels the same path as the
	// chat event streams that already work remotely.
	//
	// Contract: one `data: <BrowserFrame JSON>\n\n` per frame, identical to the
	// JSON the WebSocket sends, so the panel's frame handling is unchanged. The
	// display box is negotiated with width/height query params and re-negotiated
	// by reconnecting (the pump and the page are shared, only the subscriber
	// moves). `: keepalive` comments keep an idle intermediary from closing a
	// stream whose page happens to be static.
	mux.Handle("GET /browser/frames/stream", auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		browser := provider()
		if browser == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("browser service unavailable"))
			return
		}
		sessionID := strings.TrimSpace(r.URL.Query().Get("session"))
		if sessionID == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("missing session query param"))
			return
		}
		pageID, ok := resolveFramePage(r.Context(), w, browser, sessionID, strings.TrimSpace(r.URL.Query().Get("page")))
		if !ok {
			return
		}
		// A stream that cannot flush is not a stream: refusing here is the honest
		// answer, and it is the one case a caller can actually act on (a writer
		// wrapper that hides http.Flusher).
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeError(w, http.StatusInternalServerError, fmt.Errorf("frame stream requires a flushing response writer"))
			return
		}

		var viewport tools.FrameViewport
		if vp, ok := tools.NormalizeFrameViewport(queryInt(r, "width"), queryInt(r, "height")); ok {
			viewport = vp
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		// Name the proxy behaviour explicitly: a buffering reverse proxy would make
		// this arrive as one blob at the end, which looks exactly like the bug this
		// endpoint replaces.
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		// An opening comment does real work: the relay's stream writer only emits
		// its first chunk once there are bytes to send, so without this the client
		// would not see response headers until the page produced a frame. A static
		// page could delay that well past the panel's connect timeout and look
		// like the same broken transport this endpoint exists to replace.
		if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
			return
		}
		flusher.Flush()

		frames, cancel := subscribeFrames(browser, sessionID, pageID, viewport)
		defer cancel()

		keepalive := time.NewTicker(15 * time.Second)
		defer keepalive.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-keepalive.C:
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return
				}
				flusher.Flush()
			case frame, ok := <-frames:
				if !ok {
					// Stream ended (idle stop, page closed, or invalid).
					return
				}
				data, err := json.Marshal(frame)
				if err != nil {
					return
				}
				if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	})))

	// WebSocket frame stream. Kept for callers that already speak it on an
	// instance they reach directly (and for the tests that pin its contract). It
	// CANNOT work through /control/nodes/{id}/proxy: the forward path has no
	// Hijack, so a remote upgrade dies at the target's own upgrader. The panel
	// therefore connects to /browser/frames/stream above.
	mux.Handle("GET /browser/frames", auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		browser := provider()
		if browser == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("browser service unavailable"))
			return
		}
		sessionID := strings.TrimSpace(r.URL.Query().Get("session"))
		if sessionID == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("missing session query param"))
			return
		}
		pageID, ok := resolveFramePage(r.Context(), w, browser, sessionID, strings.TrimSpace(r.URL.Query().Get("page")))
		if !ok {
			return
		}

		// Optional display box: the client's CSS pixel size for the panel. Absent or
		// degenerate means "no negotiation yet" (the pump keeps the page viewport
		// and uses the cheapest encoding tier).
		var viewport tools.FrameViewport
		if vp, ok := tools.NormalizeFrameViewport(queryInt(r, "width"), queryInt(r, "height")); ok {
			viewport = vp
		}

		upgrader := websocket.Upgrader{
			HandshakeTimeout: 5 * time.Second,
			CheckOrigin:      func(*http.Request) bool { return true },
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		frames, cancel := subscribeFrames(browser, sessionID, pageID, viewport)
		defer cancel()

		// Uplink reader: the panel reports its container size after a resize /
		// fullscreen transition. Only the viewport override changes — the page and
		// this socket stay alive. The reader exits when the socket closes, which
		// unblocks the write loop below.
		if negotiator, ok := browser.(frameViewportProvider); ok {
			go readFrameUplink(conn, func(vp tools.FrameViewport) {
				if err := negotiator.UpdateFrameViewport(sessionID, pageID, vp); err != nil {
					log.Printf("browser frames %s/%s: viewport update %dx%d rejected: %v", sessionID, pageID, vp.Width, vp.Height, err)
				}
			})
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case frame, ok := <-frames:
				if !ok {
					// Stream ended (idle stop, page closed, or invalid).
					return
				}
				if err := conn.WriteJSON(frame); err != nil {
					return
				}
			}
		}
	})))
}

// resolveFramePage applies the page resolution + ownership check both frame
// endpoints share, writing the refusal itself. ok=false means a response was
// already written and the caller must return.
//
// Resolving here rather than at each call site is what keeps the two transports
// from drifting: "which page does this stream watch" and "may this session watch
// it" must have exactly one answer, or the SSE path and the WebSocket path would
// disagree about which pages are permitted.
func resolveFramePage(ctx context.Context, w http.ResponseWriter, browser browserFrameProvider, sessionID, pageID string) (string, bool) {
	if pageID == "" {
		// Default to the session's most recently used page (the panel can
		// subscribe without knowing the page ID up front). Adoption runs first:
		// with an external driver there may be pages in the shared Chromium that
		// this session has not registered yet.
		pages := listPagesWithAdoption(ctx, browser, sessionID)
		if len(pages) == 0 {
			writeError(w, http.StatusNotFound, fmt.Errorf("no browser pages for session"))
			return "", false
		}
		pageID = pages[0].PageID
	} else {
		// An explicit page id can name a page created by the external driver, so
		// adopt before the ownership check rejects it.
		_ = listPagesWithAdoption(ctx, browser, sessionID)
	}
	// Strong session-ownership check: the page must exist in this session. The
	// refusal carries a machine-readable reason: a page the session no longer has
	// (the idle reclaimer closed it) is ANSWERABLE — the panel can reopen it —
	// while a transport failure is not. Both stay 403 so callers that branch on
	// the status keep working; the body is what makes the two distinguishable.
	if err := browser.ValidateFramePage(sessionID, pageID); err != nil {
		writeFramePageRefusal(ctx, w, browser, sessionID, pageID, err)
		return "", false
	}
	return pageID, true
}

// subscribeFrames prefers the viewport-aware subscription when the provider
// supports it and degrades to the plain one otherwise (test fakes).
func subscribeFrames(browser browserFrameProvider, sessionID, pageID string, viewport tools.FrameViewport) (<-chan tools.BrowserFrame, func()) {
	if negotiator, ok := browser.(frameViewportProvider); ok {
		return negotiator.SubscribeFramesWithViewport(sessionID, pageID, viewport)
	}
	return browser.SubscribeFrames(sessionID, pageID)
}

// queryInt parses a positive integer query param, returning 0 when absent or
// malformed (0 means "not provided" to the viewport normalizer).
func queryInt(r *http.Request, key string) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return 0
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return 0
	}
	return value
}

// readFrameUplink consumes client messages until the socket closes. Unknown or
// malformed messages are ignored: this channel is advisory (display size), so a
// bad frame must never kill the stream. Reading also keeps the connection honest
// — without a reader, a peer that never sends is indistinguishable from one that
// closed, and gorilla pings/pongs never get processed.
func readFrameUplink(conn *websocket.Conn, onViewport func(tools.FrameViewport)) {
	_ = conn.SetReadDeadline(time.Time{})
	for {
		var msg frameUplinkMessage
		if err := conn.ReadJSON(&msg); err != nil {
			return
		}
		if msg.Type != "viewport" {
			continue
		}
		if vp, ok := tools.NormalizeFrameViewport(msg.Width, msg.Height); ok {
			onViewport(vp)
		}
	}
}

// framePageReopenRequest is the POST /browser/frames/reopen body. It exists so the
// panel's "page expired — reopen it" button has something to call: opening a page is
// a page-lifecycle act, not a frame request, and no other HTTP surface exposes it.
type framePageReopenRequest struct {
	Session string `json:"session"`
	// URL is the last URL the panel saw. Empty means "recover without opening": the
	// session's newest surviving page is returned instead (`page_id` in the body).
	URL string `json:"url"`
}

// framePageReopenResponse is the reopened (or reused) page, shaped like
// tools.BrowserPage so the panel can adopt the new page ID directly.
type framePageReopenResponse struct {
	PageID string `json:"page_id"`
	URL    string `json:"url,omitempty"`
	// Reused is true when no page was opened: the session already had a live page and
	// reopening would have created a duplicate tab.
	Reused bool `json:"reused"`
}

// writeFramePageRefusal answers a failed page ownership/existence check.
//
// Two very different situations used to collapse into one flat 403 string:
//
//	"you may not watch this page"           -> nothing the panel can do
//	"the page you WERE watching went away"  -> reopen it and carry on
//
// The status stays 403 (callers already branch on it), but the body now carries
// `code: "page_reclaimed"` plus the caller's OWN surviving page IDs. That makes the
// refusal actionable: the panel can say "this page expired" and offer a reopen
// instead of the generic "frame stream unavailable" it used to show for both a
// reclaimed page and a dead network.
//
// Only the requesting session's pages are ever listed, so the response reveals
// nothing across sessions; an empty list means every page of the session is gone.
func writeFramePageRefusal(ctx context.Context, w http.ResponseWriter, browser browserFrameProvider, sessionID, pageID string, err error) {
	writeJSON(w, http.StatusForbidden, map[string]interface{}{
		"error":   fmt.Sprintf("frame stream not allowed for this session/page: %v", err),
		"code":    framePageReclaimedCode,
		"page_id": pageID,
		"pages":   pageIDsOf(listPagesWithAdoption(ctx, browser, sessionID)),
	})
}

// pageIDsOf projects the pages of a session onto their IDs.
func pageIDsOf(pages []tools.BrowserPage) []string {
	ids := make([]string, 0, len(pages))
	for _, page := range pages {
		ids = append(ids, page.PageID)
	}
	return ids
}

// listPagesWithAdoption returns the session's pages after giving the browser a
// chance to adopt pages an external driver created in a shared Chromium.
//
// The adoption interface is optional on purpose: it is a separate, narrower
// interface (externalPageAdopter) so test fakes and any provider that does not
// share a browser stay trivial — they simply skip adoption. When the real
// BrowserService is wired, its adoption is throttled internally, so calling it
// on every request is cheap.
func listPagesWithAdoption(ctx context.Context, browser browserFrameProvider, sessionID string) []tools.BrowserPage {
	if adopter, ok := browser.(externalPageAdopter); ok {
		if pages := adopter.AdoptExternalPages(ctx, sessionID); len(pages) > 0 {
			return pages
		}
	}
	return browser.ListPages(sessionID)
}
