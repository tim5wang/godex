package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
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

// relayUploadFixture stands up the exact production shape for a remote file
// upload: the node runs the REAL httpapi surface, reaches the center over a real
// relay agent+hub, and the caller posts to /control/nodes/{id}/proxy/files/upload.
type relayUploadFixture struct {
	// centerURL is the center-side proxy endpoint base.
	centerURL string
	// nodeWorkspace is the target node's workspace root (where files land).
	nodeWorkspace string
}

func newRelayUploadFixture(t *testing.T, limit int64) relayUploadFixture {
	t.Helper()
	const nodeID, credential = "files-node", "ck_files_relay"

	cfg := newTestConfig(t)
	cfg.Control.NodeID = nodeID
	cfg.Control.Credential = credential
	t.Setenv("GODEX_CONTROL_NODE_ID", nodeID)
	t.Setenv("GODEX_CONTROL_CREDENTIAL", credential)
	manager := newTestManager(t, cfg)

	// The node's own API: the very handler that serves /files/upload locally.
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

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !hub.IsOnline(nodeID) {
		time.Sleep(10 * time.Millisecond)
	}
	if !hub.IsOnline(nodeID) {
		t.Fatal("relay agent did not come online")
	}

	proxy := relay.NewProxyHandler(hub, func(*http.Request) bool { return true })
	if limit > 0 {
		proxy.MaxBodyBytes = limit
	}
	center := httptest.NewServer(proxy)
	t.Cleanup(center.Close)

	return relayUploadFixture{
		centerURL:     center.URL + "/control/nodes/" + nodeID + "/proxy",
		nodeWorkspace: cfg.WorkspaceDir,
	}
}

// TestRelayFilesUpload27MiBEndToEnd is the acceptance test for the reported
// defect: a 27 MiB file posted to the remote node's /files/upload must arrive
// byte-identical instead of failing with {"error":"forward failed"}.
func TestRelayFilesUpload27MiBEndToEnd(t *testing.T) {
	fixture := newRelayUploadFixture(t, 0)

	const size = 27 << 20
	data := make([]byte, size)
	// Incompressible content: the real payload was a compiled binary, and using
	// repeated text here would let gzip hide a frame-size problem.
	state := uint32(0x12345678)
	for i := range data {
		state = state*1664525 + 1013904223
		data[i] = byte(state >> 24)
	}
	want := sha256.Sum256(data)

	body, contentType := uploadBody(t, "godex-linux-amd64", data)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fixture.centerURL+"/files/upload?path=.", bytes.NewReader(body.Bytes()))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", contentType)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload request: %v", err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("27 MiB upload must succeed through the relay, got %d: %s", resp.StatusCode, payload)
	}

	var uploaded struct {
		Path string `json:"path"`
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	if err := json.Unmarshal(payload, &uploaded); err != nil {
		t.Fatalf("decode upload response: %v (%s)", err, payload)
	}

	// Verify on the NODE's filesystem: the bytes that actually landed must match
	// the source exactly. A status-only assertion would pass on a truncated write.
	landed := filepath.Join(fixture.nodeWorkspace, uploaded.Name)
	written, err := os.ReadFile(landed)
	if err != nil {
		t.Fatalf("read uploaded file %q: %v", landed, err)
	}
	if len(written) != size {
		t.Fatalf("uploaded file is %d bytes, want %d", len(written), size)
	}
	if got := sha256.Sum256(written); got != want {
		t.Fatalf("uploaded file sha256 mismatch: got %x, want %x", got, want)
	}
}

// TestRelayFilesUploadTooLargeIs413EndToEnd pins the refusal contract on the
// same surface: over the ceiling, the caller gets 413 naming the limit — never
// the generic "forward failed".
func TestRelayFilesUploadTooLargeIs413EndToEnd(t *testing.T) {
	const limit = 64 << 10
	fixture := newRelayUploadFixture(t, limit)

	body, contentType := uploadBody(t, "too-big.bin", bytes.Repeat([]byte("x"), limit*2))
	resp, err := http.Post(fixture.centerURL+"/files/upload?path=.", contentType, bytes.NewReader(body.Bytes()))
	if err != nil {
		t.Fatalf("upload request: %v", err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d: %s", resp.StatusCode, payload)
	}
	if !strings.Contains(string(payload), "limit") {
		t.Fatalf("refusal must name the limit, got %s", payload)
	}
	if strings.Contains(string(payload), "forward failed") {
		t.Fatalf("must not degrade to the generic forward failure: %s", payload)
	}
	// Nothing may be written into the node's workspace on a refused upload.
	entries, err := os.ReadDir(fixture.nodeWorkspace)
	if err != nil {
		t.Fatalf("read workspace: %v", err)
	}
	for _, entry := range entries {
		if entry.Name() == "too-big.bin" {
			t.Fatal("a refused upload must not reach the node's workspace")
		}
	}
}
