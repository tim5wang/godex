package mcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCachedToolDiscoveryNonBlockingAndCoalesced(t *testing.T) {
	released := make(chan struct{})
	var releaseOnce sync.Once
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-released:
		case <-r.Context().Done():
			return
		}
		// 400 is terminal, so the SDK's own transport retries do not muddy
		// the probe accounting below.
		http.Error(w, "unavailable", http.StatusBadRequest)
	}))
	defer slow.Close()

	m := NewManager(filepath.Join(t.TempDir(), "mcp.json"), "", "")
	defer m.Close()
	if err := m.UpsertTransientServer(ServerConfig{Name: "slow", Type: ServerTypeHTTP, URL: slow.URL}); err != nil {
		t.Fatal(err)
	}

	// Snapshot reads never block on I/O: they report "discovering" while the
	// single background probe is in flight.
	start := time.Now()
	for i := 0; i < 50; i++ {
		items, status := m.CachedServerTools("slow")
		if len(items) != 0 || status.State != "discovering" {
			t.Fatalf("unexpected snapshot: %+v, %+v", items, status)
		}
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("cache-only registration blocked for %s", elapsed)
	}

	// Waiters join the in-flight probe rather than opening their own.
	waitCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := m.ListServerTools(waitCtx, "slow"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter cancellation: %v", err)
	}
	m.mu.RLock()
	flight := m.toolDiscoveries["slow"]
	shared := len(m.toolDiscoveries)
	m.mu.RUnlock()
	if shared != 1 || flight == nil {
		t.Fatalf("expected one shared probe, got %d", shared)
	}

	// A second waiter must observe the same probe, not a new one.
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer shortCancel()
	_, _ = m.ListServerTools(shortCtx, "slow")
	m.mu.RLock()
	sameFlight := m.toolDiscoveries["slow"] == flight
	m.mu.RUnlock()
	if !sameFlight {
		t.Fatal("second waiter started its own probe")
	}

	releaseOnce.Do(func() { close(released) })
	if _, err := m.ListServerTools(context.Background(), "slow"); err == nil {
		t.Fatal("expected the probe to fail against an unavailable server")
	}
	<-flight.done
	if flight.err == nil {
		t.Fatal("expected the shared probe to report its failure")
	}

	_, status := m.CachedServerTools("slow")
	if status.State != "unavailable" || status.Error == "" {
		t.Fatalf("status after failure: %+v", status)
	}
}

func TestToolDiscoveryFailureCooldownAndConfigInvalidation(t *testing.T) {
	var attempts atomic.Int32
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		http.Error(w, "unavailable", http.StatusBadRequest)
	}))
	defer bad.Close()

	m := NewManager(filepath.Join(t.TempDir(), "mcp.json"), "", "")
	defer m.Close()
	server := ServerConfig{Name: "test", Type: ServerTypeHTTP, URL: bad.URL}
	if err := m.UpsertTransientServer(server); err != nil {
		t.Fatal(err)
	}

	if _, err := m.ListServerTools(context.Background(), "test"); err == nil {
		t.Fatal("expected failure")
	}
	afterFirst := attempts.Load()
	// The cooldown must suppress every repeat probe inside its window.
	for i := 0; i < 5; i++ {
		if _, err := m.ListServerTools(context.Background(), "test"); err == nil {
			t.Fatal("expected failure")
		}
	}
	if got := attempts.Load(); got != afterFirst {
		t.Fatalf("cooldown was ignored: %d -> %d requests after the first failure", afterFirst, got)
	}

	good := fakeHTTPServer(t)
	server.URL = good.URL
	if err := m.UpsertTransientServer(server); err != nil {
		t.Fatal(err)
	}
	items, err := m.ListServerTools(context.Background(), "test")
	if err != nil {
		t.Fatalf("config change did not clear failure: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected the new server's 3 tools, got %+v", items)
	}
}

func TestToolDiscoveryInvalidationDiscardsInflightResult(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startOnce.Do(func() { close(started) })
		select {
		case <-r.Context().Done():
		case <-release:
		}
		http.Error(w, "unavailable", http.StatusBadRequest)
	}))
	defer slow.Close()
	defer close(release)

	m := NewManager(filepath.Join(t.TempDir(), "mcp.json"), "", "")
	defer m.Close()
	server := ServerConfig{Name: "test", Type: ServerTypeHTTP, URL: slow.URL}
	if err := m.UpsertTransientServer(server); err != nil {
		t.Fatal(err)
	}
	m.CachedServerTools("test")
	<-started
	m.mu.RLock()
	stale := m.toolDiscoveries["test"]
	m.mu.RUnlock()

	good := fakeHTTPServer(t)
	server.URL = good.URL
	if err := m.UpsertTransientServer(server); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ListServerTools(context.Background(), "test"); err != nil {
		t.Fatalf("rediscovery after config change: %v", err)
	}
	if stale != nil {
		<-stale.done
	}
	items, status := m.CachedServerTools("test")
	if len(items) != 3 || !status.Online {
		t.Fatalf("stale discovery overwrote the cache: %v %+v", items, status)
	}
}

func TestMCPClientBusyWaitHonorsContext(t *testing.T) {
	server := ServerConfig{Name: "busy", Type: ServerTypeHTTP, URL: "http://localhost"}
	entry := &clientEntry{sig: serverSignature(server), gate: make(chan struct{}, 1)}
	entry.lastUsed.Store(time.Now().UnixNano())
	entry.gate <- struct{}{}
	m := &Manager{clients: map[string]*clientEntry{"busy": entry}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := withClient(m, ctx, server, func(rpcClient) (bool, error) { t.Error("entered busy client"); return false, nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}
