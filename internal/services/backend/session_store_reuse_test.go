package backend

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/sessionstore"
)

// TestApplyConfigReusesStoreForSameDatabase guards the connection-pool leak.
//
// ApplyConfig used to open a fresh SQLite pool on every call and assign it over
// the old one without closing it. Each config reload (model switch, settings
// save, MCP edit) therefore left another set of connections behind, all racing
// for the same file lock — one of the sources of the "database is locked"
// warnings when two conversations ran at once.
func TestApplyConfigReusesStoreForSameDatabase(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Storage.SessionBackend = "sqlite"
	cfg.Storage.SQLitePath = filepath.Join(cfg.StateDir, "session-store.sqlite")
	service := newTestService(cfg, &stubCaller{responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("ok")}}}})

	service.mu.Lock()
	before := service.store
	service.mu.Unlock()
	if before == nil {
		t.Fatal("expected a session store after construction")
	}

	for round := 0; round < 3; round++ {
		if err := service.ApplyConfig(cfg); err != nil {
			t.Fatalf("apply config round %d: %v", round, err)
		}
	}

	service.mu.Lock()
	after := service.store
	service.mu.Unlock()
	if after != before {
		t.Fatal("ApplyConfig with an unchanged path must reuse the live store, not open another pool for the same file")
	}
}

// TestApplyConfigClosesRetiredStoreWhenPathChanges is the other half of the
// fix: moving to a different database must still take effect, and the pool that
// is no longer in use must be released instead of being left open.
func TestApplyConfigClosesRetiredStoreWhenPathChanges(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Storage.SessionBackend = "sqlite"
	cfg.Storage.SQLitePath = filepath.Join(cfg.StateDir, "session-store.sqlite")
	service := newTestService(cfg, &stubCaller{responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("ok")}}}})

	service.mu.Lock()
	retired := service.store
	service.mu.Unlock()
	retiredStore, ok := retired.(*sessionstore.SQLiteStore)
	if !ok {
		t.Fatalf("expected a SQLite store, got %T", retired)
	}

	moved := *cfg
	moved.Storage.SQLitePath = filepath.Join(cfg.StateDir, "moved.sqlite")
	if err := service.ApplyConfig(&moved); err != nil {
		t.Fatalf("apply config with a new path: %v", err)
	}

	service.mu.Lock()
	current := service.store
	service.mu.Unlock()
	if current == nil {
		t.Fatal("expected a store after moving the database path")
	}
	if current == retired {
		t.Fatal("changing storage.sqlite_path must open a store for the new file")
	}

	// The retired pool must be closed; a closed *sql.DB refuses further work.
	err := retiredStore.Save(context.Background(), sessionstore.SessionData{
		SessionID: "after-close",
		Manifest:  json.RawMessage(`{"session_id":"after-close"}`),
		State:     json.RawMessage(`{"messages":[]}`),
	})
	if err == nil {
		t.Fatal("expected the retired store to be closed, but it still accepts writes")
	}
}
