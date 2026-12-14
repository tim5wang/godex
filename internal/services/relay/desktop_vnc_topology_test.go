package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// The three topologies a remote-screen view can run in, and why each one is a test.
//
// A node's Web UI once listed a node as reachable and could not open its screen:
// /api/control/nodes goes through the CenterBridge, so the list showed what the CENTER
// has, while DesktopVNCHandler.dial() only knew "in-process" and "this instance's own
// hub". A node connected to the center is in neither, so every view attempt answered
// "relay node offline". The bridge is the third path; these tests pin all three so the
// fix cannot quietly break the two that already worked.
//
// They are separate because the failure modes are separate: an in-process dial that
// started riding the relay would need the machine to relay to itself, and a hub dial
// that fell through to the center would send the traffic one hop too far.

// startCenterForwardSurface boots the center half the bridge actually talks to: a hub
// with one real node agent attached, and the forward endpoint that multiplexes
// tcp_open/tcp_data frames into that node's dials.
//
// The real Agent is used rather than a stubbed node so the FrameTCPOpen handling, the
// ForwardAllow check and the bidirectional pump are all production code — the same
// reason TestDesktopVNCBridgesRFBOverRelay does it.
func startCenterForwardSurface(t *testing.T, nodeID string, allow []string) *httptest.Server {
	t.Helper()
	centerHub, centerWS := serveRelayHub(t, func(id, credential string) bool {
		return id == nodeID && credential == "ck_secret"
	})
	connectNodeWithAllowlist(t, centerHub, centerWS, nodeID, allow)

	centerMux := http.NewServeMux()
	centerMux.Handle("/control/nodes/{id}/forward", NewForwardHandler(centerHub, nil))
	// The /api prefix mirrors the deployment: the center serves relay endpoints under
	// /api and the web ui strips it (see ForwardWSURL's comment).
	centerSrv := httptest.NewServer(http.StripPrefix("/api", centerMux))
	t.Cleanup(centerSrv.Close)
	return centerSrv
}

// centerForwardDial is the bridge's production shape: open one forward session to the
// center and ask it for one byte stream to target on the node.
//
// httpapi.CenterBridge.OpenNodeStream is this exact sequence (ForwardWSURL → DialForward
// → Open) plus a session-lifetime wrapper; it cannot be called from this package because
// httpapi imports relay, not the other way round.
func centerForwardDial(centerSrv *httptest.Server) func(ctx context.Context, nodeID, target string) (io.ReadWriteCloser, error) {
	return func(ctx context.Context, nodeID, target string) (io.ReadWriteCloser, error) {
		wsURL, err := ForwardWSURL(centerSrv.URL, nodeID)
		if err != nil {
			return nil, err
		}
		client, err := DialForward(ctx, wsURL, "tok_center")
		if err != nil {
			return nil, err
		}
		stream, err := client.Open(target)
		if err != nil {
			_ = client.Close()
			return nil, err
		}
		return &testBridgeStream{ReadWriteCloser: stream, session: client}, nil
	}
}

// testBridgeStream closes the forward session together with its one stream.
type testBridgeStream struct {
	io.ReadWriteCloser
	session io.Closer
}

func (s *testBridgeStream) Close() error {
	err := s.ReadWriteCloser.Close()
	return err
}

// speakRFBFrame opens the media WebSocket for nodeID and returns the first framebuffer.
func speakRFBFrame(t *testing.T, server *httptest.Server, nodeID string) []byte {
	t.Helper()
	session := createSession(t, server, nodeID)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.DefaultDialer.DialContext(ctx,
		desktopVNCURL(server, nodeID)+"&session="+session.SessionID, nil)
	if err != nil {
		t.Fatalf("ws dial node=%s: %v", nodeID, err)
	}
	defer conn.Close()
	return speakRFB(t, conn)
}

// TestDesktopVNCCrossNodeThroughCenterBridge is scenario 1: a NODE of a center (its own
// hub holds nobody) watching a node that is connected to the CENTER.
//
// This is the reported defect. Before the bridge path, dial() had no third answer and
// this exact shape answered "relay node offline" while the same node was listed online.
func TestDesktopVNCCrossNodeThroughCenterBridge(t *testing.T) {
	pixel := [4]byte{0x0a, 0x0b, 0x0c, 0x0d}
	rfb := startFakeRFBServer(t, pixel)

	centerSrv := startCenterForwardSurface(t, "node-remote", []string{"127.0.0.1:*"})

	// The local instance: a hub that hosts nothing. noCenterDial counters prove the
	// fallback is taken and the local hub is genuinely empty first.
	localHub, _ := serveRelayHub(t, func(string, string) bool { return false })
	var centerDialCalls, centerKnownCalls atomic.Int32

	handler := NewDesktopVNCHandler(localHub, nil)
	handler.Target = rfb.addr
	handler.IdleTimeout = 10 * time.Second
	handler.SetCenterDial(
		func(ctx context.Context, nodeID, target string) (io.ReadWriteCloser, error) {
			centerDialCalls.Add(1)
			return centerForwardDial(centerSrv)(ctx, nodeID, target)
		},
		func(context.Context, string) bool {
			centerKnownCalls.Add(1)
			return true
		},
	)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	frame := speakRFBFrame(t, server, "node-remote")
	if len(frame) != frameWidth*frameHeight*4 {
		t.Fatalf("frame length = %d, want %d", len(frame), frameWidth*frameHeight*4)
	}
	for i := 0; i < len(frame); i += 4 {
		if [4]byte(frame[i:i+4]) != pixel {
			t.Fatalf("pixel at %d = %x, want %x (bytes came from the wrong node)",
				i, frame[i:i+4], pixel)
		}
	}
	if centerDialCalls.Load() == 0 {
		t.Fatal("the center bridge was never asked to dial: the view did not use the new path")
	}
	if got := centerKnownCalls.Load(); got != 0 {
		t.Fatalf("center node lookup ran %d times on a SUCCESSFUL dial, want 0: "+
			"the lookup only explains a failure, so a working view must not pay for it", got)
	}
}

// TestDesktopVNCLocalNodeStillDialsInProcess is scenario 2: the center watching ITS OWN
// screen. It must not go through the relay or the bridge — this machine is the target.
func TestDesktopVNCLocalNodeStillDialsInProcess(t *testing.T) {
	pixel := [4]byte{0x21, 0x22, 0x23, 0x24}
	rfb := startFakeRFBServer(t, pixel)

	centerSrv := startCenterForwardSurface(t, "node-remote", []string{"127.0.0.1:*"})
	localHub, _ := serveRelayHub(t, func(string, string) bool { return false })

	var centerDialCalls atomic.Int32
	handler := NewDesktopVNCHandler(localHub, nil)
	handler.Target = rfb.addr
	handler.IdleTimeout = 10 * time.Second
	handler.SetLocalNode("node-self", DialLocalTCP)
	handler.SetCenterDial(
		func(ctx context.Context, nodeID, target string) (io.ReadWriteCloser, error) {
			centerDialCalls.Add(1)
			return centerForwardDial(centerSrv)(ctx, nodeID, target)
		},
		func(context.Context, string) bool { return true },
	)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	frame := speakRFBFrame(t, server, "node-self")
	if len(frame) != frameWidth*frameHeight*4 {
		t.Fatalf("frame length = %d, want %d", len(frame), frameWidth*frameHeight*4)
	}
	if centerDialCalls.Load() != 0 {
		t.Fatal("the center bridge was used for this machine's own screen")
	}
}

// TestDesktopVNCHubNodeStillUsesLocalHub is scenario 3: a node connected to THIS
// instance. The hub path must still be preferred; a fix for the bridge that routed
// every node through the center would add a hop and a second authorization decision.
func TestDesktopVNCHubNodeStillUsesLocalHub(t *testing.T) {
	pixel := [4]byte{0x31, 0x32, 0x33, 0x34}
	rfb := startFakeRFBServer(t, pixel)

	hub, hubServer := newTestHub(func(nodeID, credential string) bool { return true })
	t.Cleanup(func() { hubServer.Close(); _ = hub.Shutdown(context.Background()) })
	node := NewAgent(AgentConfig{
		CenterURL:    "ws" + strings.TrimPrefix(hubServer.URL, "http"),
		NodeID:       "node-local",
		Credential:   "ck_secret",
		Version:      "v1.2.0",
		ForwardAllow: []string{rfb.addr},
	})
	if err := node.Start(context.Background()); err != nil {
		t.Fatalf("agent start: %v", err)
	}
	t.Cleanup(func() { _ = node.Stop(context.Background()) })
	waitOnline(t, hub, "node-local")

	var centerDialCalls atomic.Int32
	handler := NewDesktopVNCHandler(hub, nil)
	handler.Target = rfb.addr
	handler.IdleTimeout = 10 * time.Second
	handler.SetCenterDial(
		func(context.Context, string, string) (io.ReadWriteCloser, error) {
			centerDialCalls.Add(1)
			return nil, fmt.Errorf("center must not be dialed for a node on the local hub")
		},
		func(context.Context, string) bool { return true },
	)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	frame := speakRFBFrame(t, server, "node-local")
	if len(frame) != frameWidth*frameHeight*4 {
		t.Fatalf("frame length = %d, want %d", len(frame), frameWidth*frameHeight*4)
	}
	if centerDialCalls.Load() != 0 {
		t.Fatal("a node on the local hub was dialed through the center")
	}
}

// TestDesktopVNCNotLocalIsNotReportedAsForwardDenied is the SECOND defect on the card:
// the two failures must not share one message.
//
// "This instance cannot see that node" was surfacing as forward_allow advice, and that
// advice is what sent an operator to edit a configuration on a machine that was never
// involved in the failure. The response must name the topology and must not mention the
// allowlist at all.
func TestDesktopVNCNotLocalIsNotReportedAsForwardDenied(t *testing.T) {
	localHub, _ := serveRelayHub(t, func(string, string) bool { return false })

	handler := NewDesktopVNCHandler(localHub, nil)
	handler.Target = "127.0.0.1:5900"
	// No SetCenterDial: this instance has no center, so the node is simply not here.
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	session := createSession(t, server, "node-elsewhere")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, response, err := websocket.DefaultDialer.DialContext(ctx,
		desktopVNCURL(server, "node-elsewhere")+"&session="+session.SessionID, nil)
	if err == nil {
		t.Fatal("expected the upgrade to fail for a node this instance cannot reach")
	}
	if response == nil {
		t.Fatalf("no HTTP response captured: %v", err)
	}
	body := readBody(t, response)

	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (not 409, which means \"the target refused the dial\"): %s",
			response.StatusCode, body)
	}
	var payload struct {
		Error string `json:"error"`
		Hint  string `json:"hint"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode refusal %s: %v", body, err)
	}
	if payload.Code != "node_not_local" {
		t.Fatalf("code = %q, want node_not_local (the frontend keys its wording off it)", payload.Code)
	}
	// The sentence has to be actionable: name where the screen IS reachable.
	if !strings.Contains(payload.Hint, "center") {
		t.Fatalf("hint %q does not say to open the screen from the center", payload.Hint)
	}
	// And it must not send anyone to the allowlist, which is the whole defect.
	for _, wrong := range []string{"forward_allow", "allowlist", "Screen Sharing"} {
		if strings.Contains(body, wrong) {
			t.Fatalf("refusal %s mentions %q: this failure is not fixed there", body, wrong)
		}
	}
}

// TestDesktopVNCCenterRefusalKeepsItsOwnAttribution is the other half of the split: when
// the CENTER is the hop that refused, its refusal is the real reason and keeps its own
// hint. Falling back to "not reachable from here" would hide a genuine allowlist or
// closed-port problem one hop away.
func TestDesktopVNCCenterRefusalKeepsItsOwnAttribution(t *testing.T) {
	localHub, _ := serveRelayHub(t, func(string, string) bool { return false })

	handler := NewDesktopVNCHandler(localHub, nil)
	handler.Target = "127.0.0.1:5900"
	handler.SetCenterDial(
		func(context.Context, string, string) (io.ReadWriteCloser, error) {
			return nil, fmt.Errorf("%w: 127.0.0.1:5900", ErrDesktopForwardNotAllowed)
		},
		// The center HAS the node, so its refusal is the answer.
		func(context.Context, string) bool { return true },
	)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	session := createSession(t, server, "node-remote")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, response, err := websocket.DefaultDialer.DialContext(ctx,
		desktopVNCURL(server, "node-remote")+"&session="+session.SessionID, nil)
	if err == nil {
		t.Fatal("expected the upgrade to fail")
	}
	if response == nil {
		t.Fatalf("no HTTP response captured: %v", err)
	}
	body := readBody(t, response)
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", response.StatusCode, body)
	}
	if !strings.Contains(body, "forward_allow") {
		t.Fatalf("refusal %s lost the allowlist hint the center's own refusal provides", body)
	}
	if strings.Contains(body, "node_not_local") {
		t.Fatalf("refusal %s blamed the topology while the center was the refusing hop", body)
	}
}

// readBody drains and closes a refusal body so callers can assert on it.
func readBody(t *testing.T, response *http.Response) string {
	t.Helper()
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	return string(body)
}

// TestDesktopVNCReachableThroughNamesTheHop is what makes the frontend's wording
// possible: the ticket must say which hop the session will dial, because the media
// socket's own refusal never reaches the browser (a pre-upgrade refusal is code 1006
// with no body). An empty answer is the meaningful one — it says "no hop here".
func TestDesktopVNCReachableThroughNamesTheHop(t *testing.T) {
	// The validator must ACCEPT the node it is about to admit: a hub that refuses
	// every credential never registers it, and the test would then be asserting
	// "hub" against a hub that holds nothing.
	localHub, localWS := serveRelayHub(t, func(nodeID, credential string) bool {
		return nodeID == "node-on-hub" && credential == "ck_secret"
	})
	connectNodeWithAllowlist(t, localHub, localWS, "node-on-hub", []string{"*:*"})

	handler := NewDesktopVNCHandler(localHub, nil)
	handler.SetLocalNode("node-self", DialLocalTCP)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	if got := createSession(t, server, "node-self").ReachableThrough; got != "local" {
		t.Errorf("this machine's own ticket = %q, want local", got)
	}
	if got := createSession(t, server, "node-on-hub").ReachableThrough; got != "hub" {
		t.Errorf("hub-node ticket = %q, want hub", got)
	}
	// "none" is EXPLICIT on purpose: an omitted field must keep meaning "this server
	// cannot answer" across a version skew, not "there is no hop".
	if got := createSession(t, server, "node-nowhere").ReachableThrough; got != "none" {
		t.Errorf("unreachable node ticket = %q, want none", got)
	}

	// With a center bridge wired, a node this hub does not hold is reachable THROUGH
	// the center, which is the reported topology and must not read as "no hop".
	handler.SetCenterDial(func(context.Context, string, string) (io.ReadWriteCloser, error) {
		return nil, fmt.Errorf("not dialed by this test")
	}, nil)
	if got := createSession(t, server, "node-nowhere").ReachableThrough; got != "center" {
		t.Errorf("center-node ticket = %q, want center", got)
	}
}
