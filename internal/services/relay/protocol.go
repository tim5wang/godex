package relay

import (
	"encoding/json"
	"fmt"
)

// FrameType identifies the relay frame kind exchanged between a node and the
// center hub over a single WebSocket connection.
type FrameType string

const (
	// FrameHello is sent by a node immediately after connecting: node_id,
	// credential, version, and capabilities.
	FrameHello FrameType = "hello"
	// FrameHelloOK is sent by the hub once a hello frame is accepted.
	FrameHelloOK FrameType = "hello_ok"
	// FrameHelloError is sent by the hub when a hello frame is rejected.
	FrameHelloError FrameType = "hello_err"
	// FrameRequest carries a forwarded API request from hub to node.
	FrameRequest FrameType = "request"
	// FrameRequestChunk carries one slice of a request body whose FrameRequest
	// set body_stream. Chunks append in arrival order (one WebSocket is FIFO).
	FrameRequestChunk FrameType = "request_chunk"
	// FrameRequestEnd marks a body_stream request body complete; the node
	// dispatches the handler only after it arrives.
	FrameRequestEnd FrameType = "request_end"
	// FrameRequestCancel ends one forwarded request when its caller leaves.
	FrameRequestCancel FrameType = "request_cancel"
	// FrameResponse carries the final response for a non-streaming request.
	FrameResponse FrameType = "response"
	// FrameStream carries a chunk of a streaming response body.
	FrameStream FrameType = "stream"
	// FrameStreamEnd marks the end of a streaming response.
	FrameStreamEnd FrameType = "stream_end"
	// FrameStreamInput carries reverse-direction bytes (e.g. terminal input).
	FrameStreamInput FrameType = "stream_input"
	// FramePing is an application-level liveness probe (hub → node).
	FramePing FrameType = "ping"
	// FramePong acknowledges a ping (node → hub).
	FramePong FrameType = "pong"
	// FrameEvent carries an unsolicited node→hub state update (session/job/approval).
	FrameEvent FrameType = "event"
	// FrameTCPOpen asks the node to dial a TCP target (conn_id + target in payload).
	FrameTCPOpen FrameType = "tcp_open"
	// FrameTCPOpenAck confirms the node successfully dialed the target for a
	// tcp_open request; OpenTCPStream blocks until it (or tcp_close) arrives so
	// callers learn the dial result synchronously.
	FrameTCPOpenAck FrameType = "tcp_open_ack"
	// FrameTCPData carries one direction of a forwarded TCP byte stream.
	FrameTCPData FrameType = "tcp_data"
	// FrameTCPClose closes a forwarded TCP connection (either side).
	FrameTCPClose FrameType = "tcp_close"
	// FrameError carries a per-request error reply.
	FrameError FrameType = "error"
	// FrameClose is a graceful shutdown notice from either side.
	FrameClose FrameType = "close"
)

var validFrameTypes = map[FrameType]bool{
	FrameHello:         true,
	FrameHelloOK:       true,
	FrameHelloError:    true,
	FrameRequest:       true,
	FrameRequestChunk:  true,
	FrameRequestEnd:    true,
	FrameRequestCancel: true,
	FrameResponse:      true,
	FrameStream:        true,
	FrameStreamEnd:     true,
	FrameStreamInput:   true,
	FramePing:          true,
	FramePong:          true,
	FrameEvent:         true,
	FrameTCPOpen:       true,
	FrameTCPOpenAck:    true,
	FrameTCPData:       true,
	FrameTCPClose:      true,
	FrameError:         true,
	FrameClose:         true,
}

// Frame is the JSON envelope for every relay message. One WebSocket carries
// many concurrent requests multiplexed by ReqID.
type Frame struct {
	Type       FrameType         `json:"type"`
	Seq        int64             `json:"seq,omitempty"`
	T          int64             `json:"t,omitempty"`
	ReqID      string            `json:"req_id,omitempty"`
	NodeID     string            `json:"node_id,omitempty"`
	Credential string            `json:"credential,omitempty"`
	Version    string            `json:"version,omitempty"`
	Caps       []string          `json:"caps,omitempty"`
	Reason     string            `json:"reason,omitempty"`
	Method     string            `json:"method,omitempty"`
	Path       string            `json:"path,omitempty"`
	Query      string            `json:"query,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Status     int               `json:"status,omitempty"`
	BodyB64    string            `json:"body_b64,omitempty"`
	Compressed bool              `json:"compressed,omitempty"`
	// BodyStream, set on a FrameRequest, tells the node that the body arrives in
	// FrameRequestChunk frames and is complete at FrameRequestEnd. Absent means
	// the legacy single-frame body in BodyB64, so an old node reading it behaves
	// exactly as before.
	BodyStream bool `json:"body_stream,omitempty"`
	// BodyLength is the raw (pre-base64) body size, so a chunked receiver can
	// preallocate instead of regrowing a 27 MiB buffer, and can refuse an
	// oversized body before any chunk reaches it.
	BodyLength int64           `json:"body_len,omitempty"`
	Final      bool            `json:"final,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Payload    json.RawMessage `json:"payload,omitempty"`
}

// CapGzip is a relay capability negotiated in the hello handshake. When both
// the node and the hub advertise it, large frame bodies are gzip-compressed
// before base64 encoding to slash cross-network traffic (LLM contexts are
// highly compressible JSON). Frames whose body is below the compression
// threshold stay plain so small control frames pay no CPU cost. The flag lives
// per frame (Compressed), so a peer that does not advertise gzip simply never
// sees compressed bodies — old nodes keep working unchanged.
const CapGzip = "gzip"

// CapRequestChunk is advertised by a node that accepts a request body split
// across FrameRequestChunk frames. The hub chunks only for nodes that advertise
// it: a single frame carrying a 27 MiB base64 body (36 MiB on the wire) blows
// through the per-frame write deadline, so the upload fails with a bare
// "forward failed". Old nodes keep the single-frame path and their behavior is
// unchanged.
const CapRequestChunk = "request_chunk"

// EncodeFrame serializes a frame to its wire representation.
func EncodeFrame(f Frame) ([]byte, error) {
	return json.Marshal(f)
}

// DecodeFrame parses a wire representation back into a Frame. It rejects
// malformed JSON and unknown frame types so callers never dispatch on
// unexpected message kinds.
func DecodeFrame(data []byte) (Frame, error) {
	var frame Frame
	if err := json.Unmarshal(data, &frame); err != nil {
		return Frame{}, fmt.Errorf("decode relay frame: %w", err)
	}
	if !validFrameTypes[frame.Type] {
		return Frame{}, fmt.Errorf("unknown relay frame type %q", frame.Type)
	}
	return frame, nil
}
