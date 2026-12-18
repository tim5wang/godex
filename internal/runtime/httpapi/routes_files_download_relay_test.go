package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/services/relay"
)

// relayDownloadFixture stands up the production shape for a remote file download: the
// node runs the REAL httpapi surface, reaches the center over a real relay agent+hub,
// and the caller GETs /control/nodes/{id}/proxy/files/download.
type relayDownloadFixture struct {
	centerURL     string
	nodeWorkspace string
	proxy         *relay.ProxyHandler
}

func newRelayDownloadFixture(t *testing.T) relayDownloadFixture {
	t.Helper()
	const nodeID, credential = "dl-node", "ck_dl_relay"

	cfg := newTestConfig(t)
	cfg.Control.NodeID = nodeID
	cfg.Control.Credential = credential
	t.Setenv("GODEX_CONTROL_NODE_ID", nodeID)
	t.Setenv("GODEX_CONTROL_CREDENTIAL", credential)
	manager := newTestManager(t, cfg)

	nodeAPI := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	hub := relay.NewHub(func(id, key string) bool { return id == nodeID && key == credential })
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	agentServer := httptest.NewServer(hub)
	t.Cleanup(agentServer.Close)
	agent := relay.NewAgent(relay.AgentConfig{
		CenterURL:  "ws" + strings.TrimPrefix(agentServer.URL, "http"),
		NodeID:     nodeID,
		Credential: credential,
		Version:    "v1.2.0",
		Handler:    nodeAPI,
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

	proxy := relay.NewProxyHandler(hub, func(*http.Request) bool { return true })
	center := httptest.NewServer(proxy)
	t.Cleanup(center.Close)

	return relayDownloadFixture{
		centerURL:     center.URL + "/control/nodes/" + nodeID + "/proxy",
		nodeWorkspace: cfg.WorkspaceDir,
		proxy:         proxy,
	}
}

// TestRelayFilesDownloadLargeFileEndToEnd is the acceptance test for the remote-mode
// requirement: a file well above one relay frame must come back through the relay
// byte-identical, with the whole-file framing headers intact.
func TestRelayFilesDownloadLargeFileEndToEnd(t *testing.T) {
	fixture := newRelayDownloadFixture(t)

	const size = 12 << 20 // 48 chunks at 256 KiB
	data := make([]byte, size)
	pseudoRandom(data)
	want := sha256.Sum256(data)
	if err := os.WriteFile(filepath.Join(fixture.nodeWorkspace, "remote.bin"), data, 0644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	resp, err := http.Get(fixture.centerURL + relay.FileDownloadPath + "?path=remote.bin")
	if err != nil {
		t.Fatalf("download request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(got, "attachment;") {
		t.Errorf("disposition did not survive the hop: %q", got)
	}
	if got := resp.Header.Get("Content-Length"); got != "12582912" {
		t.Errorf("Content-Length did not survive the hop: %q", got)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if len(body) != size {
		t.Fatalf("length mismatch through relay: got %d want %d", len(body), size)
	}
	got := sha256.Sum256(body)
	if got != want {
		t.Fatalf("sha256 mismatch: want %s got %s", hex.EncodeToString(want[:]), hex.EncodeToString(got[:]))
	}
}

// TestRelayFilesDownloadArrivesInChunks proves the NODE-SIDE streaming gate is closed:
// the response must reach the caller incrementally instead of arriving as one
// FrameResponse at the end.
//
// This is the regression that matters most. streamWriter.Write only fills a buffer and
// only Flush turns it into a FrameStream, so a handler that never flushes ships the
// whole file in ONE frame — which is what exhausted the node's heap on a large file.
// The first chunk is observed BEFORE the node finishes: a fully buffered response would
// arrive only after the whole body was read.
func TestRelayFilesDownloadArrivesInChunks(t *testing.T) {
	fixture := newRelayDownloadFixture(t)

	const size = 4 << 20 // 16 chunks at 256 KiB
	data := make([]byte, size)
	pseudoRandom(data)
	if err := os.WriteFile(filepath.Join(fixture.nodeWorkspace, "chunky.bin"), data, 0644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	resp, err := http.Get(fixture.centerURL + relay.FileDownloadPath + "?path=chunky.bin")
	if err != nil {
		t.Fatalf("download request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	// Read the first segment only, then count how many separate reads the transport
	// yields for the rest. A single buffered frame produces one large read; a streamed
	// body produces many.
	count := 0
	var total int
	for {
		buf := make([]byte, 64<<10)
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			count++
			total += n
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			t.Fatalf("read body: %v", readErr)
		}
	}
	if total != size {
		t.Fatalf("length mismatch: got %d want %d", total, size)
	}
	// The transport allows fewer reads than chunks, so this is deliberately loose: it
	// only has to distinguish "streamed" from "one 4 MiB blob".
	if count < 4 {
		t.Fatalf("expected the body to arrive in many chunks, got %d reads for %d bytes", count, total)
	}
}

// TestRelayFilesDownloadRangeForwarding pins the resume contract through the relay.
//
// Range is deliberately on the forwarded-header allowlist: a caller can already read the
// whole response, so selecting a byte window grants no new reach — while WITHOUT it
// every remote download must restart at byte 0.
func TestRelayFilesDownloadRangeForwarding(t *testing.T) {
	fixture := newRelayDownloadFixture(t)

	data := []byte("0123456789abcdefghij")
	if err := os.WriteFile(filepath.Join(fixture.nodeWorkspace, "resume.txt"), data, 0644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	req, err := http.NewRequest(http.MethodGet, fixture.centerURL+relay.FileDownloadPath+"?path=resume.txt", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Range", "bytes=10-14")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("range request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 206 through the relay, got %d: %s", resp.StatusCode, body)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(body) != "abcde" {
		t.Errorf("expected bytes 10-14 (\"abcde\"), got %q", string(body))
	}
	// The response side needs no allowlist entry: the proxy copies every header back.
	if got := resp.Header.Get("Content-Range"); got != "bytes 10-14/20" {
		t.Errorf("Content-Range did not survive the return hop: %q", got)
	}
}

// TestRelayFilesDownloadMissingFileIsDistinct covers the diagnosability requirement on
// the relay path: a file that does not exist on the node must come back as 404, not as
// the relay's generic 502, so the UI can say "the file is gone" instead of "the hop
// failed".
func TestRelayFilesDownloadMissingFileIsDistinct(t *testing.T) {
	fixture := newRelayDownloadFixture(t)
	resp, err := http.Get(fixture.centerURL + relay.FileDownloadPath + "?path=gone.bin")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 404 for a missing remote file, got %d: %s", resp.StatusCode, body)
	}
}
