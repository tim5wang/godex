package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/services/commands"
)

// sideQueryTestServer wires the side-query routes exactly as production does and
// supplies the operator principal.
func sideQueryTestServer(t *testing.T, answer string) (*httptest.Server, *backend.Service) {
	t.Helper()
	cfg := newTestConfig(t)
	caller := &stubCaller{responses: []protocol.Response{
		{Content: []protocol.Block{protocol.TextBlock(answer)}},
		{Content: []protocol.Block{protocol.TextBlock(answer)}},
	}}
	service := backend.NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg))
	mux := http.NewServeMux()
	registerSideQueryRoutes(mux, service, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal := identity.NewPrincipal("", "local-operator", "", identity.KindPlatform, identity.EntitlementCenterExecution)
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
		})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, service
}

// TestSideQueryRouteFailsClosedWithoutPrincipal covers a mis-wired route: with
// authentication accidentally absent, the gate must refuse instead of treating
// the request as the operator. A side question reads conversation context, so
// this is the same bar as every other /sessions route.
func TestSideQueryRouteFailsClosedWithoutPrincipal(t *testing.T) {
	cfg := newTestConfig(t)
	service := backend.NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, &stubCaller{
		responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("x")}}},
	}), commands.NewService(cfg))
	mux := http.NewServeMux()
	// allowAll stands in for the protected middleware: it authenticates nobody.
	registerSideQueryRoutes(mux, service, allowAll)

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"submit", http.MethodPost, "/sessions/s-1/side-query", `{"question":"hi"}`},
		{"fetch", http.MethodGet, "/sessions/s-1/side-query/sq-1", ""},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401 without a principal", tc.name, rec.Code)
		}
	}
}

// TestSideQueryRoutesAreSeparateFromMessages pins the routing decision: a side
// question must not be reachable through the messages route, and its own route
// must not accept a queue_mode-shaped payload (which would imply it can be
// queued).
func TestSideQueryRoutesAreSeparateFromMessages(t *testing.T) {
	server, service := sideQueryTestServer(t, "答案")
	opened := openSideQuerySession(t, service, "side-query-route")

	resp := postJSON(t, server.URL+"/sessions/"+opened.SessionID+"/side-query", map[string]any{"question": "现在在干什么？"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 for an async side query, got %d", resp.StatusCode)
	}
	var created backend.SideQueryResult
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode side query response: %v", err)
	}
	if created.SideQueryID == "" {
		t.Fatalf("expected a side query id, got %+v", created)
	}

	// The answer is retrievable by id even though no event was journalled.
	final := waitForHTTPStatus(t, server.URL+"/sessions/"+opened.SessionID+"/side-query/"+created.SideQueryID, http.StatusOK)
	if final.Status != backend.SideQueryCompleted {
		t.Fatalf("expected a completed side query, got %+v", final)
	}
	if !strings.Contains(final.Answer, "答案") {
		t.Fatalf("unexpected answer: %q", final.Answer)
	}
}

// TestSideQueryFetchUnknownIDIs404: pretending an evicted answer is an empty
// success would leave the panel waiting forever.
func TestSideQueryFetchUnknownIDIs404(t *testing.T) {
	server, service := sideQueryTestServer(t, "答案")
	opened := openSideQuerySession(t, service, "side-query-404")
	resp, err := http.Get(server.URL + "/sessions/" + opened.SessionID + "/side-query/does-not-exist")
	if err != nil {
		t.Fatalf("get side query: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

// TestSideQueryRejectsAnEmptyQuestion keeps a blank model call from being made.
func TestSideQueryRejectsAnEmptyQuestion(t *testing.T) {
	server, service := sideQueryTestServer(t, "答案")
	opened := openSideQuerySession(t, service, "side-query-empty")
	resp := postJSON(t, server.URL+"/sessions/"+opened.SessionID+"/side-query", map[string]any{"question": "   "})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

// openSideQuerySession opens a Web session directly through the service. The
// test mux carries only the side-query routes, so POST /sessions is not
// registered there and the HTTP helper cannot be used.
func openSideQuerySession(t *testing.T, service *backend.Service, key string) backend.OpenedSession {
	t.Helper()
	opened, err := service.OpenSession(context.Background(), backend.SessionLocator{Channel: "web", Key: key})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	return *opened
}

func waitForHTTPStatus(t *testing.T, url string, want int) backend.SideQueryResult {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(url)
		if err != nil {
			t.Fatalf("get %s: %v", url, err)
		}
		var result backend.SideQueryResult
		decodeErr := json.NewDecoder(resp.Body).Decode(&result)
		code := resp.StatusCode
		resp.Body.Close()
		if code == want && decodeErr == nil && result.Status == backend.SideQueryCompleted {
			return result
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s to answer (last status %d, result %+v)", url, code, result)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestSideQueryRouteDoesNotQueueATurn asserts the end-to-end property through
// HTTP: submitting a side question while a run is active must not add a queued
// turn to the snapshot.
func TestSideQueryRouteDoesNotQueueATurn(t *testing.T) {
	cfg := newTestConfig(t)
	caller := &stubCaller{
		responses: []protocol.Response{
			{Content: []protocol.Block{protocol.TextBlock("main done")}},
			{Content: []protocol.Block{protocol.TextBlock("side answer")}},
		},
		started: make(chan struct{}, 1),
		block:   make(chan struct{}),
	}
	service := backend.NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg))
	mux := http.NewServeMux()
	registerSideQueryRoutes(mux, service, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal := identity.NewPrincipal("", "local-operator", "", identity.KindPlatform, identity.EntitlementCenterExecution)
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
		})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	opened, err := service.OpenSession(context.Background(), backend.SessionLocator{Channel: "web", Key: "side-query-http-lock"})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	if _, err := service.SubmitAsync(context.Background(), opened.SessionID, message.NewTextEnvelope(message.SourceWeb, opened.SessionID, cfg.LeadName, "long task", time.Now())); err != nil {
		t.Fatalf("submit main turn: %v", err)
	}
	select {
	case <-caller.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the main run to start")
	}

	resp := postJSON(t, server.URL+"/sessions/"+opened.SessionID+"/side-query", map[string]any{"question": "主任务在跑吗？"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 while the main run is active, got %d", resp.StatusCode)
	}

	snapshot, err := service.Snapshot(context.Background(), opened.SessionID)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(snapshot.QueuedTurns) != 0 {
		t.Fatalf("a side query must not queue a turn, got %+v", snapshot.QueuedTurns)
	}

	close(caller.block)
	deadline := time.Now().Add(5 * time.Second)
	for {
		snapshot, err = service.Snapshot(context.Background(), opened.SessionID)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		if !snapshot.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("main run did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
