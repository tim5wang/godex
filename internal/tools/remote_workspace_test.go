package tools

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/placement"
)

func TestRemoteWorkspaceToolLooksUpInterruptedReceipt(t *testing.T) {
	var posts atomic.Int32
	callID := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/control/nodes/tool-node"+protocol.WorkspaceToolRoute || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Errorf("unexpected route or credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		id := r.Header.Get(protocol.WorkspaceToolCallIDHeader)
		if _, err := uuid.Parse(id); err != nil {
			t.Errorf("invalid call ID: %v", err)
		}
		if r.Method == http.MethodPost {
			if posts.Add(1) == 1 {
				callID <- id
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("lookup method %q", r.Method)
		}
		_ = json.NewEncoder(w).Encode(protocol.WorkspaceToolReceipt{ID: id, Attempt: 1, Status: protocol.WorkspaceToolComplete})
	}))
	defer server.Close()
	ctx := placement.WithRelayAuth(t.Context(), server.URL+"/api", "fixture")
	tool := NewRemoteWorkspaceTool(server.URL, "tool-node")
	if _, err := tool.Execute(t.Context(), nil); err == nil {
		t.Fatal("tool ran without a live relay grant")
	}
	if _, err := tool.Execute(ctx, map[string]any{"path": ".."}); err == nil {
		t.Fatal("unexpected model-selected path")
	}
	_, err := tool.Execute(ctx, nil)
	if posts.Load() != 1 {
		t.Fatalf("POST count after lost connection: %d", posts.Load())
	}
	id := <-callID
	if err == nil || !strings.Contains(err.Error(), id) {
		t.Fatalf("receipt ID missing from transport error: %v", err)
	}
	out, err := tool.Execute(ctx, map[string]any{"receipt_id": id})
	var result protocol.WorkspaceToolReceipt
	if err != nil || json.Unmarshal([]byte(out), &result) != nil || result.ID != id || result.Status != protocol.WorkspaceToolComplete {
		t.Fatalf("lookup: %s, %v", out, err)
	}
	if posts.Load() != 1 {
		t.Fatalf("lookup started a second POST: %d", posts.Load())
	}
}
