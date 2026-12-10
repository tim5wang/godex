package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/services/commands"
	"github.com/tim5wang/godex/internal/tools"
)

// fakeInputProvider implements browserInputProvider for endpoint tests.
type fakeInputProvider struct {
	pages []tools.BrowserPage
	// allowed is the ownership gate: "sessionID/pageID" -> allowed.
	allowed map[string]bool
	// validateErr overrides the gate (used for the forbidden path).
	validateErr error

	applied      []tools.BrowserInputRequest
	appliedTo    []string
	applyErr     error
	takeover     map[string]tools.BrowserTakeover
	takeoverErr  error
	takeoverCall []string
}

func (f *fakeInputProvider) ListPages(sessionID string) []tools.BrowserPage {
	out := make([]tools.BrowserPage, 0, len(f.pages))
	for _, page := range f.pages {
		if page.SessionID == sessionID {
			out = append(out, page)
		}
	}
	return out
}

func (f *fakeInputProvider) ValidateFramePage(sessionID, pageID string) error {
	if f.validateErr != nil {
		return f.validateErr
	}
	if f.allowed == nil {
		for _, page := range f.pages {
			if page.SessionID == sessionID && page.PageID == pageID {
				return nil
			}
		}
		return errors.New("unknown page")
	}
	if f.allowed[sessionID+"/"+pageID] {
		return nil
	}
	return errors.New("unknown page")
}

func (f *fakeInputProvider) ApplyBrowserInput(ctx context.Context, sessionID, pageID string, req tools.BrowserInputRequest) (tools.BrowserInputResult, error) {
	f.applied = append(f.applied, req)
	f.appliedTo = append(f.appliedTo, sessionID+"/"+pageID)
	if f.applyErr != nil {
		return tools.BrowserInputResult{}, f.applyErr
	}
	return tools.BrowserInputResult{PageID: pageID, Applied: len(req.Actions)}, nil
}

func (f *fakeInputProvider) SetBrowserTakeover(sessionID, pageID string, active bool, reason string) (tools.BrowserTakeover, error) {
	f.takeoverCall = append(f.takeoverCall, sessionID+"/"+pageID)
	if f.takeoverErr != nil {
		return tools.BrowserTakeover{}, f.takeoverErr
	}
	if f.takeover == nil {
		f.takeover = make(map[string]tools.BrowserTakeover)
	}
	key := sessionID + "/" + pageID
	if !active {
		delete(f.takeover, key)
		return tools.BrowserTakeover{}, nil
	}
	state := tools.BrowserTakeover{Active: true, Reason: reason, Notes: "notes"}
	f.takeover[key] = state
	return state, nil
}

func (f *fakeInputProvider) BrowserTakeoverState(sessionID, pageID string) tools.BrowserTakeover {
	return f.takeover[sessionID+"/"+pageID]
}

func newInputTestServer(t *testing.T, provider browserInputProvider, token string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	registerBrowserInputRoutesWithProvider(mux, func() browserInputProvider {
		if provider == nil {
			return nil
		}
		return provider
	}, withBearerAuthProvider(func() string { return token }), func() string { return token })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}
func postBrowserInputJSON(t *testing.T, srv *httptest.Server, path, token string, body any) (*http.Response, map[string]any) {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post %s: %v", path, err)
	}
	defer resp.Body.Close()
	var decoded map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&decoded)
	return resp, decoded
}

// TestBrowserInputRequiresAuthAndOwnership is the security core of the new surface:
// the same web token as the frame stream, and the SAME session-ownership gate — the
// input channel must not become a way to drive another session's page.
func TestBrowserInputRequiresAuthAndOwnership(t *testing.T) {
	provider := &fakeInputProvider{allowed: map[string]bool{"session-A/p1": true}}
	srv := newInputTestServer(t, provider, "secret-token")
	body := map[string]any{
		"session": "session-A",
		"page_id": "p1",
		"box":     map[string]int{"width": 640, "height": 400},
		"frame":   map[string]int{"width": 1280, "height": 800},
		"actions": []map[string]any{{"type": "click", "x": 10, "y": 10}},
	}

	// No token.
	resp, _ := postBrowserInputJSON(t, srv, "/browser/input", "", body)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without a token, got %d", resp.StatusCode)
	}
	// Wrong token.
	resp, _ = postBrowserInputJSON(t, srv, "/browser/input", "wrong", body)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 with a wrong token, got %d", resp.StatusCode)
	}
	// Owning session, header token: accepted.
	resp, _ = postBrowserInputJSON(t, srv, "/browser/input", "secret-token", body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for the owning session, got %d", resp.StatusCode)
	}
	// Query token is accepted too (the panel may send it that way).
	queryBody := body
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/browser/input?token=secret-token",
		bytes.NewReader(mustMarshal(t, queryBody)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	respQuery, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post with query token: %v", err)
	}
	defer respQuery.Body.Close()
	if respQuery.StatusCode != http.StatusOK {
		t.Fatalf("expected query-token auth to be accepted, got %d", respQuery.StatusCode)
	}

	// Cross-session page: 403 before any input is applied.
	crossBody := map[string]any{
		"session": "session-B",
		"page_id": "p1",
		"actions": []map[string]any{{"type": "key", "key": "Tab"}},
	}
	resp, _ = postBrowserInputJSON(t, srv, "/browser/input", "secret-token", crossBody)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for a cross-session page, got %d", resp.StatusCode)
	}
	if len(provider.applied) != 2 {
		t.Fatalf("only the two authorized batches should reach the service, got %d", len(provider.applied))
	}
}

// TestBrowserInputDefaultsToTheSessionsPage keeps the panel working before it has
// learned a page ID.
func TestBrowserInputDefaultsToTheSessionsPage(t *testing.T) {
	provider := &fakeInputProvider{pages: []tools.BrowserPage{{PageID: "latest", SessionID: "session-1"}}}
	srv := newInputTestServer(t, provider, "secret-token")
	resp, body := postBrowserInputJSON(t, srv, "/browser/input", "secret-token", map[string]any{
		"session": "session-1",
		"actions": []map[string]any{{"type": "key", "key": "Tab"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d (%v)", resp.StatusCode, body)
	}
	if len(provider.appliedTo) != 1 || provider.appliedTo[0] != "session-1/latest" {
		t.Fatalf("expected the request to resolve to the session's page, got %v", provider.appliedTo)
	}
	// A session with no pages is a 400 (the client must open a page first).
	resp, _ = postBrowserInputJSON(t, srv, "/browser/input", "secret-token", map[string]any{
		"session": "session-empty",
		"actions": []map[string]any{{"type": "key", "key": "Tab"}},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for a session without pages, got %d", resp.StatusCode)
	}
	// A missing session is a 400 too.
	resp, _ = postBrowserInputJSON(t, srv, "/browser/input", "secret-token", map[string]any{
		"actions": []map[string]any{{"type": "key", "key": "Tab"}},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for a missing session, got %d", resp.StatusCode)
	}
}

// TestBrowserInputPassesGeometryThrough verifies the box/frame/actions survive the
// HTTP boundary intact: a silently dropped `frame` would make every click scale
// against the wrong page size.
func TestBrowserInputPassesGeometryThrough(t *testing.T) {
	provider := &fakeInputProvider{allowed: map[string]bool{"session-1/p1": true}}
	srv := newInputTestServer(t, provider, "secret-token")
	resp, body := postBrowserInputJSON(t, srv, "/browser/input", "secret-token", map[string]any{
		"session": "session-1",
		"page_id": "p1",
		"box":     map[string]int{"width": 640, "height": 400},
		"frame":   map[string]int{"width": 1280, "height": 800},
		"actions": []map[string]any{
			{"type": "click", "x": 320, "y": 200, "button": "right", "click_count": 2},
			{"type": "scroll", "x": 100, "y": 100, "delta_y": 120},
			{"type": "key", "key": "Enter"},
			{"type": "type", "text": "hello"},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d (%v)", resp.StatusCode, body)
	}
	if len(provider.applied) != 1 {
		t.Fatalf("expected one batch, got %d", len(provider.applied))
	}
	got := provider.applied[0]
	if got.Box.Width != 640 || got.Box.Height != 400 || got.Frame.Width != 1280 || got.Frame.Height != 800 {
		t.Fatalf("geometry did not survive the request: %+v", got)
	}
	if len(got.Actions) != 4 {
		t.Fatalf("expected 4 actions, got %d", len(got.Actions))
	}
	if got.Actions[0].Button != "right" || got.Actions[0].ClickCount != 2 || got.Actions[0].X != 320 {
		t.Fatalf("click fields did not survive: %+v", got.Actions[0])
	}
	if got.Actions[1].DeltaY != 120 {
		t.Fatalf("wheel delta did not survive: %+v", got.Actions[1])
	}
	if got.Actions[3].Text != "hello" {
		t.Fatalf("text did not survive: %+v", got.Actions[3])
	}
	if body["applied"] != float64(4) {
		t.Fatalf("expected the applied count in the response, got %v", body["applied"])
	}
}

// TestBrowserInputErrorsMapToActionableStatuses pins the split that makes a failure
// debuggable from the panel: a bad request it can fix vs. a page it cannot.
func TestBrowserInputErrorsMapToActionableStatuses(t *testing.T) {
	provider := &fakeInputProvider{allowed: map[string]bool{"session-1/p1": true}}
	srv := newInputTestServer(t, provider, "secret-token")

	base := map[string]any{"session": "session-1", "page_id": "p1"}

	cases := []struct {
		name    string
		err     error
		want    int
		wantSub string
	}{
		{
			name:    "unmappable point is the client's problem",
			err:     errors.New("action 1 (click) at (2.0,200.0) cannot be mapped: the displayed box is 640x400 and the page viewport is 400x1200"),
			want:    http.StatusBadRequest,
			wantSub: "cannot be mapped",
		},
		{
			name:    "unsupported key is the client's problem",
			err:     errors.New(`action 1 (key): unsupported key "F13"`),
			want:    http.StatusBadRequest,
			wantSub: "unsupported key",
		},
		{
			name: "a page that went away is not",
			err:  errors.New(`browser page "p1" is not running`),
			want: http.StatusConflict,
		},
		{
			name: "a CDP failure is not",
			err:  errors.New(`action 1 (click) failed: context deadline exceeded`),
			want: http.StatusConflict,
		},
	}
	for _, tc := range cases {
		provider.applyErr = tc.err
		resp, body := postBrowserInputJSON(t, srv, "/browser/input", "secret-token", mergeMap(base, map[string]any{
			"actions": []map[string]any{{"type": "click", "x": 1, "y": 1}},
		}))
		if resp.StatusCode != tc.want {
			t.Fatalf("%s: expected %d, got %d (%v)", tc.name, tc.want, resp.StatusCode, body)
		}
		if tc.wantSub != "" {
			message, _ := body["error"].(string)
			if !strings.Contains(message, tc.wantSub) {
				t.Fatalf("%s: error body %q should mention %q", tc.name, message, tc.wantSub)
			}
		}
	}

	// A malformed body is a 400 rather than a 500.
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/browser/input", strings.NewReader("{not json"))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer secret-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post malformed body: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for a malformed body, got %d", resp.StatusCode)
	}
}

// TestBrowserTakeoverRoundTrip covers the human/agent switch: take, read, hand back.
func TestBrowserTakeoverRoundTrip(t *testing.T) {
	provider := &fakeInputProvider{allowed: map[string]bool{"session-1/p1": true}}
	srv := newInputTestServer(t, provider, "secret-token")

	if resp, _ := postBrowserInputJSON(t, srv, "/browser/takeover", "", map[string]any{"session": "session-1", "page_id": "p1", "active": true}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without a token, got %d", resp.StatusCode)
	}

	resp, body := postBrowserInputJSON(t, srv, "/browser/takeover", "secret-token", map[string]any{
		"session": "session-1", "page_id": "p1", "active": true, "reason": "logging in",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 taking over, got %d (%v)", resp.StatusCode, body)
	}
	if body["active"] != true || body["reason"] != "logging in" {
		t.Fatalf("unexpected takeover response %v", body)
	}

	// GET reports the live state.
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/browser/takeover?session=session-1&page=p1", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer secret-token")
	getResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get takeover: %v", err)
	}
	defer getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 reading the state, got %d", getResp.StatusCode)
	}
	var state map[string]any
	if err := json.NewDecoder(getResp.Body).Decode(&state); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if state["active"] != true {
		t.Fatalf("expected the takeover to be reported active, got %v", state)
	}

	// Hand back.
	resp, body = postBrowserInputJSON(t, srv, "/browser/takeover", "secret-token", map[string]any{
		"session": "session-1", "page_id": "p1", "active": false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 handing back, got %d (%v)", resp.StatusCode, body)
	}
	if body["active"] != false {
		t.Fatalf("expected inactive after hand-back, got %v", body)
	}

	// Cross-session takeover is a 403.
	resp, _ = postBrowserInputJSON(t, srv, "/browser/takeover", "secret-token", map[string]any{
		"session": "session-2", "page_id": "p1", "active": true,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for a cross-session takeover, got %d", resp.StatusCode)
	}
}

// TestBrowserInputRouteRegisteredInHandler proves the routes are mounted on the real
// handler (a route miss answers with Go's plain-text 404, not a JSON error body).
func TestBrowserInputRouteRegisteredInHandler(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.WebToken = "secret-token"
	manager := newTestManager(t, cfg)
	caller := &stubCaller{responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("done")}}}}
	service := backend.NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg))
	server := httptest.NewServer(NewHandler(manager, service, nil, nil, nil, nil, nil))
	defer server.Close()

	for _, path := range []string{"/browser/input", "/browser/takeover"} {
		req, err := http.NewRequest(http.MethodPost, server.URL+path, strings.NewReader("{}"))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer secret-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post %s: %v", path, err)
		}
		var body map[string]any
		decodeErr := json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			t.Fatalf("%s: route is not registered (got a 404)", path)
		}
		// The empty body has no session, so the handler itself runs and answers
		// with a JSON error — the proof that the route (not a mux miss) handled it.
		if decodeErr != nil || body["error"] == nil {
			t.Fatalf("%s: expected a JSON error body proving the route is registered (status %d)", path, resp.StatusCode)
		}
	}
}

// TestBrowserInputProviderUnavailable answers 404 rather than panicking when the
// browser is not configured at all.
func TestBrowserInputProviderUnavailable(t *testing.T) {
	srv := newInputTestServer(t, nil, "secret-token")
	resp, body := postBrowserInputJSON(t, srv, "/browser/input", "secret-token", map[string]any{"session": "s"})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", resp.StatusCode)
	}
	if body["error"] == nil {
		t.Fatalf("expected a JSON error body, got %v", body)
	}
}

func mustMarshal(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return data
}

func mergeMap(base, extra map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(extra))
	for key, value := range base {
		out[key] = value
	}
	for key, value := range extra {
		out[key] = value
	}
	return out
}
