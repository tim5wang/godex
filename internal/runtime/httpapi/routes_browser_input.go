package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/tools"
)

// browserInputProvider is the subset of tools.BrowserService the manual-input and
// takeover endpoints depend on. Declared as an interface so tests can inject a
// fake, exactly like browserFrameProvider does for the frame stream.
type browserInputProvider interface {
	ListPages(sessionID string) []tools.BrowserPage
	// ValidateFramePage is the session-ownership gate: a page belongs to exactly
	// one session, so a foreign page ID is rejected before any input is applied.
	ValidateFramePage(sessionID, pageID string) error
	ApplyBrowserInput(ctx context.Context, sessionID, pageID string, req tools.BrowserInputRequest) (tools.BrowserInputResult, error)
	SetBrowserTakeover(sessionID, pageID string, active bool, reason string) (tools.BrowserTakeover, error)
	BrowserTakeoverState(sessionID, pageID string) tools.BrowserTakeover
}

// browserInputRequest is the POST /browser/input body. Shape is mirrored by
// ui/web/src/features/browser/browserInput.ts.
//
// Coordinates in `actions` are CSS pixels INSIDE the displayed picture box (the
// <img>'s rendering box), not page coordinates: the server maps them back onto
// the page viewport, because the panel may scale the picture down to a dock or up
// to a fullscreen window.
type browserInputRequest struct {
	Session string `json:"session"`
	PageID  string `json:"page_id"`
	// Box is the display box size in CSS px; Frame is the page viewport in CSS px
	// as carried by the frames. The server falls back to its own measurement when
	// Frame is absent.
	Box     tools.FrameViewport        `json:"box"`
	Frame   tools.FrameViewport        `json:"frame"`
	Actions []tools.BrowserInputAction `json:"actions"`
}

// browserTakeoverRequest is the POST /browser/takeover body: flip manual control.
type browserTakeoverRequest struct {
	Session string `json:"session"`
	PageID  string `json:"page_id"`
	// Active true takes control (Agent automation is refused until released),
	// false hands the page back.
	Active bool   `json:"active"`
	Reason string `json:"reason"`
}

// registerBrowserInputRoutes mounts the manual-input channel:
//
//	POST /browser/input     one batch of pointer/keyboard actions
//	POST /browser/takeover  take or hand back manual control
//	GET  /browser/takeover  current control state
//
// Choosing an HTTP route over extending the frame-stream WS uplink (the P1
// mechanism) is deliberate: the uplink reader is explicitly ADVISORY ("a bad frame
// must never kill the stream"), and input is not advisory — it must be able to
// fail loudly with a status code the panel can show (bad geometry, page gone,
// unsupported key). A separate request also keeps input off the frame pump's
// read loop, so a burst of pointer moves can never starve the picture.
//
// Auth reuses voiceQueryTokenAuth like the frame stream: same web token, header or
// ?token= query. Session ownership is enforced per request through
// ValidateFramePage, so this surface never touches a page the caller's session does
// not own.
func registerBrowserInputRoutes(mux *http.ServeMux, service *backend.Service, protected func(http.Handler) http.Handler, tokenProvider func() string) {
	registerBrowserInputRoutesWithProvider(mux, func() browserInputProvider {
		if service == nil {
			return nil
		}
		browser := service.BrowserService()
		if browser == nil {
			return nil
		}
		return browser
	}, protected, tokenProvider)
}

// registerBrowserInputRoutesWithProvider is the injectable core (tests pass a fake).
func registerBrowserInputRoutesWithProvider(mux *http.ServeMux, provider func() browserInputProvider, protected func(http.Handler) http.Handler, tokenProvider func() string) {
	if provider == nil {
		return
	}
	auth := voiceQueryTokenAuth(protected, tokenProvider)

	mux.Handle("POST /browser/input", auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		browser := provider()
		if browser == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("browser service unavailable"))
			return
		}
		var req browserInputRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		sessionID, pageID, err := resolveBrowserTarget(browser, req.Session, req.PageID)
		if err != nil {
			writeBrowserInputError(w, err)
			return
		}
		result, err := browser.ApplyBrowserInput(r.Context(), sessionID, pageID, tools.BrowserInputRequest{
			PageID:  pageID,
			Box:     req.Box,
			Frame:   req.Frame,
			Actions: req.Actions,
		})
		if err != nil {
			writeBrowserInputError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})))

	mux.Handle("POST /browser/takeover", auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		browser := provider()
		if browser == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("browser service unavailable"))
			return
		}
		var req browserTakeoverRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		sessionID, pageID, err := resolveBrowserTarget(browser, req.Session, req.PageID)
		if err != nil {
			writeBrowserInputError(w, err)
			return
		}
		state, err := browser.SetBrowserTakeover(sessionID, pageID, req.Active, req.Reason)
		if err != nil {
			writeBrowserInputError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, state)
	})))

	mux.Handle("GET /browser/takeover", auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		browser := provider()
		if browser == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("browser service unavailable"))
			return
		}
		sessionID, pageID, err := resolveBrowserTarget(browser,
			r.URL.Query().Get("session"), r.URL.Query().Get("page"))
		if err != nil {
			writeBrowserInputError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, browser.BrowserTakeoverState(sessionID, pageID))
	})))
}

// resolveBrowserTarget validates the (session, page) pair and defaults the page to
// the session's most recently used one, matching the frame endpoint so a panel
// that has not learned the page ID yet can still act.
func resolveBrowserTarget(browser browserInputProvider, sessionID, pageID string) (string, string, error) {
	sessionID = strings.TrimSpace(sessionID)
	pageID = strings.TrimSpace(pageID)
	if sessionID == "" {
		return "", "", fmt.Errorf("missing session")
	}
	if pageID == "" {
		pages := browser.ListPages(sessionID)
		if len(pages) == 0 {
			return "", "", fmt.Errorf("no browser pages for session")
		}
		pageID = pages[0].PageID
	}
	if err := browser.ValidateFramePage(sessionID, pageID); err != nil {
		// Ownership failures are 403 rather than 404: the caller named a real page
		// that is not theirs, which is a different answer from "not here".
		return "", "", &browserTargetForbiddenError{err: err}
	}
	return sessionID, pageID, nil
}

// browserTargetForbiddenError marks the ownership refusal so it maps to 403.
type browserTargetForbiddenError struct{ err error }

func (e *browserTargetForbiddenError) Error() string { return e.err.Error() }
func (e *browserTargetForbiddenError) Unwrap() error { return e.err }

// writeBrowserInputError maps a manual-input failure to a status the panel can act
// on. A refusal caused by the user's own geometry (an unmappable point) is 400: the
// client sent something wrong and retrying the same bytes cannot help.
func writeBrowserInputError(w http.ResponseWriter, err error) {
	var forbidden *browserTargetForbiddenError
	if errors.As(err, &forbidden) {
		writeError(w, http.StatusForbidden, forbidden)
		return
	}
	message := strings.TrimSpace(err.Error())
	switch {
	case message == "":
		writeError(w, http.StatusBadRequest, fmt.Errorf("browser input failed"))
	case strings.Contains(message, "missing session"),
		strings.Contains(message, "no browser pages for session"),
		strings.Contains(message, "requires at least one action"),
		strings.Contains(message, "cannot be mapped"),
		strings.Contains(message, "unsupported key"),
		strings.Contains(message, "unsupported button"),
		strings.Contains(message, "unknown input type"),
		strings.Contains(message, "click_count must be"),
		strings.Contains(message, "text is required"),
		strings.Contains(message, "longer than"),
		strings.Contains(message, "accepts at most"):
		writeError(w, http.StatusBadRequest, err)
	default:
		// Page gone / not running, CDP failure: the client cannot fix the request.
		writeError(w, http.StatusConflict, err)
	}
}
