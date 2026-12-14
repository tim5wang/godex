package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// echoHashHandler is the node-side surface these tests forward into: it reads
// the whole body and answers with its sha256 hex, so a body that arrives
// truncated or reordered cannot pass as a success.
func echoHashHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		sum := sha256.Sum256(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sha256":"` + hexString(sum[:]) + `","bytes":` + itoa(len(body)) + `}`))
	})
}

func hexString(data []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, len(data)*2)
	for _, b := range data {
		out = append(out, digits[b>>4], digits[b&0x0f])
	}
	return string(out)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// bigUploadBody returns a deterministic, INCOMPRESSIBLE body of size bytes. The
// real failure was a 27 MiB binary (compressible only ~3x), so a repeated-text
// fixture would test gzip rather than the frame-size limit this bug was.
func bigUploadBody(size int) []byte {
	body := make([]byte, size)
	// A cheap LCG keeps the bytes pseudo-random (so gzip cannot shrink them)
	// while staying deterministic across runs.
	state := uint32(0x9e3779b9)
	for i := range body {
		state = state*1664525 + 1013904223
		body[i] = byte(state >> 24)
	}
	return body
}

// newRelayPair starts a hub plus one real agent serving handler, and returns a
// proxy pointed at that node.
func newRelayPair(t *testing.T, handler http.Handler) (*ProxyHandler, *httptest.Server) {
	t.Helper()
	const nodeID, credential = "node-big", "ck_big_test"
	hub, wsURL := serveRelayHub(t, func(id, key string) bool { return id == nodeID && key == credential })
	agent := NewAgent(AgentConfig{
		CenterURL:  wsURL,
		NodeID:     nodeID,
		Credential: credential,
		Version:    "v1.2.0",
		Handler:    handler,
	})
	if err := agent.Start(context.Background()); err != nil {
		t.Fatalf("agent start: %v", err)
	}
	t.Cleanup(func() { _ = agent.Stop(context.Background()) })
	waitOnline(t, hub, nodeID)
	proxy := NewProxyHandler(hub, func(*http.Request) bool { return true })
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	return proxy, server
}

// TestRelayLargeRequestBodyCrossesRelayIntact is the regression for the reported
// defect: a 27 MiB body through /control/nodes/{id}/proxy/{path} used to fail
// with {"error":"forward failed"} because the whole body travelled as ONE
// WebSocket frame. Chunked delivery must carry it byte-for-byte.
func TestRelayLargeRequestBodyCrossesRelayIntact(t *testing.T) {
	_, server := newRelayPair(t, echoHashHandler())

	const size = 27 << 20 // 27 MiB, the size that failed in the field
	body := bigUploadBody(size)
	want := sha256.Sum256(body)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		server.URL+"/control/nodes/node-big/proxy/files/upload?path=.", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("proxy request: %v", err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("27 MiB body must cross the relay, got %d: %s", resp.StatusCode, payload)
	}
	var got struct {
		SHA256 string `json:"sha256"`
		Bytes  int    `json:"bytes"`
	}
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatalf("decode echo: %v (%s)", err, payload)
	}
	if got.Bytes != size {
		t.Fatalf("body长度不符: got %d bytes, want %d", got.Bytes, size)
	}
	if got.SHA256 != hexString(want[:]) {
		t.Fatalf("body 内容不符: got %s, want %s", got.SHA256, hexString(want[:]))
	}
}

// TestRelayChunksLargeRequestBody pins the mechanism itself: a node advertising
// CapRequestChunk receives the body as bounded request_chunk frames plus one
// request_end, and never as a single oversized request frame.
func TestRelayChunksLargeRequestBody(t *testing.T) {
	hub, server := newTestHub(func(string, string) bool { return true })
	defer server.Close()
	defer hub.Shutdown(context.Background())

	client := dialTestNode(t, "ws"+strings.TrimPrefix(server.URL, "http"))
	defer client.close()
	client.send(t, Frame{
		Type: FrameHello, NodeID: "node-chunk", Credential: "x", Version: "v1.2.0",
		Caps: []string{CapGzip, CapRequestChunk},
	})
	if ok := client.recv(t); ok.Type != FrameHelloOK {
		t.Fatalf("expected hello_ok, got %#v", ok.Type)
	}

	body := bigUploadBody(4 << 20) // comfortably above requestChunkThreshold
	respCh := make(chan error, 1)
	go func() {
		// Answer only after consuming the whole body, so the hub's chunk loop is
		// exercised end to end rather than short-circuited by a fast reply.
		var assembled []byte
		for {
			frame := client.recv(t)
			switch frame.Type {
			case FrameRequest:
				if !frame.BodyStream {
					respCh <- errString("request frame must declare body_stream")
					return
				}
				if frame.BodyLength != int64(len(body)) {
					respCh <- errString("request frame must announce the body length")
					return
				}
				if frame.BodyB64 != "" {
					respCh <- errString("chunked request frame must carry no inline body")
					return
				}
			case FrameRequestChunk:
				chunk := decodeBodyB64(frame.BodyB64, frame.Compressed)
				if len(chunk) > requestChunkSize {
					respCh <- errString("chunk exceeded requestChunkSize")
					return
				}
				assembled = append(assembled, chunk...)
			case FrameRequestEnd:
				if !bytes.Equal(assembled, body) {
					respCh <- errString("assembled body mismatch")
					return
				}
				respCh <- nil
				return
			}
		}
	}()

	if _, _, err := hub.startRequest("node-chunk", ForwardRequest{Method: "POST", Path: "/upload", Body: body}); err != nil {
		t.Fatalf("startRequest: %v", err)
	}
	select {
	case err := <-respCh:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the chunked body")
	}
}

// TestRelayOldNodeKeepsSingleFrameBody pins backward compatibility: a node that
// does NOT advertise CapRequestChunk must still get exactly one request frame
// carrying the whole body, so an un-upgraded node keeps working unchanged.
func TestRelayOldNodeKeepsSingleFrameBody(t *testing.T) {
	hub, server := newTestHub(func(string, string) bool { return true })
	defer server.Close()
	defer hub.Shutdown(context.Background())

	client := dialTestNode(t, "ws"+strings.TrimPrefix(server.URL, "http"))
	defer client.close()
	// No CapRequestChunk: an old node.
	client.send(t, Frame{Type: FrameHello, NodeID: "node-old", Credential: "x", Version: "v1.0.0", Caps: []string{CapGzip}})
	if ok := client.recv(t); ok.Type != FrameHelloOK {
		t.Fatalf("expected hello_ok, got %#v", ok.Type)
	}

	body := bigUploadBody(2 << 20)
	// Read concurrently, exactly as a real node's read loop does. Reading only
	// after startRequest returns would let the socket buffer fill and stall the
	// hub's write — which is the very failure mode this test documents for a
	// single oversized frame.
	type readResult struct {
		frame Frame
		err   error
	}
	firstCh := make(chan readResult, 1)
	go func() {
		var result readResult
		defer func() { firstCh <- result }()
		_ = client.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, data, err := client.conn.ReadMessage()
		if err != nil {
			result.err = err
			return
		}
		result.frame, result.err = DecodeFrame(data)
	}()

	if _, _, err := hub.startRequest("node-old", ForwardRequest{Method: "POST", Path: "/upload", Body: body}); err != nil {
		t.Fatalf("startRequest: %v", err)
	}
	first := <-firstCh
	if first.err != nil {
		t.Fatalf("read request frame: %v", first.err)
	}
	frame := first.frame
	if frame.Type != FrameRequest {
		t.Fatalf("old node must receive a single request frame, got %#v", frame.Type)
	}
	if frame.BodyStream {
		t.Fatal("old node must not be told the body is chunked")
	}
	if got := decodeBodyB64(frame.BodyB64, frame.Compressed); !bytes.Equal(got, body) {
		t.Fatalf("old node body mismatch: got %d bytes, want %d", len(got), len(body))
	}
	// Give the hub a moment to prove it sends nothing further.
	client.conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, data, err := client.conn.ReadMessage(); err == nil {
		t.Fatalf("old node received an unexpected extra frame: %s", data)
	}
}

// TestProxyTooLargeIsRejectedBeforeRelay is the second half of the contract: a
// body above the ceiling must be a 413 that NAMES the limit, decided before any
// relay hop, and never the generic 502 "forward failed".
func TestProxyTooLargeIsRejectedBeforeRelay(t *testing.T) {
	proxy, server := newRelayPair(t, echoHashHandler())
	proxy.MaxBodyBytes = 4096 // keep the fixture small; the path is the same

	resp, err := http.Post(server.URL+"/control/nodes/node-big/proxy/files/upload",
		"application/octet-stream", bytes.NewReader(bigUploadBody(8192)))
	if err != nil {
		t.Fatalf("proxy request: %v", err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d: %s", resp.StatusCode, payload)
	}
	var failure proxyFailureBody
	if err := json.Unmarshal(payload, &failure); err != nil {
		t.Fatalf("decode failure body: %v (%s)", err, payload)
	}
	if failure.Kind != proxyFailureBodyTooLarge {
		t.Fatalf("expected kind %q, got %q", proxyFailureBodyTooLarge, failure.Kind)
	}
	if failure.LimitBytes != 4096 {
		t.Fatalf("failure body must state the limit, got %d", failure.LimitBytes)
	}
	if !strings.Contains(failure.Error, "4096") {
		t.Fatalf("failure text must name the limit, got %q", failure.Error)
	}
	if strings.Contains(string(payload), "forward failed") {
		t.Fatalf("must not fall back to the generic forward failure: %s", payload)
	}
}

// TestProxyFailureKindsAreDistinguishable covers requirement 3: a caller must be
// able to tell "too large" from "timeout" from "node error" from "node offline".
func TestProxyFailureKindsAreDistinguishable(t *testing.T) {
	t.Run("node offline", func(t *testing.T) {
		hub, _ := serveRelayHub(t, func(string, string) bool { return true })
		proxy := NewProxyHandler(hub, func(*http.Request) bool { return true })
		server := httptest.NewServer(proxy)
		defer server.Close()

		resp, err := http.Get(server.URL + "/control/nodes/node-ghost/proxy/meta")
		if err != nil {
			t.Fatalf("proxy request: %v", err)
		}
		defer resp.Body.Close()
		assertFailureKind(t, resp, http.StatusServiceUnavailable, proxyFailureNodeOffline)
	})

	t.Run("node timeout", func(t *testing.T) {
		proxy, server := newRelayPair(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(2 * time.Second)
		}))
		proxy.Timeout = 150 * time.Millisecond

		resp, err := http.Get(server.URL + "/control/nodes/node-big/proxy/hang")
		if err != nil {
			t.Fatalf("proxy request: %v", err)
		}
		defer resp.Body.Close()
		assertFailureKind(t, resp, http.StatusGatewayTimeout, proxyFailureTimeout)
	})

	t.Run("node error", func(t *testing.T) {
		// A panicking handler is the deterministic way to make the node answer
		// FrameError: the request reached the node and the node failed on its own.
		_, server := newRelayPair(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("node-side handler blew up")
		}))

		resp, err := http.Get(server.URL + "/control/nodes/node-big/proxy/boom")
		if err != nil {
			t.Fatalf("proxy request: %v", err)
		}
		defer resp.Body.Close()
		body := assertFailureKind(t, resp, http.StatusBadGateway, proxyFailureNodeError)
		if !strings.Contains(body.Detail, "node-side handler blew up") {
			t.Fatalf("node error detail must carry the node's reason, got %q", body.Detail)
		}
	})
}

// assertFailureKind decodes a proxy failure and pins status + kind.
func assertFailureKind(t *testing.T, resp *http.Response, wantStatus int, wantKind string) proxyFailureBody {
	t.Helper()
	payload, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d: %s", resp.StatusCode, wantStatus, payload)
	}
	var failure proxyFailureBody
	if err := json.Unmarshal(payload, &failure); err != nil {
		t.Fatalf("decode failure body: %v (%s)", err, payload)
	}
	if failure.Kind != wantKind {
		t.Fatalf("kind = %q, want %q: %s", failure.Kind, wantKind, payload)
	}
	return failure
}

type errString string

func (e errString) Error() string { return string(e) }
