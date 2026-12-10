package httpapi

import (
	"context"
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
	mux.Handle("GET /browser/frames", auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		if pageID == "" {
			// Default to the session's most recently used page (frontend can
			// subscribe without knowing the page ID up front). Adoption runs first:
			// with an external driver there may be pages in the shared Chromium
			// that this session has not registered yet.
			pages := listPagesWithAdoption(r.Context(), browser, sessionID)
			if len(pages) == 0 {
				writeError(w, http.StatusNotFound, fmt.Errorf("no browser pages for session"))
				return
			}
			pageID = pages[0].PageID
		} else {
			// An explicit page id can name a page created by the external driver,
			// so adopt before the ownership check rejects it.
			_ = listPagesWithAdoption(r.Context(), browser, sessionID)
		}
		// Strong session-ownership check: the page must exist in this session.
		if err := browser.ValidateFramePage(sessionID, pageID); err != nil {
			writeError(w, http.StatusForbidden, fmt.Errorf("frame stream not allowed for this session/page: %w", err))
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
