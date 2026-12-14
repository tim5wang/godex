package httpapi

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/services/relay"
	"github.com/tim5wang/godex/internal/tools"
)

// Why these tests live in this package: they pin the TRANSPORT of the browser
// dock frame stream through a real relay hop (hub + node agent + proxy handler,
// all in-process). A remote panel could not show a picture at all — the
// WebSocket upgrade died at the node's own upgrader with a 400 — and the fix is
// a flushed SSE stream instead. httpapi already imports relay, so the end-to-end
// shape can be exercised here without an import cycle.

const relayFramesNodeID = "node-frames"
const relayFramesCredential = "ck_frames_test"

// newRelayedFramesServer wires the frames routes into a node agent, connects it
// to a hub, and exposes the center-side proxy path. It returns the proxy URL
// prefix (/control/nodes/{id}/proxy) plus the hub so callers can assert liveness.
func newRelayedFramesServer(t *testing.T, provider browserFrameProvider, token string) (*httptest.Server, *relay.Hub) {
	t.Helper()

	// The node's own API surface: the real frames routes behind the same auth.
	nodeMux := http.NewServeMux()
	registerBrowserFrameRoutesWithProvider(nodeMux, func() browserFrameProvider { return provider },
		withBearerAuthProvider(func() string { return token }), func() string { return token })

	hub := relay.NewHub(func(nodeID, credential string) bool {
		return nodeID == relayFramesNodeID && credential == relayFramesCredential
	})
	hubServer := httptest.NewServer(hub)
	t.Cleanup(func() {
		_ = hub.Shutdown(context.Background())
		hubServer.Close()
	})
	agent := relay.NewAgent(relay.AgentConfig{
		CenterURL:  "ws" + strings.TrimPrefix(hubServer.URL, "http"),
		NodeID:     relayFramesNodeID,
		Credential: relayFramesCredential,
		Handler:    nodeMux,
	})
	if err := agent.Start(context.Background()); err != nil {
		t.Fatalf("start relay agent: %v", err)
	}
	t.Cleanup(func() { _ = agent.Stop(context.Background()) })

	deadline := time.Now().Add(3 * time.Second)
	for !hub.IsOnline(relayFramesNodeID) {
		if time.Now().After(deadline) {
			t.Fatal("node never came online")
		}
		time.Sleep(10 * time.Millisecond)
	}

	proxy := relay.NewProxyHandler(hub, nil)
	centerMux := http.NewServeMux()
	centerMux.Handle("/control/nodes/{id}/proxy/", proxy)
	srv := httptest.NewServer(centerMux)
	t.Cleanup(srv.Close)
	return srv, hub
}

// TestBrowserFramesStreamWorksThroughRelay is the regression test for the remote
// dock defect: it drives the SSE frame stream through a real relay hop and
// requires an actual frame to arrive.
func TestBrowserFramesStreamWorksThroughRelay(t *testing.T) {
	provider := &fakeFrameProvider{
		allowed: map[string]bool{"session-1/p1": true},
		frames:  []tools.BrowserFrame{{PageID: "p1", Codec: "jpeg", JPEG: []byte("jpeg-bytes"), Width: 640, Height: 480}},
	}
	srv, _ := newRelayedFramesServer(t, provider, "secret-token")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		srv.URL+"/control/nodes/"+relayFramesNodeID+"/proxy/browser/frames/stream?session=session-1&page=p1", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("stream through relay: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, body)
	}
	// The transport has to stay a live event stream; a buffered JSON body would
	// read as "one frame at the end", which looks identical to a broken stream.
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream through the relay, got %q", ct)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if !strings.Contains(payload, `"page_id":"p1"`) || !strings.Contains(payload, `"codec":"jpeg"`) {
			t.Fatalf("unexpected frame payload: %s", payload)
		}
		return // a real frame arrived through the relay hop
	}
	t.Fatal("the frame stream ended without delivering a frame through the relay hop")
}

// TestBrowserFramesWSUpgradeFailsThroughRelay documents WHY the panel uses SSE:
// a WebSocket upgrade cannot traverse this path. If a future change makes relay
// upgrades work, this test fails and the panel can be migrated back on purpose
// instead of by accident.
func TestBrowserFramesWSUpgradeFailsThroughRelay(t *testing.T) {
	provider := &fakeFrameProvider{
		allowed: map[string]bool{"session-1/p1": true},
		frames:  []tools.BrowserFrame{{PageID: "p1", JPEG: []byte("jpeg-bytes")}},
	}
	srv, _ := newRelayedFramesServer(t, provider, "secret-token")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		srv.URL+"/control/nodes/"+relayFramesNodeID+"/proxy/browser/frames?session=session-1&page=p1", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upgrade attempt through relay: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusSwitchingProtocols {
		t.Fatal("the relay forward path carried a WebSocket upgrade: the SSE workaround may now be replaceable, revisit the panel transport")
	}
	// The upgrade headers do not survive the hop, so the node's own upgrader
	// refuses the request. Anything but 101 proves the path cannot upgrade — the
	// exact fact that made remote dock frames black.
}

// TestBrowserFramesStreamRefusalsMatchWebSocket keeps the two transports from
// drifting: "no page yet" (404) and "not this session's page" (403 with the
// machine-readable reclaim code) must answer identically on both, because the
// panel's recovery logic branches on those codes and not on the transport.
func TestBrowserFramesStreamRefusalsMatchWebSocket(t *testing.T) {
	cases := []struct {
		name     string
		provider *fakeFrameProvider
		query    string
		status   int
		code     string
	}{
		{
			name:     "no pages in session",
			provider: &fakeFrameProvider{},
			query:    "session=session-1",
			status:   http.StatusNotFound,
		},
		{
			name:     "page not in session",
			provider: &fakeFrameProvider{allowed: map[string]bool{"session-1/p1": true}},
			query:    "session=session-1&page=other-page",
			status:   http.StatusForbidden,
			code:     framePageReclaimedCode,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newRelayedFramesServer(t, tc.provider, "secret-token")
			for _, path := range []string{"/browser/frames", "/browser/frames/stream"} {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				req, err := http.NewRequestWithContext(ctx, http.MethodGet,
					srv.URL+"/control/nodes/"+relayFramesNodeID+"/proxy"+path+"?"+tc.query, nil)
				if err != nil {
					cancel()
					t.Fatalf("new request: %v", err)
				}
				req.Header.Set("Authorization", "Bearer secret-token")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					cancel()
					t.Fatalf("%s through relay: %v", path, err)
				}
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
				cancel()
				if resp.StatusCode != tc.status {
					t.Fatalf("%s: expected %d, got %d: %s", path, tc.status, resp.StatusCode, body)
				}
				if tc.code != "" && !strings.Contains(string(body), tc.code) {
					t.Fatalf("%s: expected the refusal to carry %q, got %s", path, tc.code, body)
				}
			}
		})
	}
}
