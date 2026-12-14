package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// AgentConfig configures the node-side relay agent.
type AgentConfig struct {
	// CenterURL is the hub endpoint. It may be ws:// / wss:// (used verbatim)
	// or an https:// center origin, in which case the agent appends /api/relay.
	CenterURL  string
	NodeID     string
	Credential string
	Version    string
	Caps       []string
	// Handler is the node's local HTTP API surface (httpapi handler).
	Handler http.Handler
	// ForwardAllow is the node's forward_allow allowlist (host:port entries,
	// "*" wildcards allowed). Empty/nil denies all TCP forwarding.
	ForwardAllow []string

	ReconnectMin time.Duration
	ReconnectMax time.Duration
}

// Agent dials the hub outbound, authenticates with a per-node credential, and
// serves forwarded requests against the local HTTP handler.
type Agent struct {
	cfg AgentConfig

	mu      sync.Mutex
	writeMu sync.Mutex // serializes WebSocket writes (requests + events)
	conn    *websocket.Conn
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	dialsMu sync.Mutex
	dials   map[string]net.Conn // connID → dialed TCP connection (TCP forwarding)

	// forwardMu guards forwardAllow, which the config hot-reload path updates
	// (SetForwardAllow) while the connection loop reads it for each tcp_open.
	forwardMu    sync.RWMutex
	forwardAllow []string

	// hubGzip records whether the connected hub advertised the gzip
	// capability in its hello_ok. The agent compresses large frame bodies sent
	// to the hub only when set; connecting to an old hub keeps sending plain
	// bodies. Atomic because it is written by the connection loop and read by
	// concurrent request/stream goroutines.
	hubGzip atomic.Bool

	// bodies holds request bodies that are still arriving as request_chunk
	// frames, keyed by request id. A chunked request is not dispatched to the
	// local handler until its request_end arrives, so this is the buffer between
	// "body still in flight" and "handler needs the whole body".
	bodiesMu sync.Mutex
	bodies   map[string]*incomingBody
}

// incomingBody accumulates one chunked request body on the node side.
//
// ready is closed exactly once — by request_end, by an overflow, or by a
// cancel — and the serving goroutine waits on it, so a body that never
// finishes never leaks a blocked handler.
type incomingBody struct {
	mu   sync.Mutex
	buf  []byte
	want int64
	err  error
	// ready is closed when the body is complete or failed; sealed guards
	// against closing it twice (request_end racing a cancel).
	ready  chan struct{}
	sealed bool
}

// NewAgent creates an agent. CenterURL, NodeID, Credential, and Handler are
// required; zero reconnect bounds get safe defaults.
func NewAgent(cfg AgentConfig) *Agent {
	if cfg.ReconnectMin <= 0 {
		cfg.ReconnectMin = 500 * time.Millisecond
	}
	if cfg.ReconnectMax <= 0 {
		cfg.ReconnectMax = 30 * time.Second
	}
	a := &Agent{cfg: cfg, dials: make(map[string]net.Conn), bodies: make(map[string]*incomingBody)}
	a.forwardAllow = append([]string(nil), cfg.ForwardAllow...)
	return a
}

// SetForwardAllow hot-reloads the node's TCP forward allowlist. The next
// forwarded tcp_open request is validated against the new list, so operators
// can update control.forward_allow without restarting the node.
func (a *Agent) SetForwardAllow(allow []string) {
	a.forwardMu.Lock()
	a.forwardAllow = append([]string(nil), allow...)
	a.forwardMu.Unlock()
}

// currentForwardAllow returns a copy of the live allowlist.
func (a *Agent) currentForwardAllow() []string {
	a.forwardMu.RLock()
	defer a.forwardMu.RUnlock()
	return append([]string(nil), a.forwardAllow...)
}

// Start launches the outbound connection loop. It returns immediately; the
// agent keeps reconnecting until Stop is called.
func (a *Agent) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	a.cancel = cancel
	a.wg.Add(1)
	go a.runLoop(runCtx)
	return nil
}

// Stop closes the connection and waits for the loop to exit.
func (a *Agent) Stop(ctx context.Context) error {
	if a.cancel == nil {
		return nil
	}
	a.cancel()
	a.mu.Lock()
	if a.conn != nil {
		_ = a.conn.Close()
	}
	a.mu.Unlock()
	done := make(chan struct{})
	go func() {
		a.wg.Wait()
		close(done)
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return nil
	}
}

func (a *Agent) runLoop(ctx context.Context) {
	defer a.wg.Done()
	backoff := a.cfg.ReconnectMin
	for {
		if ctx.Err() != nil {
			return
		}
		err := a.connectOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > a.cfg.ReconnectMax {
				backoff = a.cfg.ReconnectMax
			}
			continue
		}
		// A clean connection cycle completed; reset backoff.
		backoff = a.cfg.ReconnectMin
	}
}

func (a *Agent) connectOnce(ctx context.Context) error {
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	conn, _, err := dialer.DialContext(ctx, a.wsURL(), nil)
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var requests sync.Map // request ID -> context.CancelFunc

	hello := Frame{
		Type:       FrameHello,
		NodeID:     a.cfg.NodeID,
		Credential: a.cfg.Credential,
		Version:    a.cfg.Version,
		Caps:       a.helloCaps(),
	}
	if err := writeFrame(conn, hello); err != nil {
		return err
	}
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		return err
	}
	ack, err := DecodeFrame(data)
	if err != nil {
		return err
	}
	if ack.Type != FrameHelloOK {
		return errHelloRejected(ack.Reason)
	}
	// Advertise our own gzip support to the hub and learn whether the hub
	// supports it back (a hub that never sends caps is treated as non-gzip).
	a.hubGzip.Store(hasCap(ack.Caps, CapGzip))

	a.mu.Lock()
	a.conn = conn
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		if a.conn == conn {
			a.conn = nil
		}
		a.mu.Unlock()
	}()

	for {
		if ctx.Err() != nil {
			return nil
		}
		conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		frame, err := DecodeFrame(data)
		if err != nil {
			continue
		}
		switch frame.Type {
		case FramePing:
			a.writeMu.Lock()
			_ = writeFrame(conn, Frame{Type: FramePong, Seq: frame.Seq})
			a.writeMu.Unlock()
		case FrameRequest:
			// Serve forwarded requests concurrently so a long-lived handler (e.g.
			// an SSE event stream) never blocks this read loop: the loop must
			// keep answering hub pings, otherwise the hub's 30s read deadline
			// drops the relay connection and every later proxy request fails
			// with 503 node offline. Errors from the goroutine are reported back
			// as FrameError so the center-side proxy never hangs waiting for a
			// response that will never arrive.
			requestCtx, cancelRequest := context.WithCancel(ctx)
			requests.Store(frame.ReqID, cancelRequest)
			if frame.BodyStream {
				// The body arrives in later request_chunk frames; start the serving
				// goroutine now (so it is cancellable and panics are caught) but make
				// it wait for the complete body before dispatching.
				a.startStreamedRequest(requestCtx, conn, frame, &requests, cancelRequest)
			} else {
				go func() {
					defer requests.Delete(frame.ReqID)
					defer cancelRequest()
					defer func() {
						if r := recover(); r != nil {
							_ = a.sendError(conn, frame.ReqID, fmt.Errorf("handler panic: %v", r))
						}
					}()
					body := decodeBodyB64(frame.BodyB64, frame.Compressed)
					if err := a.serveRequest(requestCtx, conn, frame, body); err != nil && requestCtx.Err() == nil {
						_ = a.sendError(conn, frame.ReqID, err)
					}
				}()
			}
		case FrameRequestChunk:
			a.appendRequestBody(frame)
		case FrameRequestEnd:
			a.finishRequestBody(frame)
		case FrameRequestCancel:
			if cancelRequest, ok := requests.Load(frame.ReqID); ok {
				cancelRequest.(context.CancelFunc)()
			}
			// Release a half-received body: the hub abandoned this request, so the
			// buffer would otherwise sit until the connection closed.
			a.discardRequestBody(frame.ReqID, errors.New("request cancelled"))
		case FrameTCPOpen:
			a.handleTCPOpen(conn, frame)
		case FrameTCPData:
			a.handleTCPData(frame)
		case FrameTCPClose:
			a.handleTCPClose(frame)
		case FrameClose:
			return nil
		}
	}
}

// helloCaps returns the capability list advertised in the hello frame: the
// node's configured capabilities plus the relay protocol capabilities this
// binary speaks. CapRequestChunk is added here rather than derived from config
// because it describes the AGENT's wire support, not the node's features — it
// is what tells the hub it may split a large request body instead of sending
// one oversized frame that cannot finish inside the per-frame write deadline.
func (a *Agent) helloCaps() []string {
	caps := append([]string(nil), a.cfg.Caps...)
	if !hasCap(caps, CapRequestChunk) {
		caps = append(caps, CapRequestChunk)
	}
	return caps
}

// startStreamedRequest serves a request whose body arrives in request_chunk
// frames. It registers the body sink, then waits for it to be sealed before
// dispatching to the local handler.
func (a *Agent) startStreamedRequest(ctx context.Context, conn *websocket.Conn, frame Frame, requests *sync.Map, cancelRequest context.CancelFunc) {
	body := &incomingBody{want: frame.BodyLength, ready: make(chan struct{})}
	a.bodiesMu.Lock()
	a.bodies[frame.ReqID] = body
	a.bodiesMu.Unlock()

	go func() {
		defer requests.Delete(frame.ReqID)
		defer cancelRequest()
		defer func() {
			if r := recover(); r != nil {
				_ = a.sendError(conn, frame.ReqID, fmt.Errorf("handler panic: %v", r))
			}
		}()
		select {
		case <-body.ready:
		case <-ctx.Done():
		}
		a.bodiesMu.Lock()
		delete(a.bodies, frame.ReqID)
		a.bodiesMu.Unlock()

		body.mu.Lock()
		payload, bodyErr := body.buf, body.err
		body.mu.Unlock()
		if bodyErr != nil {
			if ctx.Err() == nil {
				status := http.StatusBadGateway
				var tooLarge *BodyTooLargeError
				if errors.As(bodyErr, &tooLarge) {
					// Name the limit: the caller's next move is to shrink the body, and a
					// 502 would tell it nothing.
					status = http.StatusRequestEntityTooLarge
				}
				_ = a.sendErrorStatus(conn, frame.ReqID, status, bodyErr)
			}
			return
		}
		if err := a.serveRequest(ctx, conn, frame, payload); err != nil && ctx.Err() == nil {
			_ = a.sendError(conn, frame.ReqID, err)
		}
	}()
}

// appendRequestBody adds one chunk to a half-received body. Appending in the
// read loop is fine and keeps chunks in wire order; the loop still answers
// pings between chunks.
func (a *Agent) appendRequestBody(frame Frame) {
	a.bodiesMu.Lock()
	body := a.bodies[frame.ReqID]
	a.bodiesMu.Unlock()
	if body == nil {
		// Unknown request (already finished or cancelled): drop the chunk rather
		// than resurrect a buffer nobody will read.
		return
	}
	chunk := decodeBodyB64(frame.BodyB64, frame.Compressed)
	body.mu.Lock()
	defer body.mu.Unlock()
	if body.sealed {
		return
	}
	if int64(len(body.buf))+int64(len(chunk)) > MaxForwardRequestBodyBytes {
		body.err = &BodyTooLargeError{Limit: MaxForwardRequestBodyBytes, Size: int64(len(body.buf)) + int64(len(chunk))}
		body.sealLocked()
		return
	}
	body.buf = append(body.buf, chunk...)
}

// finishRequestBody seals a body at request_end, releasing the handler.
func (a *Agent) finishRequestBody(frame Frame) {
	a.bodiesMu.Lock()
	body := a.bodies[frame.ReqID]
	a.bodiesMu.Unlock()
	if body == nil {
		return
	}
	body.mu.Lock()
	defer body.mu.Unlock()
	// A short body means the send was truncated; fail it rather than hand the
	// handler a silently cut-off request (a half-written upload would otherwise
	// look like a successful one).
	if body.err == nil && body.want > 0 && int64(len(body.buf)) != body.want {
		body.err = fmt.Errorf("request body truncated: received %d of %d bytes", len(body.buf), body.want)
	}
	body.sealLocked()
}

// discardRequestBody fails a half-received body so its serving goroutine exits.
func (a *Agent) discardRequestBody(reqID string, err error) {
	a.bodiesMu.Lock()
	body := a.bodies[reqID]
	a.bodiesMu.Unlock()
	if body == nil {
		return
	}
	body.mu.Lock()
	defer body.mu.Unlock()
	if body.err == nil {
		body.err = err
	}
	body.sealLocked()
}

// sealLocked closes ready exactly once. Caller holds body.mu.
func (b *incomingBody) sealLocked() {
	if b.sealed {
		return
	}
	b.sealed = true
	close(b.ready)
}

func (a *Agent) serveRequest(ctx context.Context, conn *websocket.Conn, frame Frame, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, frame.Method, frame.Path, bytes.NewReader(body))
	if err != nil {
		return a.sendError(conn, frame.ReqID, err)
	}
	req.URL.RawQuery = frame.Query
	for key, value := range frame.Headers {
		req.Header.Set(key, value)
	}
	// Prove to the local httpapi that this request arrived over the
	// authenticated relay channel: only this node holds its credential, so
	// only the relay agent can produce a matching trust signature. The
	// center-side proxy never forwards this header from the outside, so its
	// presence means the caller already passed the center's own auth.
	req.Header.Set(RelayTrustHeader, SignRelayTrust(a.cfg.NodeID, a.cfg.Credential))

	// The streamWriter sends SSE-style output as relay stream frames in real
	// time; plain handlers still produce a single buffered response.
	writer := newStreamWriter(a, conn, frame.ReqID)
	a.cfg.Handler.ServeHTTP(writer, req)
	if err := ctx.Err(); err != nil {
		return err
	}
	return writer.Close()
}

func (a *Agent) sendError(conn *websocket.Conn, reqID string, err error) error {
	return a.sendErrorStatus(conn, reqID, http.StatusBadGateway, err)
}

// sendErrorStatus reports a failure with an explicit status, so a failure the
// node can NAME (an oversized body is 413, not a generic gateway fault) survives
// the hop as itself instead of being flattened. Without this, the proxy could
// not tell the caller "your body is too large" from "the node broke".
func (a *Agent) sendErrorStatus(conn *websocket.Conn, reqID string, status int, err error) error {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	return writeFrame(conn, Frame{
		Type:   FrameError,
		ReqID:  reqID,
		Reason: err.Error(),
		Status: status,
	})
}

// SendEvent pushes an observation event frame (e.g. a NodeSnapshot) to the
// hub over the current connection. It returns an error when the agent is not
// currently connected.
func (a *Agent) SendEvent(kind string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal event payload: %w", err)
	}
	a.mu.Lock()
	conn := a.conn
	a.mu.Unlock()
	if conn == nil {
		return errors.New("relay agent not connected")
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	return writeFrame(conn, Frame{
		Type:    FrameEvent,
		Kind:    kind,
		Payload: data,
	})
}

// handleTCPOpen serves the TCP-forwarding side of the agent: it validates the
// target against the forward_allow allowlist, dials the target, and pumps bytes
// in both directions until either side closes.
func (a *Agent) handleTCPOpen(conn *websocket.Conn, frame Frame) {
	var payload TCPOpenPayload
	if err := json.Unmarshal(frame.Payload, &payload); err != nil || payload.ConnID == "" || payload.Target == "" {
		a.sendTCPClose(conn, tcpConnID(frame), "invalid tcp_open payload")
		return
	}
	if !AllowForward(a.currentForwardAllow(), payload.Target) {
		a.sendTCPClose(conn, payload.ConnID, "forward target not allowed")
		return
	}
	dialed, err := net.DialTimeout("tcp", payload.Target, 10*time.Second)
	if err != nil {
		a.sendTCPClose(conn, payload.ConnID, "dial failed: "+err.Error())
		return
	}
	a.dialsMu.Lock()
	a.dials[payload.ConnID] = dialed
	a.dialsMu.Unlock()
	// Confirm the dial synchronously: OpenTCPStream blocks until this ack (or
	// a tcp_close) arrives, so the center learns the dial result before
	// treating the stream as usable and forwarding bytes.
	if err := a.sendTCPOpenAck(conn, payload.ConnID); err != nil {
		a.closeDial(payload.ConnID)
		return
	}

	// Pump local dialed-connection bytes back to the hub as tcp_data frames.
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := dialed.Read(buf)
			if n > 0 {
				if writeErr := a.sendTCPData(conn, payload.ConnID, buf[:n]); writeErr != nil {
					a.closeDial(payload.ConnID)
					return
				}
			}
			if err != nil {
				a.sendTCPClose(conn, payload.ConnID, "")
				a.closeDial(payload.ConnID)
				return
			}
		}
	}()
}

// handleTCPData writes hub-arriving bytes into the dialed TCP connection.
func (a *Agent) handleTCPData(frame Frame) {
	connID := tcpConnID(frame)
	a.dialsMu.Lock()
	dialed, ok := a.dials[connID]
	a.dialsMu.Unlock()
	if !ok {
		return
	}
	chunk := decodeBodyB64(frame.BodyB64, frame.Compressed)
	if len(chunk) == 0 {
		return
	}
	if _, err := dialed.Write(chunk); err != nil {
		a.closeDial(connID)
	}
}

// handleTCPClose tears down the dialed connection when the hub closes the stream.
func (a *Agent) handleTCPClose(frame Frame) {
	a.closeDial(tcpConnID(frame))
}

func (a *Agent) closeDial(connID string) {
	a.dialsMu.Lock()
	dialed, ok := a.dials[connID]
	if ok {
		delete(a.dials, connID)
	}
	a.dialsMu.Unlock()
	if ok {
		_ = dialed.Close()
	}
}

func (a *Agent) sendTCPData(conn *websocket.Conn, connID string, chunk []byte) error {
	bodyB64, compressed := encodeBodyB64(chunk, a.hubGzip.Load())
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	return writeFrame(conn, Frame{
		Type:       FrameTCPData,
		Payload:    tcpDataPayloadJSON(connID),
		BodyB64:    bodyB64,
		Compressed: compressed,
	})
}

func (a *Agent) sendTCPOpenAck(conn *websocket.Conn, connID string) error {
	payload, _ := json.Marshal(TCPOpenPayload{ConnID: connID})
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	return writeFrame(conn, Frame{Type: FrameTCPOpenAck, Payload: payload})
}

func (a *Agent) sendTCPClose(conn *websocket.Conn, connID, reason string) error {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	return writeFrame(conn, Frame{Type: FrameTCPClose, Payload: mustTCPClosePayload(connID, reason)})
}

func (a *Agent) wsURL() string {
	raw := strings.TrimSpace(a.cfg.CenterURL)
	if strings.HasPrefix(raw, "ws://") || strings.HasPrefix(raw, "wss://") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/relay"
	return u.String()
}

type helloRejectedError struct{ reason string }

func (e helloRejectedError) Error() string {
	if e.reason == "" {
		return "relay hello rejected"
	}
	return "relay hello rejected: " + e.reason
}

func errHelloRejected(reason string) error { return helloRejectedError{reason: reason} }
