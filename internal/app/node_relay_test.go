package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/services/noderegistry"
	"github.com/tim5wang/godex/internal/services/relay"
	"github.com/tim5wang/godex/internal/version"
)

func TestNodeRelayWiresRegistryAndObservation(t *testing.T) {
	const remoteID = "remote-node"
	const credential = "test-node-credential"
	const title = "synthetic session title"
	home := t.TempDir()
	cfg := &config.Config{
		HomeDir:      home,
		StateDir:     filepath.Join(home, "state"),
		WorkspaceDir: t.TempDir(),
		Control: config.ControlConfig{
			NodeID: "self-node",
			Nodes:  []config.ControlNodeConfig{{ID: remoteID, Name: "Configured node"}},
		},
		Relay: config.RelayConfig{Observation: config.RelayObservationConfig{IncludeTitles: true}},
	}
	ctx := t.Context()
	wiring, err := NewNodeRelay(ctx, cfg, "0.0.0.0:8080")
	if err != nil {
		t.Fatalf("assemble node relay: %v", err)
	}
	t.Cleanup(func() {
		if err := wiring.Hub.Stop(context.Background()); err != nil {
			t.Errorf("stop relay hub: %v", err)
		}
	})
	getNode := func(id string) noderegistry.NodeView {
		t.Helper()
		node, err := wiring.Registry.Get(ctx, id)
		if err != nil {
			t.Fatalf("get node %q: %v", id, err)
		}
		return node
	}
	self := getNode("self-node")
	if self.Endpoint != "http://127.0.0.1:8080" || self.Version != version.Current().Version || self.RelayStatus != "connected" {
		t.Fatalf("unexpected self registration: %+v", self)
	}
	seeded := getNode(remoteID)
	if seeded.Name != "Configured node" || seeded.Source != "config" {
		t.Fatalf("unexpected configured registration: %+v", seeded)
	}
	if err := wiring.Registry.SetCredentialHash(ctx, remoteID, relay.HashCredential(credential)); err != nil {
		t.Fatalf("set synthetic node credential: %v", err)
	}

	disconnected := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wiring.Hub.ServeHTTP(w, r)
		close(disconnected)
	}))
	defer server.Close()
	dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	conn, _, err := dialer.DialContext(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("connect to relay hub: %v", err)
	}
	defer func() {
		_ = conn.Close()
		select {
		case <-disconnected:
		case <-time.After(3 * time.Second):
			t.Error("relay handler still running after closing the test connection")
		}
	}()
	deadline := time.Now().Add(3 * time.Second)
	_ = conn.SetReadDeadline(deadline)
	_ = conn.SetWriteDeadline(deadline)
	send := func(frame relay.Frame) {
		t.Helper()
		if err := conn.WriteJSON(frame); err != nil {
			t.Fatalf("send relay frame %q: %v", frame.Type, err)
		}
	}
	send(relay.Frame{Type: relay.FrameHello, NodeID: remoteID, Credential: credential})
	var hello relay.Frame
	if err := conn.ReadJSON(&hello); err != nil || hello.Type != relay.FrameHelloOK {
		t.Fatalf("relay hello response: type=%q err=%v", hello.Type, err)
	}
	connected := getNode(remoteID)
	if connected.RelayStatus != "connected" {
		t.Fatalf("relay status after hello = %q", connected.RelayStatus)
	}

	send(relay.Frame{Type: relay.FramePong})
	send(relay.Frame{Type: relay.FrameEvent, Kind: relay.EventKindSnapshot, Payload: json.RawMessage(`{"sessions":[{"id":"session-a","title":"` + title + `"}]}`)})
	send(relay.Frame{Type: relay.FrameEvent, Kind: "a04-test-event", Payload: json.RawMessage(`"sent once"`)})
	send(relay.Frame{Type: relay.FrameClose})
	select {
	case <-disconnected:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for the relay handler to finish")
	}
	node := getNode(remoteID)
	if node.RelayStatus != "disconnected" || !node.LastSeen.After(connected.LastSeen) {
		t.Fatalf("relay hooks did not record pong and disconnect: %+v", node)
	}
	view, found := wiring.EventStore.Overview(remoteID)
	if !found || len(view.Sessions) != 1 || view.Sessions[0].Title != title {
		t.Fatalf("unexpected relay snapshot projection: %+v", view)
	}
	count := 0
	for _, event := range view.RecentEvents {
		if event.Kind == "a04-test-event" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("relay event was recorded %d times, want once", count)
	}
}
