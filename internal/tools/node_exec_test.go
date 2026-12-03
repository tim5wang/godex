package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// nodeExecCenter is a fake center that speaks the node exec SSE protocol:
// cumulative snapshots on data lines, then a final event carrying exit_code.
type nodeExecCenter struct {
	server   *httptest.Server
	requests atomic.Int32
	lastAuth string
	lastBody map[string]string
	lastPath string
}

func newNodeExecCenter(t *testing.T, exitCode int, output string) *nodeExecCenter {
	t.Helper()
	center := &nodeExecCenter{}
	center.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		center.requests.Add(1)
		center.lastAuth = r.Header.Get("Authorization")
		center.lastPath = r.URL.Path
		center.lastBody = nil
		_ = json.NewDecoder(r.Body).Decode(&center.lastBody)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		// Two cumulative snapshots: the tool must emit only the delta.
		snapshot := output
		if len(output) > 4 {
			snapshot = output[:len(output)/2]
		}
		for _, chunk := range []map[string]any{
			{"output": snapshot, "final": false},
			{"output": output, "final": false},
			{"output": output, "final": true, "exit_code": exitCode},
		} {
			data, _ := json.Marshal(chunk)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	t.Cleanup(center.server.Close)
	return center
}

func TestNodeExecRunsCommandAndReportsExitCode(t *testing.T) {
	center := newNodeExecCenter(t, 3, "boom\n")
	tool := NewNodeExecTool(center.server.URL)

	out, err := tool.Execute(relayBoundContext(t, center.server), map[string]interface{}{
		"id":      "node-a",
		"command": "printf 'boom\\n'; exit 3",
	})
	if err != nil {
		t.Fatalf("node_exec: %v", err)
	}
	var parsed nodeExecResult
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("node_exec output is not JSON: %v (%s)", err, out)
	}
	if parsed.ExitCode != 3 {
		t.Fatalf("expected exit_code 3, got %+v", parsed)
	}
	// Cumulative snapshots must not be concatenated twice.
	if parsed.Output != "boom\n" {
		t.Fatalf("output should be the deduplicated text, got %q", parsed.Output)
	}
	if !parsed.StreamComplete || !parsed.StreamsMerged {
		t.Fatalf("expected a complete merged stream, got %+v", parsed)
	}
	if parsed.NodeID != "node-a" {
		t.Fatalf("expected node id to be echoed, got %+v", parsed)
	}
	if center.lastPath != "/api/control/nodes/node-a/proxy/v1/exec" {
		t.Fatalf("unexpected proxy path %q", center.lastPath)
	}
}

// TestNodeExecSendsCommandAsOneStringAndUsesRelayToken pins two red lines: the
// command is transported verbatim as a single JSON field (nothing is expanded or
// split locally), and the bearer is the current turn's relay grant rather than a
// process-wide admin token.
func TestNodeExecSendsCommandAsOneStringAndUsesRelayToken(t *testing.T) {
	center := newNodeExecCenter(t, 0, "ok\n")
	tool := NewNodeExecTool(center.server.URL)

	command := `echo "$HOME" && ls | grep -c . ; cat <<'EOF'
$(whoami)
EOF`
	args := map[string]interface{}{
		"id":            "node-a",
		"command":       command,
		"workspace_dir": "/srv/app",
	}
	if _, err := tool.Execute(relayBoundContext(t, center.server), args); err != nil {
		t.Fatalf("node_exec: %v", err)
	}
	if center.lastBody["command"] != command {
		t.Fatalf("command was altered in transit:\nwant %q\ngot  %q", command, center.lastBody["command"])
	}
	if center.lastBody["workspace_dir"] != "/srv/app" {
		t.Fatalf("workspace_dir was not forwarded: %+v", center.lastBody)
	}
	if got := center.lastAuth; got != "Bearer fixture" {
		t.Fatalf("expected the relay grant bearer, got %q", got)
	}
}

// TestNodeExecWithoutRelayGrantExplainsItself: no live grant is a session-state
// fact answered as ordinary text, and nothing is sent to the center.
func TestNodeExecWithoutRelayGrantExplainsItself(t *testing.T) {
	center := newNodeExecCenter(t, 0, "ok\n")
	tool := NewNodeExecTool(center.server.URL)

	out, err := tool.Execute(context.Background(), map[string]interface{}{
		"id":      "node-a",
		"command": "uptime",
	})
	if err != nil {
		t.Fatalf("missing relay grant should be explained, not raised: %v", err)
	}
	if !strings.Contains(out, "实时授权") {
		t.Fatalf("expected an explanatory message, got %q", out)
	}
	if center.requests.Load() != 0 {
		t.Fatalf("no request may reach the center without a grant, got %d", center.requests.Load())
	}
}

func TestNodeExecUnconfiguredCenterExplainsItself(t *testing.T) {
	for _, center := range []string{"", "ftp://example.com", "https://user:pw@example.com"} {
		out, err := NewNodeExecTool(center).Execute(context.Background(), map[string]interface{}{
			"id":      "node-a",
			"command": "uptime",
		})
		if err != nil {
			t.Fatalf("center %q returned an error: %v", center, err)
		}
		if !strings.Contains(out, "未配置 center") {
			t.Fatalf("center %q lacks guidance: %s", center, out)
		}
	}
}

// TestNodeExecRejectsUnsafeNodeIDAndEmptyCommand: the id goes through the same
// validator as node_get, so traversal cannot escape the single-node route.
func TestNodeExecRejectsUnsafeNodeIDAndEmptyCommand(t *testing.T) {
	center := newNodeExecCenter(t, 0, "ok\n")
	tool := NewNodeExecTool(center.server.URL)
	ctx := relayBoundContext(t, center.server)

	for _, id := range []string{"", "..", "a/b", "a\\b", "a%2Fb", "../other"} {
		if _, err := tool.Execute(ctx, map[string]interface{}{"id": id, "command": "uptime"}); err == nil {
			t.Fatalf("node_exec accepted unsafe id %q", id)
		}
	}
	for _, command := range []string{"", "   "} {
		if _, err := tool.Execute(ctx, map[string]interface{}{"id": "node-a", "command": command}); err == nil {
			t.Fatalf("node_exec accepted empty command %q", command)
		}
	}
	if center.requests.Load() != 0 {
		t.Fatalf("invalid input must not reach the center, got %d requests", center.requests.Load())
	}
}

// TestNodeExecBoundsHugeOutput: a remote command that floods stdout must not
// flood the context. The retained text is bounded and flagged truncated.
func TestNodeExecBoundsHugeOutput(t *testing.T) {
	huge := strings.Repeat("0123456789abcdef", 64<<10) // 1 MiB
	center := newNodeExecCenter(t, 0, huge)
	tool := NewNodeExecTool(center.server.URL)

	out, err := tool.Execute(relayBoundContext(t, center.server), map[string]interface{}{
		"id":      "node-a",
		"command": "cat big.log",
	})
	if err != nil {
		t.Fatalf("node_exec: %v", err)
	}
	var parsed nodeExecResult
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !parsed.Truncated {
		t.Fatalf("expected truncated=true for 1MiB of output: %+v", parsed)
	}
	if parsed.OutputBytes != int64(len(huge)) {
		t.Fatalf("expected the full byte count %d, got %d", len(huge), parsed.OutputBytes)
	}
	if len(parsed.Output) >= len(huge) {
		t.Fatalf("retained output must be bounded, got %d bytes", len(parsed.Output))
	}
	if !strings.Contains(parsed.Output, "output truncated") {
		t.Fatalf("expected a truncation notice, got %q", parsed.Output[:min(len(parsed.Output), 200)])
	}
}

func TestNodeExecReportsCenterFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"node access denied"}`))
	}))
	t.Cleanup(server.Close)

	_, err := NewNodeExecTool(server.URL).Execute(relayBoundContext(t, server), map[string]interface{}{
		"id":      "node-a",
		"command": "uptime",
	})
	if err == nil {
		t.Fatal("expected an error for HTTP 403")
	}
	if !strings.Contains(err.Error(), "403") {
		t.Fatalf("error should carry the status: %v", err)
	}
}

// TestNodeExecDeclaresRemoteNotLocalInItsDescription keeps the model-facing
// contract honest: the tool says where the command runs, that it needs approval
// every call, and that the bundle is opt-in.
func TestNodeExecDeclaresRemoteNotLocalInItsDescription(t *testing.T) {
	spec := NewNodeExecTool("https://center.example.com").Spec()
	if spec.Name != "node_exec" {
		t.Fatalf("unexpected name %q", spec.Name)
	}
	if spec.ParallelReadOnly {
		t.Fatal("node_exec mutates a remote machine and must not run in parallel")
	}
	lowered := strings.ToLower(spec.Description)
	for _, want := range []string{"remote", "approval", "opt-in"} {
		if !strings.Contains(lowered, want) {
			t.Fatalf("description must mention %q: %s", want, spec.Description)
		}
	}
	// The tool must not accept an argv array: one string only.
	props, _ := spec.InputSchema["properties"].(map[string]interface{})
	if _, ok := props["command"]; !ok {
		t.Fatalf("expected a command property: %+v", props)
	}
	for _, forbidden := range []string{"argv", "args", "shell"} {
		if _, ok := props[forbidden]; ok {
			t.Fatalf("node_exec must not accept %q", forbidden)
		}
	}
}
