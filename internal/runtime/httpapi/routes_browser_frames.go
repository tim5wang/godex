package httpapi

import (
	"context"
	"fmt"
	"net/http"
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

// registerBrowserFrameRoutes mounts the frame-stream WebSocket endpoint:
//
//	GET /browser/frames?session=<sessionID>&page=<pageID>
//
// Note the path has NO /api prefix: webui.NewHandler strips the /api prefix
// before delegating to the API handler, so every route here must be
// registered prefix-free (like /sessions, /preview/static, ...).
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

		upgrader := websocket.Upgrader{
			HandshakeTimeout: 5 * time.Second,
			CheckOrigin:      func(*http.Request) bool { return true },
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		frames, cancel := browser.SubscribeFrames(sessionID, pageID)
		defer cancel()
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
