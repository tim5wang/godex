// godex-feature: relay
// Relay 中继：WSS 出站接入（中心←节点）、TCP/HTTP 代理与 forward、事件存储与信任管理；
// 支持 guarded-remote 审批头与跨节点远程执行。
// 入口：godex node（forward/exec）、Web Nodes 面板
// 文档：docs/node-mesh-design.md、docs/node-onboarding.md、docs/node-center-bridge-design.md
package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// ErrNodeOffline is returned when a forward targets a node with no live relay connection.
var ErrNodeOffline = errors.New("relay node offline")

// ErrTransport reports that the relay CONNECTION failed while moving a request
// to its node (a frame write error, a half-open socket, a connection dropped
// mid-body). Distinct from ErrNodeOffline (no connection at all) and from
// NodeError (the node answered with its own failure), because the three need
// different handling by whoever is looking at the failure.
var ErrTransport = errors.New("relay transport failure")

// MaxForwardRequestBodyBytes bounds one forwarded request body: at the center
// (an early refusal) and at the node (a body that never finishes arriving).
//
// Well above the largest per-route cap Godex itself enforces (file upload 32
// MiB, session attachment 128 MiB), so this is not a feature limit but the
// point where a single forwarded request stops being something the relay can
// hold in memory.
const MaxForwardRequestBodyBytes int64 = 256 << 20 // 256 MiB

// requestChunkSize is the raw (pre-base64) size of one FrameRequestChunk.
//
// Chosen against hubConn.write's 5s write deadline: one chunk is ~350 KiB on
// the wire after base64, so a link slower than ~600 kbit/s is the point where a
// chunk itself would time out. A single 27 MiB frame needed 36 MiB inside that
// same 5s window, which is why large uploads failed while small ones passed.
const requestChunkSize = 256 << 10

// requestChunkThreshold is where the hub switches from a single-frame body to
// chunked delivery (only for nodes advertising CapRequestChunk). Bodies below
// it cost one frame today and gain nothing from chunking.
const requestChunkThreshold = 1 << 20

// NodeError reports a failure the TARGET NODE reported for one request
// (FrameError). Kept as a type rather than a formatted string so the proxy can
// tell "the node refused / crashed" from "the relay link broke" and say which.
type NodeError struct {
	NodeID string
	Reason string
	// Status is the status the node attached to the error (FrameError.Status),
	// when it attached one. Carried so the proxy can preserve a node-side 413 as
	// a 413 instead of flattening every node failure into 502.
	Status int
}

func (e *NodeError) Error() string {
	return fmt.Sprintf("node %s reported: %s", e.NodeID, e.Reason)
}

// BodyTooLargeError reports that a request body exceeded the relay's own limit.
// A type (not a bare error string) so the proxy maps it to 413 with the limit
// spelled out, rather than to the generic gateway failure.
type BodyTooLargeError struct {
	// Limit is the byte ceiling that was exceeded.
	Limit int64
	// Size is the observed size, or 0 when it was never fully read.
	Size int64
}

func (e *BodyTooLargeError) Error() string {
	if e.Size > 0 {
		return fmt.Sprintf("request body of %d bytes exceeds the relay limit of %d bytes", e.Size, e.Limit)
	}
	return fmt.Sprintf("request body exceeds the relay limit of %d bytes", e.Limit)
}

// ForwardRequest is a user-facing API request that the hub routes to a node.
type ForwardRequest struct {
	Method  string
	Path    string
	Query   string
	Headers map[string]string
	Body    []byte
}

// ForwardResponse is the aggregated reply from the target node.
type ForwardResponse struct {
	Status  int
	Headers map[string]string
	Body    []byte
}

// CredentialValidator reports whether a node may authenticate with the given credential.
type CredentialValidator func(nodeID, credential string) bool

// StatusHook receives node relay lifecycle events (online=true on connect,
// online=false after disconnect).
type StatusHook func(nodeID string, online bool)

// EventSink receives unsolicited node→hub event frames (session/job/approval
// observation updates). The sink is called with the authenticated node ID and
// the decoded frame.
type EventSink func(nodeID string, frame Frame)

type hubConn struct {
	hub        *Hub
	nodeID     string
	ws         *websocket.Conn
	writeMu    sync.Mutex
	mu         sync.Mutex
	pending    map[string]*pendingRequest
	tcpStreams map[string]chan Frame
	lastPong   time.Time
	closed     bool
	// gzip records whether this node advertised the gzip capability in its
	// hello. The hub compresses large frame bodies sent to this node only when
	// set; old nodes that do not advertise it keep receiving plain bodies.
	gzip bool
	// requestChunk records whether this node accepts a request body split across
	// request_chunk frames. Only such a node is sent a chunked body; every other
	// node keeps the single-frame path it has always had.
	requestChunk bool
}

type pendingRequest struct {
	frames chan Frame
	done   chan struct{}
}

// Hub accepts outbound WebSocket connections from nodes, maintains the
// node_id → connection routing table, and forwards user requests to nodes.
type Hub struct {
	validate     CredentialValidator
	pingInterval time.Duration

	mu         sync.Mutex
	conns      map[string]*hubConn
	nextReq    atomic.Int64
	statusHook StatusHook
	eventSink  EventSink

	// activityHook fires on every frame pong from a connected node. The ping
	// loop runs every pingInterval, so this is a steady liveness signal the
	// center can use to refresh a node's last-seen time without depending on
	// a separate HTTP heartbeat.
	activityHook func(nodeID string)

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewHub creates a relay hub. validate may be nil to accept any hello.
func NewHub(validate CredentialValidator) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	hub := &Hub{
		validate:     validate,
		pingInterval: 15 * time.Second,
		conns:        make(map[string]*hubConn),
		cancel:       cancel,
	}
	hub.wg.Add(1)
	go hub.pingLoop(ctx)
	return hub
}

// SetPingInterval overrides the application-level ping interval (tests use short values).
func (h *Hub) SetPingInterval(interval time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if interval > 0 {
		h.pingInterval = interval
	}
}

// SetStatusHook registers a callback invoked when a node's relay connection
// comes online or goes offline.
func (h *Hub) SetStatusHook(hook StatusHook) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.statusHook = hook
}

// SetActivityHook registers a callback invoked whenever a connected node
// answers a liveness ping. The callback runs at the ping cadence for every
// healthy connection and is the authoritative "node is alive right now"
// signal.
func (h *Hub) SetActivityHook(hook func(nodeID string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.activityHook = hook
}

// SetEventSink registers a callback invoked for every event frame a connected
// node pushes (session/job/approval observation updates).
func (h *Hub) SetEventSink(sink EventSink) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.eventSink = sink
}

// Start implements the lifecycle contract; the hub's background loops are
// already running after NewHub, so Start is a no-op.
func (h *Hub) Start(ctx context.Context) error { return nil }

// Stop implements the lifecycle contract by shutting down all connections.
func (h *Hub) Stop(ctx context.Context) error { return h.Shutdown(ctx) }

// Shutdown closes all node connections and stops background loops.
func (h *Hub) Shutdown(ctx context.Context) error {
	h.cancel()
	h.mu.Lock()
	for _, conn := range h.conns {
		_ = conn.ws.Close()
	}
	h.mu.Unlock()
	h.wg.Wait()
	return nil
}

func (h *Hub) pingLoop(ctx context.Context) {
	defer h.wg.Done()
	h.mu.Lock()
	interval := h.pingInterval
	h.mu.Unlock()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.mu.Lock()
			conns := make([]*hubConn, 0, len(h.conns))
			for _, conn := range h.conns {
				conns = append(conns, conn)
			}
			h.mu.Unlock()
			for _, conn := range conns {
				seq := h.nextReq.Add(1)
				_ = conn.write(Frame{Type: FramePing, Seq: seq})
				// Reap half-open connections: if the node has not answered a ping
				// within 3 ping intervals, the TCP path is dead even though the
				// socket has not closed. Drop it so in-flight requests fail and the
				// UI can reconnect instead of hanging on a zombie connection.
				conn.mu.Lock()
				stale := time.Since(conn.lastPong) > 3*h.pingInterval
				conn.mu.Unlock()
				if stale {
					_ = conn.ws.Close()
				}
			}
		}
	}
}

// Disconnect forcibly closes the relay connection for a node. Used when the
// node is deleted from the registry; safe to call for offline/unknown nodes.
func (h *Hub) Disconnect(nodeID string) {
	h.mu.Lock()
	conn, ok := h.conns[nodeID]
	h.mu.Unlock()
	if !ok {
		return
	}
	_ = conn.ws.Close()
}

// IsOnline reports whether a node currently holds a live relay connection.
func (h *Hub) IsOnline(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.conns[nodeID]
	return ok
}

// LastPong returns the most recent pong time for a connected node.
func (h *Hub) LastPong(nodeID string) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	conn, ok := h.conns[nodeID]
	if !ok {
		return time.Time{}
	}
	conn.mu.Lock()
	defer conn.mu.Unlock()
	return conn.lastPong
}

// Forward sends a request to the target node and waits for its response.
// Streaming responses (FrameStream chunks) are aggregated into one body so
// callers that do not need real-time delivery keep working unchanged.
func (h *Hub) Forward(ctx context.Context, nodeID string, req ForwardRequest) (*ForwardResponse, error) {
	ch, finish, err := h.startRequest(nodeID, req)
	if err != nil {
		return nil, err
	}
	defer finish()

	var body []byte
	status := 0
	headers := map[string]string{}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case frame, ok := <-ch:
			if !ok {
				return nil, ErrNodeOffline
			}
			chunk := decodeBodyB64(frame.BodyB64, frame.Compressed)
			if frame.Type == FrameError {
				return nil, &NodeError{NodeID: nodeID, Reason: frame.Reason, Status: frame.Status}
			}
			body = append(body, chunk...)
			if frame.Status != 0 {
				status = frame.Status
			}
			if len(frame.Headers) > 0 {
				headers = frame.Headers
			}
			if frame.Type == FrameResponse || frame.Type == FrameStreamEnd {
				return &ForwardResponse{Status: status, Headers: headers, Body: body}, nil
			}
		}
	}
}

// StreamChunkHandler receives one chunk of a streaming relay response. final
// is true on the last call (FrameResponse or FrameStreamEnd).
type StreamChunkHandler func(status int, headers map[string]string, chunk []byte, final bool) error

// ForwardStream sends a request to the target node and invokes onChunk in
// real time for every FrameStream chunk, ending with final=true. This is the
// transport used for SSE-style remote endpoints (chat events, terminal output).
func (h *Hub) ForwardStream(ctx context.Context, nodeID string, req ForwardRequest, onChunk StreamChunkHandler) error {
	ch, finish, err := h.startRequest(nodeID, req)
	if err != nil {
		return err
	}
	defer finish()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case frame, ok := <-ch:
			if !ok {
				return ErrNodeOffline
			}
			chunk := decodeBodyB64(frame.BodyB64, frame.Compressed)
			if frame.Type == FrameError {
				return &NodeError{NodeID: nodeID, Reason: frame.Reason, Status: frame.Status}
			}
			if frame.Type == FrameResponse || frame.Type == FrameStreamEnd {
				return onChunk(frame.Status, frame.Headers, chunk, true)
			}
			if err := onChunk(frame.Status, frame.Headers, chunk, false); err != nil {
				return err
			}
		}
	}
}

// startRequest registers a pending response channel and transmits the request
// frame. Both Forward and ForwardStream share this preamble.
func (h *Hub) startRequest(nodeID string, req ForwardRequest) (<-chan Frame, func(), error) {
	h.mu.Lock()
	conn, ok := h.conns[nodeID]
	if !ok {
		h.mu.Unlock()
		return nil, nil, ErrNodeOffline
	}
	reqID := "r_" + strconv.FormatInt(h.nextReq.Add(1), 10)
	request := &pendingRequest{frames: make(chan Frame, 64), done: make(chan struct{})}
	conn.mu.Lock()
	if conn.closed {
		conn.mu.Unlock()
		h.mu.Unlock()
		return nil, nil, ErrNodeOffline
	}
	conn.pending[reqID] = request
	gzip := conn.gzip
	chunked := conn.requestChunk
	conn.mu.Unlock()
	h.mu.Unlock()

	frame := Frame{
		Type:    FrameRequest,
		ReqID:   reqID,
		Method:  req.Method,
		Path:    req.Path,
		Query:   req.Query,
		Headers: req.Headers,
	}
	// Chunking is negotiated per node: a node that does not advertise it gets
	// exactly the frame it always got. For a node that does, a body above the
	// threshold travels as bounded chunks so no single WebSocket write has to
	// move a 27 MiB base64 blob inside the per-frame write deadline.
	if chunked && len(req.Body) > requestChunkThreshold {
		frame.BodyStream = true
		frame.BodyLength = int64(len(req.Body))
	} else {
		frame.BodyB64, frame.Compressed = encodeBodyB64(req.Body, gzip)
	}
	if err := conn.write(frame); err != nil {
		close(request.done)
		conn.takePending(reqID)
		return nil, nil, fmt.Errorf("%w: sending request frame: %v", ErrTransport, err)
	}
	if frame.BodyStream {
		if err := conn.writeRequestBody(reqID, req.Body, gzip); err != nil {
			conn.takePending(reqID)
			close(request.done)
			// Best effort: tell the node to drop the half-received body so it does
			// not hold a buffer for a request that can never be answered.
			_ = conn.write(Frame{Type: FrameRequestCancel, ReqID: reqID})
			return nil, nil, err
		}
	}
	return request.frames, func() {
		close(request.done)
		if conn.takePending(reqID) {
			_ = conn.write(Frame{Type: FrameRequestCancel, ReqID: reqID})
		}
	}, nil
}

// writeRequestBody sends body as request_chunk frames terminated by a
// request_end, which is what makes the node dispatch the handler. Ordering is
// guaranteed by the single WebSocket and the write mutex, so chunks append in
// the order written; the end frame is the only completion signal.
//
// Every chunk is its own WebSocket write, so each gets the full per-frame write
// deadline instead of the whole body racing one deadline.
func (c *hubConn) writeRequestBody(reqID string, body []byte, gzip bool) error {
	for offset := 0; offset < len(body); offset += requestChunkSize {
		end := min(offset+requestChunkSize, len(body))
		bodyB64, compressed := encodeBodyB64(body[offset:end], gzip)
		frame := Frame{
			Type:       FrameRequestChunk,
			ReqID:      reqID,
			BodyB64:    bodyB64,
			Compressed: compressed,
		}
		if err := c.write(frame); err != nil {
			return fmt.Errorf("%w: sending request body chunk at offset %d of %d: %v",
				ErrTransport, offset, len(body), err)
		}
	}
	if err := c.write(Frame{Type: FrameRequestEnd, ReqID: reqID}); err != nil {
		return fmt.Errorf("%w: sending request body end: %v", ErrTransport, err)
	}
	return nil
}

func (c *hubConn) takePending(reqID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, pending := c.pending[reqID]
	delete(c.pending, reqID)
	return pending
}

// ServeHTTP upgrades the WebSocket and runs the node connection lifecycle.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	upgrader := websocket.Upgrader{
		HandshakeTimeout: 5 * time.Second,
		// The hub is reachable only through the center server; same-origin
		// browser clients are not expected, so check origin loosely.
		CheckOrigin: func(*http.Request) bool { return true },
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	h.handleConn(conn)
}

func (h *Hub) handleConn(ws *websocket.Conn) {
	defer ws.Close()

	ws.SetReadDeadline(time.Now().Add(30 * time.Second))
	_, data, err := ws.ReadMessage()
	if err != nil {
		return
	}
	hello, err := DecodeFrame(data)
	if err != nil || hello.Type != FrameHello {
		return
	}

	nodeID := hello.NodeID
	if h.validate != nil && !h.validate(nodeID, hello.Credential) {
		_ = writeFrame(ws, Frame{Type: FrameHelloError, Reason: "invalid credential"})
		return
	}

	conn := &hubConn{
		hub:          h,
		nodeID:       nodeID,
		ws:           ws,
		pending:      make(map[string]*pendingRequest),
		tcpStreams:   make(map[string]chan Frame),
		lastPong:     time.Now(),
		gzip:         hasCap(hello.Caps, CapGzip),
		requestChunk: hasCap(hello.Caps, CapRequestChunk),
	}

	h.mu.Lock()
	if existing, ok := h.conns[nodeID]; ok {
		_ = existing.ws.Close()
	}
	h.conns[nodeID] = conn
	h.mu.Unlock()

	if h.statusHook != nil {
		h.statusHook(nodeID, true)
	}

	// Advertise the hub's own capabilities (gzip support, chunked request bodies)
	// so the node can compress frames it sends back and split large request
	// bodies it sends up. Old hubs that never send a caps list are treated as
	// plain by the node.
	if err := conn.write(Frame{Type: FrameHelloOK, Version: hello.Version, Caps: []string{CapGzip, CapRequestChunk}}); err != nil {
		h.removeConn(nodeID, conn)
		return
	}

	for {
		ws.SetReadDeadline(time.Now().Add(30 * time.Second))
		_, data, err := ws.ReadMessage()
		if err != nil {
			break
		}
		frame, err := DecodeFrame(data)
		if err != nil {
			continue
		}
		switch frame.Type {
		case FramePong:
			conn.mu.Lock()
			conn.lastPong = time.Now()
			conn.mu.Unlock()
			if h.activityHook != nil {
				h.activityHook(nodeID)
			}
		case FrameEvent:
			h.mu.Lock()
			sink := h.eventSink
			h.mu.Unlock()
			if sink != nil {
				sink(nodeID, frame)
			}
		case FrameResponse, FrameStreamEnd, FrameStream, FrameError:
			conn.deliver(frame)
		case FrameTCPData, FrameTCPOpenAck, FrameTCPClose:
			conn.deliverTCP(frame)
		case FrameClose:
			h.removeConn(nodeID, conn)
			return
		}
	}
	h.removeConn(nodeID, conn)
}

func (c *hubConn) deliver(frame Frame) {
	c.mu.Lock()
	request, ok := c.pending[frame.ReqID]
	// Keep the pending slot alive across FrameStream chunks; only terminal
	// frames (response / stream_end) remove it.
	if ok && (frame.Type == FrameResponse || frame.Type == FrameStreamEnd || frame.Type == FrameError) {
		delete(c.pending, frame.ReqID)
	}
	c.mu.Unlock()
	if ok {
		select {
		case request.frames <- frame:
		case <-request.done:
		}
	}
}

// deliverTCP routes a tcp_data / tcp_close frame to the pending stream bound
// to the frame's conn_id. tcp_close releases the stream slot.
func (c *hubConn) deliverTCP(frame Frame) {
	connID := tcpConnID(frame)
	if connID == "" {
		return
	}
	c.mu.Lock()
	ch, ok := c.tcpStreams[connID]
	if ok && frame.Type == FrameTCPClose {
		delete(c.tcpStreams, connID)
	}
	c.mu.Unlock()
	if ok {
		ch <- frame
	}
}

// tcpConnID extracts the conn_id from a tcp frame payload.
func tcpConnID(frame Frame) string {
	var payload struct {
		ConnID string `json:"conn_id"`
	}
	_ = json.Unmarshal(frame.Payload, &payload)
	return payload.ConnID
}

func (c *hubConn) write(frame Frame) error {
	data, err := EncodeFrame(frame)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := c.ws.WriteMessage(websocket.TextMessage, data); err != nil {
		return err
	}
	return nil
}

func (h *Hub) removeConn(nodeID string, conn *hubConn) {
	h.mu.Lock()
	if current, ok := h.conns[nodeID]; ok && current == conn {
		delete(h.conns, nodeID)
	}
	h.mu.Unlock()
	conn.mu.Lock()
	conn.closed = true
	// Fail every in-flight request: the pending slot is only removed by a
	// terminal frame, which a dead connection never sends. Close their channels
	// so waiting callers see the disconnect after draining any buffered frames.
	for reqID, request := range conn.pending {
		delete(conn.pending, reqID)
		close(request.frames)
	}
	for connID, ch := range conn.tcpStreams {
		delete(conn.tcpStreams, connID)
		close(ch)
	}
	conn.mu.Unlock()
	if h.statusHook != nil {
		h.statusHook(nodeID, false)
	}
}

func writeFrame(ws *websocket.Conn, frame Frame) error {
	data, err := EncodeFrame(frame)
	if err != nil {
		return err
	}
	return ws.WriteMessage(websocket.TextMessage, data)
}
