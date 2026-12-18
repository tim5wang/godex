package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/services/relay"
)

// TestRelayDownloadOutlivesDefaultForwardTimeout is the direct proof for the "no longer
// cut at 60 s" acceptance item.
//
// It has to take longer than the real default (60 s), because that constant is what the
// old code applied to EVERY forwarded request. The node here is a stand-in handler that
// emits a chunk per interval for longer than the deadline; the transport, the proxy, the
// timeout rule and the streaming path are the production ones. With the exemption
// removed this test fails with a 504 at ~60 s instead of receiving the full body.
//
// Skipped under -short, since a minute of wall clock does not belong in a quick loop.
func TestRelayDownloadOutlivesDefaultForwardTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: exceeds the 60 s default forward timeout on purpose")
	}
	const nodeID, credential = "slow-dl-node", "ck_slow_dl"

	// Total transfer time is deliberately ABOVE the 60 s default. 7 chunks every 10 s
	// = 70 s, so a timeout at 60 s truncates the body part-way instead of finishing.
	const chunks = 7
	const interval = 10 * time.Second

	hub := relay.NewHub(func(id, key string) bool { return id == nodeID && key == credential })
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	slowNode := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != relay.FileDownloadPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename=slow.bin")
		flusher, _ := w.(http.Flusher)
		for i := 0; i < chunks; i++ {
			if _, err := w.Write([]byte("chunk\n")); err != nil {
				return
			}
			// Flush is what turns buffered output into a relay stream chunk; without it
			// the node would hold everything until the end and this test would be
			// measuring the wrong thing.
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(interval):
			}
		}
	})

	agentServer := httptest.NewServer(hub)
	t.Cleanup(agentServer.Close)
	agent := relay.NewAgent(relay.AgentConfig{
		CenterURL:  "ws" + strings.TrimPrefix(agentServer.URL, "http"),
		NodeID:     nodeID,
		Credential: credential,
		Version:    "v1.2.0",
		Handler:    slowNode,
	})
	if err := agent.Start(context.Background()); err != nil {
		t.Fatalf("agent start: %v", err)
	}
	t.Cleanup(func() { _ = agent.Stop(context.Background()) })

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !hub.IsOnline(nodeID) {
		time.Sleep(10 * time.Millisecond)
	}
	if !hub.IsOnline(nodeID) {
		t.Fatal("relay agent did not come online")
	}

	// Default Timeout (zero): the production rule applies, which is the thing under test.
	proxy := relay.NewProxyHandler(hub, func(*http.Request) bool { return true })
	center := httptest.NewServer(proxy)
	t.Cleanup(center.Close)

	client := &http.Client{Timeout: 3 * time.Minute}
	started := time.Now()
	resp, err := client.Get(center.URL + "/control/nodes/" + nodeID + "/proxy" + relay.FileDownloadPath + "?path=slow.bin")
	if err != nil {
		t.Fatalf("download request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	received := 0
	buf := make([]byte, 1024)
	for {
		n, readErr := resp.Body.Read(buf)
		received += n
		if readErr != nil {
			break
		}
	}
	elapsed := time.Since(started)

	if elapsed <= 60*time.Second {
		t.Fatalf("transfer finished in %v; it must outlast the 60 s default to mean anything", elapsed)
	}
	want := chunks * len("chunk\n")
	if received != want {
		t.Fatalf("a truncated body means the forward timeout still cuts downloads: got %d of %d bytes after %v",
			received, want, elapsed)
	}
}
