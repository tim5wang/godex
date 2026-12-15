package relay

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/tim5wang/godex/internal/core/identity"
)

// desktopAuditSink collects session audit events behind a mutex: creation is
// recorded on the request goroutine, the end record on the bridge goroutine.
type desktopAuditSink struct {
	mu     sync.Mutex
	events []DesktopAudit
}

func (s *desktopAuditSink) record(event DesktopAudit) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

func (s *desktopAuditSink) snapshot() []DesktopAudit {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]DesktopAudit(nil), s.events...)
}

// waitForDesktopEvents polls until the sink holds want events.
func waitForDesktopEvents(t *testing.T, sink *desktopAuditSink, want int) []DesktopAudit {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if events := sink.snapshot(); len(events) >= want {
			return events
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("recorded %d desktop events within the deadline, want %d: %#v",
		len(sink.snapshot()), want, sink.snapshot())
	return nil
}

// fakeRFBServer is a minimal RFB 3.8 server: version handshake, security type
// None, ServerInit, and one raw FramebufferUpdate per request.
//
// It exists so the bridge is verified against a REAL RFB exchange rather than a
// byte echo: an echo would pass even if the center reordered or split the
// handshake, which is exactly what a byte-pump bug looks like.
type fakeRFBServer struct {
	addr string
	// pixel is the 4-byte value repeated across the frame, so the client can
	// assert the bytes it received are the frame and not a handshake remnant.
	pixel [4]byte
}

func startFakeRFBServer(t *testing.T, pixel [4]byte) *fakeRFBServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("rfb listen: %v", err)
	}
	server := &fakeRFBServer{addr: ln.Addr().String(), pixel: pixel}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go server.serve(conn)
		}
	}()
	return server
}

// frameWidth/frameHeight keep the payload small; RFB carries them in ServerInit.
const (
	frameWidth  = 2
	frameHeight = 2
)

func (s *fakeRFBServer) serve(conn net.Conn) {
	defer conn.Close()
	// ProtocolVersion: 3.8 is what noVNC and macOS' server negotiate.
	if _, err := io.WriteString(conn, "RFB 003.008\n"); err != nil {
		return
	}
	version := make([]byte, 12)
	if _, err := io.ReadFull(conn, version); err != nil {
		return
	}
	// One security type: 1 (None). The real macOS server offers type 30 (Apple
	// DH) instead, which is exercised by the manual/live run, not by a fake.
	if _, err := conn.Write([]byte{1, 1}); err != nil {
		return
	}
	chosen := make([]byte, 1)
	if _, err := io.ReadFull(conn, chosen); err != nil {
		return
	}
	if _, err := conn.Write([]byte{0, 0, 0, 0}); err != nil { // SecurityResult OK
		return
	}
	// ClientInit (shared flag), then ServerInit.
	clientInit := make([]byte, 1)
	if _, err := io.ReadFull(conn, clientInit); err != nil {
		return
	}
	serverInit := make([]byte, 0, 24)
	serverInit = binary.BigEndian.AppendUint16(serverInit, frameWidth)
	serverInit = binary.BigEndian.AppendUint16(serverInit, frameHeight)
	// PixelFormat: 32bpp, depth 24, big-endian, true-colour, max 255, shifts 16/8/0.
	serverInit = append(serverInit, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0)
	name := "godex-fake-rfb"
	serverInit = binary.BigEndian.AppendUint32(serverInit, uint32(len(name)))
	serverInit = append(serverInit, name...)
	if _, err := conn.Write(serverInit); err != nil {
		return
	}

	for {
		header := make([]byte, 1)
		if _, err := io.ReadFull(conn, header); err != nil {
			return
		}
		switch header[0] {
		case 3: // FramebufferUpdateRequest
			request := make([]byte, 9)
			if _, err := io.ReadFull(conn, request); err != nil {
				return
			}
			if err := s.writeFrame(conn); err != nil {
				return
			}
		case 2, 4, 5, 6: // SetPixelFormat / KeyEvent / PointerEvent / ClientCutText
			// Sizes are fixed except ClientCutText; the tests never send it.
			sizes := map[byte]int{2: 19, 4: 7, 5: 5}
			if size, ok := sizes[header[0]]; ok {
				if _, err := io.ReadFull(conn, make([]byte, size)); err != nil {
					return
				}
			}
		default:
			return
		}
	}
}

// writeFrame sends one raw FramebufferUpdate covering the whole 2x2 desktop.
func (s *fakeRFBServer) writeFrame(conn net.Conn) error {
	frame := []byte{0, 0} // message-type 0 (FramebufferUpdate), padding
	frame = binary.BigEndian.AppendUint16(frame, 1)
	frame = binary.BigEndian.AppendUint16(frame, 0) // x
	frame = binary.BigEndian.AppendUint16(frame, 0) // y
	frame = binary.BigEndian.AppendUint16(frame, frameWidth)
	frame = binary.BigEndian.AppendUint16(frame, frameHeight)
	frame = binary.BigEndian.AppendUint32(frame, 0) // encoding: raw
	for i := 0; i < frameWidth*frameHeight; i++ {
		frame = append(frame, s.pixel[:]...)
	}
	_, err := conn.Write(frame)
	return err
}

// desktopVNCURL returns the center-side WS URL for a handler test server.
func desktopVNCURL(server *httptest.Server, nodeID string) string {
	return "ws" + strings.TrimPrefix(server.URL, "http") + "/desktop/vnc?node=" + nodeID
}

// createSession mints a ticket the same way the browser does: an ordinary POST
// through the credential + NodeAccess gate.
func createSession(t *testing.T, server *httptest.Server, nodeID string) DesktopSession {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, server.URL+"/desktop/vnc/session?node="+nodeID, nil)
	if err != nil {
		t.Fatalf("build session request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("create session: status=%d body=%s", response.StatusCode, body)
	}
	var session DesktopSession
	if err := json.NewDecoder(response.Body).Decode(&session); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	return session
}

// speakRFB performs the client half of an RFB 3.8 handshake over a WebSocket and
// returns the framebuffer bytes of the first frame.
//
// This is the acceptance check the card asks for: "完成 RFB 3.8 握手并拿到首帧字节".
func speakRFB(t *testing.T, conn *websocket.Conn) []byte {
	t.Helper()
	// pending holds bytes already received but not yet consumed. RFB fields are not
	// aligned to WebSocket messages: the server may coalesce the version banner and
	// the security-type list into one write, or split a framebuffer across several.
	// Returning buffer[:size] and dropping the remainder is what stalled this
	// handshake before, so the leftover is kept across calls.
	var pending []byte
	read := func(size int) []byte {
		t.Helper()
		for len(pending) < size {
			_, payload, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("read %d bytes: %v (have %d)", size, err, len(pending))
			}
			pending = append(pending, payload...)
		}
		out := pending[:size]
		pending = pending[size:]
		return out
	}
	write := func(payload []byte) {
		t.Helper()
		if err := conn.WriteMessage(websocket.BinaryMessage, payload); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	banner := read(12)
	if string(banner) != "RFB 003.008\n" {
		t.Fatalf("banner = %q, want %q", banner, "RFB 003.008\n")
	}
	write([]byte("RFB 003.008\n"))

	count := read(1)[0]
	types := read(int(count))
	if len(types) == 0 || types[0] != 1 {
		t.Fatalf("security types = %v, want [1]", types)
	}
	write([]byte{1}) // choose None

	if result := read(4); binary.BigEndian.Uint32(result) != 0 {
		t.Fatalf("security result = %d, want 0", binary.BigEndian.Uint32(result))
	}
	write([]byte{1}) // ClientInit: shared

	init := read(24)
	width := binary.BigEndian.Uint16(init[0:2])
	height := binary.BigEndian.Uint16(init[2:4])
	nameLen := binary.BigEndian.Uint32(init[20:24])
	name := read(int(nameLen))
	if width != frameWidth || height != frameHeight {
		t.Fatalf("server init %dx%d, want %dx%d", width, height, frameWidth, frameHeight)
	}
	if string(name) != "godex-fake-rfb" {
		t.Fatalf("desktop name = %q", name)
	}

	// FramebufferUpdateRequest: incremental=0, x=0, y=0, w, h.
	request := []byte{3, 0}
	request = binary.BigEndian.AppendUint16(request, 0)
	request = binary.BigEndian.AppendUint16(request, 0)
	request = binary.BigEndian.AppendUint16(request, frameWidth)
	request = binary.BigEndian.AppendUint16(request, frameHeight)
	write(request)

	header := read(4)
	if header[0] != 0 {
		t.Fatalf("message type = %d, want 0 (FramebufferUpdate)", header[0])
	}
	rects := binary.BigEndian.Uint16(header[2:4])
	if rects != 1 {
		t.Fatalf("rect count = %d, want 1", rects)
	}
	rect := read(12)
	rectWidth := binary.BigEndian.Uint16(rect[4:6])
	rectHeight := binary.BigEndian.Uint16(rect[6:8])
	encoding := binary.BigEndian.Uint32(rect[8:12])
	if encoding != 0 {
		t.Fatalf("encoding = %d, want 0 (raw)", encoding)
	}
	return read(int(rectWidth) * int(rectHeight) * 4)
}

// TestDesktopVNCBridgesRFBOverRelay is the M1 acceptance test: a WebSocket to the
// center's /desktop/vnc endpoint completes a real RFB 3.8 handshake and receives
// the first framebuffer, with the bytes carried over the relay's tcp_open/tcp_data
// path to the node's dialed RFB port.
func TestDesktopVNCBridgesRFBOverRelay(t *testing.T) {
	pixel := [4]byte{0x11, 0x22, 0x33, 0x44}
	rfb := startFakeRFBServer(t, pixel)

	hub, hubServer := newTestHub(func(nodeID, credential string) bool { return true })
	t.Cleanup(func() { hubServer.Close(); _ = hub.Shutdown(context.Background()) })
	// The node-side AGENT is used (not a hand-rolled fake) so the tcp_open handling,
	// the AllowForward check and the bidirectional pump are all the real code.
	node := NewAgent(AgentConfig{
		CenterURL:    "ws" + strings.TrimPrefix(hubServer.URL, "http"),
		NodeID:       "node-a",
		Credential:   "ck_secret",
		Version:      "v1.2.0",
		ForwardAllow: []string{rfb.addr},
	})
	if err := node.Start(context.Background()); err != nil {
		t.Fatalf("agent start: %v", err)
	}
	t.Cleanup(func() { _ = node.Stop(context.Background()) })
	waitOnline(t, hub, "node-a")

	sink := &desktopAuditSink{}
	handler := NewDesktopVNCHandler(hub, nil)
	handler.Target = rfb.addr
	// A short idle timeout so a stalled handshake fails the test fast instead of
	// blocking for the production default.
	handler.IdleTimeout = 10 * time.Second
	handler.AuditRecorder = sink.record
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	session := createSession(t, server, "node-a")
	if session.SessionID == "" || session.NodeID != "node-a" {
		t.Fatalf("session = %#v", session)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.DefaultDialer.DialContext(ctx,
		desktopVNCURL(server, "node-a")+"&session="+session.SessionID, nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()

	frame := speakRFB(t, conn)
	if len(frame) != frameWidth*frameHeight*4 {
		t.Fatalf("frame length = %d, want %d", len(frame), frameWidth*frameHeight*4)
	}
	for i := 0; i < len(frame); i += 4 {
		if [4]byte(frame[i:i+4]) != pixel {
			t.Fatalf("pixel at %d = %x, want %x", i, frame[i:i+4], pixel)
		}
	}

	// Closing the client must produce the END audit record (constraint ②).
	_ = conn.Close()
	events := waitForDesktopEvents(t, sink, 2)
	created, ended := events[0], events[1]
	if created.SessionID != session.SessionID || !created.Allowed || created.NodeID != "node-a" {
		t.Fatalf("creation record = %#v", created)
	}
	if created.Target != rfb.addr {
		t.Fatalf("creation target = %q, want %q", created.Target, rfb.addr)
	}
	if ended.EndedAt.IsZero() || ended.SessionID != session.SessionID {
		t.Fatalf("end record = %#v", ended)
	}
}

// TestDesktopVNCTicketIsSingleUseAndNodeBound covers the properties that make the
// browser-side credential safe: one redemption, bound to the node it was minted
// for, and refused once expired.
func TestDesktopVNCTicketIsSingleUseAndNodeBound(t *testing.T) {
	rfb := startFakeRFBServer(t, [4]byte{1, 2, 3, 4})
	handler := NewDesktopVNCHandler(nil, nil)
	handler.Target = rfb.addr
	handler.DialLocal = DialLocalTCP
	handler.SetLocalNode("node-self", DialLocalTCP)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	session := createSession(t, server, "node-self")

	// Node mismatch: a ticket minted for node-self must not open node-other.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := websocket.DefaultDialer.DialContext(ctx,
		desktopVNCURL(server, "node-other")+"&session="+session.SessionID, nil); err == nil {
		t.Fatal("expected the upgrade to fail for a mismatched node")
	}

	// A mismatched attempt CONSUMES the ticket, so the original node now fails too:
	// that is the single-use property, and it is what stops a stolen ticket from
	// being probed across nodes.
	if _, _, err := websocket.DefaultDialer.DialContext(ctx,
		desktopVNCURL(server, "node-self")+"&session="+session.SessionID, nil); err == nil {
		t.Fatal("expected the ticket to be already used")
	}
}

// TestDesktopVNCExpiredTicketIsRefused pins the TTL: the ticket is the browser's
// only credential on the media socket, so it must not outlive its window.
func TestDesktopVNCExpiredTicketIsRefused(t *testing.T) {
	rfb := startFakeRFBServer(t, [4]byte{1, 2, 3, 4})
	handler := NewDesktopVNCHandler(nil, nil)
	handler.Target = rfb.addr
	handler.TicketTTL = time.Second
	current := time.Now()
	handler.SetNow(func() time.Time { return current })
	handler.SetLocalNode("node-self", DialLocalTCP)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	session := createSession(t, server, "node-self")
	current = current.Add(2 * time.Second) // past the TTL

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := websocket.DefaultDialer.DialContext(ctx,
		desktopVNCURL(server, "node-self")+"&session="+session.SessionID, nil); err == nil {
		t.Fatal("expected the upgrade to fail for an expired ticket")
	}
}

// TestDesktopVNCDenialIsAudited is the security half of constraint ②: a refused
// session must still leave a trace naming who, which node and why. An audit trail
// that records only successes cannot answer "did anyone try to watch a screen they
// may not touch?".
func TestDesktopVNCDenialIsAudited(t *testing.T) {
	sink := &desktopAuditSink{}
	handler := NewDesktopVNCHandler(nil, nil)
	handler.AuthorizeNode = func(*http.Request, string) identity.Decision {
		decision := identity.Denied(identity.ReasonCrossTenant)
		decision.TenantID = "tenant-a"
		decision.UserID = "user-a"
		return decision
	}
	handler.AuditRecorder = sink.record
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	response, err := http.Post(server.URL+"/desktop/vnc/session?node=node-b", "application/json", nil)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", response.StatusCode)
	}
	events := sink.snapshot()
	if len(events) != 1 {
		t.Fatalf("recorded %d events, want 1: %#v", len(events), events)
	}
	record := events[0]
	if record.Allowed || record.NodeID != "node-b" || record.TenantID != "tenant-a" || record.UserID != "user-a" {
		t.Fatalf("denial record = %#v", record)
	}
	if record.Reason == "" {
		t.Fatal("denial record carries no reason")
	}
}

// TestDesktopVNCRefusesClosedTarget keeps the macOS-specific failure actionable:
// when the node's Screen Sharing server is not running the client must get a 409
// naming the fix, not an opaque 500 or a hang.
func TestDesktopVNCRefusesClosedTarget(t *testing.T) {
	closed := fmt.Sprintf("127.0.0.1:%d", freeLocalPort(t))
	sink := &desktopAuditSink{}
	handler := NewDesktopVNCHandler(nil, nil)
	handler.Target = closed
	handler.AuditRecorder = sink.record
	handler.SetLocalNode("node-self", DialLocalTCP)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	session := createSession(t, server, "node-self")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, response, err := websocket.DefaultDialer.DialContext(ctx,
		desktopVNCURL(server, "node-self")+"&session="+session.SessionID, nil)
	if err == nil {
		t.Fatal("expected the upgrade to fail when nothing listens on the RFB port")
	}
	if response == nil {
		t.Fatalf("no HTTP response captured: %v", err)
	}
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d, want 409", response.StatusCode)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if !strings.Contains(string(body), "Screen Sharing") {
		t.Fatalf("body = %s, want the Screen Sharing hint", body)
	}
	// The failed dial is recorded too: a session that was created and then could
	// not connect is exactly the kind of half-event that must not vanish.
	events := waitForDesktopEvents(t, sink, 2)
	if events[1].Allowed {
		t.Fatalf("dial-failure record = %#v, want Allowed=false", events[1])
	}
	// And it must be a CLOSING event: the same session id was inserted at creation,
	// so a second non-closing report is what the store rejects (the POC's UNIQUE
	// conflict). Marking the refusal as an end is what lets the store UPDATE.
	if events[1].EndedAt.IsZero() {
		t.Fatalf("dial-failure record = %#v, want EndedAt set (closing event)", events[1])
	}
	if events[1].SessionID != session.SessionID {
		t.Fatalf("dial-failure session = %q, want %q (same session, not a new one)",
			events[1].SessionID, session.SessionID)
	}
	if events[1].Reason == "" {
		t.Fatal("dial-failure record carries no reason")
	}
}

// TestDesktopVNCAllowlistRefusalIsRecorded keeps the default-deny refusal (safety
// constraint ⑤) inside the trail: a viewer refused by control.forward_allow never
// opens a socket, so if the audit write were lost the only trace of an attempted
// screen view would be a log line.
func TestDesktopVNCAllowlistRefusalIsRecorded(t *testing.T) {
	sink := &desktopAuditSink{}
	handler := NewDesktopVNCHandler(nil, nil)
	handler.AuditRecorder = sink.record
	handler.SetLocalNode("node-self", func(context.Context, string) (io.ReadWriteCloser, error) {
		return nil, fmt.Errorf("%w: add %q to control.forward_allow", ErrDesktopForwardNotAllowed, "127.0.0.1:5900")
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	session := createSession(t, server, "node-self")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, response, err := websocket.DefaultDialer.DialContext(ctx,
		desktopVNCURL(server, "node-self")+"&session="+session.SessionID, nil)
	if err == nil {
		t.Fatal("expected the upgrade to fail when forward_allow refuses the target")
	}
	if response == nil {
		t.Fatalf("no HTTP response captured: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d, want 409", response.StatusCode)
	}
	// The hint must name the allowlist, not the Sharing pane: the two failures need
	// opposite fixes.
	if !strings.Contains(string(body), "forward_allow") {
		t.Fatalf("body = %s, want the forward_allow hint", body)
	}
	events := waitForDesktopEvents(t, sink, 2)
	refusal := events[1]
	if refusal.Allowed || refusal.Reason == "" || refusal.EndedAt.IsZero() {
		t.Fatalf("refusal record = %#v, want Allowed=false with a reason and EndedAt", refusal)
	}
}

// TestDesktopVNCRequiresCredential covers the gate on the signaling half: without
// a valid credential no ticket is minted, so the media socket is unreachable.
func TestDesktopVNCRequiresCredential(t *testing.T) {
	handler := NewDesktopVNCHandler(nil, func(*http.Request) bool { return false })
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	response, err := http.Post(server.URL+"/desktop/vnc/session?node=node-a", "application/json", nil)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.StatusCode)
	}
}

func TestDesktopVNCStaticScreenStaysConnectedOnPong(t *testing.T) {
	view, target := net.Pipe()
	defer target.Close()
	handler := NewDesktopVNCHandler(nil, nil)
	handler.IdleTimeout = 500 * time.Millisecond
	handler.SetLocalNode("screen", func(context.Context, string) (io.ReadWriteCloser, error) {
		return view, nil
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	ticket := createSession(t, server, "screen")
	conn, _, err := websocket.DefaultDialer.Dial(desktopVNCURL(server, "screen")+"&session="+ticket.SessionID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// More than one idle interval passes with no RFB messages.
	for range 4 {
		time.Sleep(160 * time.Millisecond)
		if err := conn.WriteControl(websocket.PongMessage, nil, time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	_ = target.SetWriteDeadline(time.Now().Add(time.Second))
	if _, err := target.Write([]byte("next frame")); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, b, err := conn.ReadMessage(); err != nil || string(b) != "next frame" {
		t.Fatalf("read after idle: %q, %v", b, err)
	}
}
