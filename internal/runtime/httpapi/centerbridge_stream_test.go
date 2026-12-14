package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/tim5wang/godex/internal/services/noderegistry"
	"github.com/tim5wang/godex/internal/services/relay"
)

// forwardFakeCenter is the center half of the forward surface as the bridge sees it:
// a WebSocket that answers one tcp_open with one tcp_data chunk and then a tcp_close.
//
// It deliberately does NOT run a real node agent. What is under test here is the
// CREDENTIAL handling of the client (401 → rotate → retry), not the frame plumbing —
// relay's own tests drive the real agent for that, and repeating it would only make this
// test slower without covering another line.
type forwardFakeCenter struct {
	accept string
	mu     sync.Mutex
	seen   []string
}

func (f *forwardFakeCenter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	f.mu.Lock()
	f.seen = append(f.seen, token)
	f.mu.Unlock()

	if token != f.accept {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		frame, err := relay.DecodeFrame(data)
		if err != nil || frame.Type != relay.FrameTCPOpen {
			continue
		}
		connID := tcpOpenConnID(frame)
		if connID == "" {
			return
		}
		ack, _ := relay.EncodeFrame(relay.Frame{
			Type:    relay.FrameTCPOpenAck,
			Payload: rawJSON(`{"conn_id":"` + connID + `"}`),
		})
		if err := conn.WriteMessage(websocket.BinaryMessage, ack); err != nil {
			return
		}
		chunk, _ := relay.EncodeFrame(relay.Frame{
			Type:    relay.FrameTCPData,
			Payload: rawJSON(`{"conn_id":"` + connID + `"}`),
			BodyB64: "UkZCIDAwMy4wMDgK", // "RFB 003.008\n"
		})
		if err := conn.WriteMessage(websocket.BinaryMessage, chunk); err != nil {
			return
		}
		closing, _ := relay.EncodeFrame(relay.Frame{
			Type:    relay.FrameTCPClose,
			Payload: rawJSON(`{"conn_id":"` + connID + `"}`),
		})
		_ = conn.WriteMessage(websocket.BinaryMessage, closing)
		return
	}
}

func (f *forwardFakeCenter) credentials() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

func rawJSON(s string) []byte { return []byte(s) }

// tcpOpenConnID returns the conn_id of a tcp_open frame, or "" when the frame cannot be
// read. It takes no *testing.T because the fake center runs on a server goroutine, where
// failing a test is not safe — an unreadable frame simply ends the session.
func tcpOpenConnID(frame relay.Frame) string {
	var payload struct {
		ConnID string `json:"conn_id"`
	}
	if err := json.Unmarshal(frame.Payload, &payload); err != nil {
		return ""
	}
	return payload.ConnID
}

// TestCenterBridgeOpenNodeStreamRotatesOn401 is the property this deployment actually
// needs: the stored control.center_token is a cached copy, and a center that revoked it
// answers 401 to the forward handshake. Without the rotation the bridge reported a
// transport failure — indistinguishable from "the network is down" — for a credential it
// could have re-issued on the spot.
func TestCenterBridgeOpenNodeStreamRotatesOn401(t *testing.T) {
	center := &forwardFakeCenter{accept: "nk_fresh"}
	srv := httptest.NewServer(center)
	t.Cleanup(srv.Close)

	b := NewCenterBridge(srv.URL, "nk_stale")
	b.Client = srv.Client()
	rotateCalls := 0
	b.SetUnauthorizedHandler(func(context.Context) (string, error) {
		rotateCalls++
		return "nk_fresh", nil
	})

	stream, err := b.OpenNodeStream(context.Background(), "node-a", "127.0.0.1:5900")
	if err != nil {
		t.Fatalf("OpenNodeStream: %v", err)
	}
	defer stream.Close()

	banner := make([]byte, 12)
	if _, err := io.ReadFull(stream, banner); err != nil {
		t.Fatalf("read banner: %v", err)
	}
	if got := string(banner); got != "RFB 003.008\n" {
		t.Fatalf("banner = %q, want the RFB version", got)
	}
	if rotateCalls != 1 {
		t.Errorf("rotation attempts = %d, want exactly 1", rotateCalls)
	}
	if got := center.credentials(); len(got) != 2 || got[0] != "nk_stale" || got[1] != "nk_fresh" {
		t.Errorf("credentials seen = %v, want [nk_stale nk_fresh] (the retry must use the new one)", got)
	}
}

// A bridge with no rotation handler must surface the refusal instead of retrying with a
// credential it does not have.
func TestCenterBridgeOpenNodeStreamWithoutRotationSurfaces401(t *testing.T) {
	center := &forwardFakeCenter{accept: "nk_other"}
	srv := httptest.NewServer(center)
	t.Cleanup(srv.Close)

	b := NewCenterBridge(srv.URL, "nk_stale")
	b.Client = srv.Client()

	if _, err := b.OpenNodeStream(context.Background(), "node-a", "127.0.0.1:5900"); err == nil {
		t.Fatal("expected an error when the credential is refused and cannot be rotated")
	}
	if got := center.credentials(); len(got) != 1 {
		t.Errorf("credentials seen = %v, want a single attempt with no retry", got)
	}
}

// An unconfigured bridge must refuse rather than dial an empty URL, so the caller gets
// the topology error instead of a confusing parse failure.
func TestCenterBridgeOpenNodeStreamRequiresEndpoint(t *testing.T) {
	b := NewCenterBridge("", "")
	if _, err := b.OpenNodeStream(context.Background(), "node-a", "127.0.0.1:5900"); err == nil {
		t.Fatal("expected an error from a bridge with no center configured")
	}
}

// KnownNode is the classifier's only evidence, so both answers must be honest: a node
// the center holds answers true, an unknown one (and a broken center) false.
func TestCenterBridgeKnownNode(t *testing.T) {
	center := &fakeCenter{nodes: []noderegistry.NodeView{{ID: "node-a"}}}
	b := newTestBridge(t, center)

	if !b.KnownNode(context.Background(), "node-a") {
		t.Error("KnownNode(node-a) = false, want true: the center holds it")
	}
	if b.KnownNode(context.Background(), "node-missing") {
		t.Error("KnownNode(node-missing) = true, want false")
	}
}
