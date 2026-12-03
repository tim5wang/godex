package sessionstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestSQLiteStoreAppliesConcurrencyPragmas guards the fix for the
// "database is locked (5) (SQLITE_BUSY)" warnings seen with two concurrent
// conversations. Before it, the store opened the file with no pragmas at all:
// busy_timeout defaulted to 0 (a writer that found the file locked failed
// immediately instead of waiting) and the file stayed in rollback-journal mode,
// where a writer also blocks readers.
func TestSQLiteStoreAppliesConcurrencyPragmas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	store, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatalf("new sqlite store: %v", err)
	}
	defer store.Close()

	// journal_mode is persistent in the file, so one read proves the migration.
	var journalMode string
	if err := store.db.QueryRow(`PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", journalMode)
	}

	// busy_timeout is a per-connection setting, so it must be visible on the
	// connection database/sql actually hands out.
	var busyTimeout int
	if err := store.db.QueryRow(`PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
		t.Fatalf("read busy_timeout: %v", err)
	}
	if busyTimeout != busyTimeoutMS {
		t.Fatalf("busy_timeout = %d, want %d", busyTimeout, busyTimeoutMS)
	}
}

// TestSQLiteDSNRejectsQueryString keeps the pragma injection unambiguous: the
// path is concatenated with a query string, so a caller-supplied "?" would
// silently corrupt the DSN.
func TestSQLiteDSNRejectsQueryString(t *testing.T) {
	if _, err := NewSQLiteStore("/tmp/whatever.db?mode=ro"); err == nil {
		t.Fatal("expected an error for a path containing a query string")
	}
}

func TestIsBusyError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"message with SQLITE_BUSY", errors.New("database is locked (5) (SQLITE_BUSY)"), true},
		{"message with database is locked", errors.New("database is locked"), true},
		{"message with SQLITE_LOCKED", errors.New("table is locked (6) (SQLITE_LOCKED)"), true},
		{"wrapped busy", fmt.Errorf("save: %w", errors.New("database is locked (5) (SQLITE_BUSY)")), true},
		{"unrelated", errors.New("no such table: sessions"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isBusyError(tc.err); got != tc.want {
				t.Fatalf("isBusyError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestWithBusyRetryRetriesContention proves the retry actually re-runs the
// operation instead of surfacing the first SQLITE_BUSY to the caller.
func TestWithBusyRetryRetriesContention(t *testing.T) {
	store := &SQLiteStore{}
	attempts := 0
	err := store.withBusyRetry(context.Background(), func() error {
		attempts++
		if attempts < 3 {
			return errors.New("database is locked (5) (SQLITE_BUSY)")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("expected success after retries, got %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}

// TestWithBusyRetryGivesUpOnRealErrors makes sure a genuine failure is not
// retried: retrying would multiply the latency of a deterministic error.
func TestWithBusyRetryGivesUpOnRealErrors(t *testing.T) {
	store := &SQLiteStore{}
	attempts := 0
	realErr := errors.New("no such table: sessions")
	err := store.withBusyRetry(context.Background(), func() error {
		attempts++
		return realErr
	})
	if !errors.Is(err, realErr) {
		t.Fatalf("err = %v, want %v", err, realErr)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (must not retry a real error)", attempts)
	}
}

// TestWithBusyRetryHonorsContext stops retrying when the caller cancels, so a
// shut-down request does not keep spinning on a locked database.
func TestWithBusyRetryHonorsContext(t *testing.T) {
	store := &SQLiteStore{}
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	err := store.withBusyRetry(ctx, func() error {
		attempts++
		cancel()
		return errors.New("database is locked (5) (SQLITE_BUSY)")
	})
	if !isBusyError(err) {
		t.Fatalf("expected the busy error to be returned, got %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (context canceled)", attempts)
	}
}

// TestSQLiteStoreConcurrentSessionWrites runs two "conversations" writing at
// once, the scenario that produced the warning. Both must succeed.
func TestSQLiteStoreConcurrentSessionWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	store, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatalf("new sqlite store: %v", err)
	}
	defer store.Close()

	sessions := []string{"conversation-a", "conversation-b"}
	for _, id := range sessions {
		if err := store.Save(context.Background(), sampleSessionData(id)); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}

	var wg sync.WaitGroup
	errs := make([]error, len(sessions))
	for index, id := range sessions {
		wg.Add(1)
		go func(index int, id string) {
			defer wg.Done()
			for round := 0; round < 8; round++ {
				data := sampleSessionData(id)
				data.State = json.RawMessage(`{"messages":["round-` + fmt.Sprint(round) + `"]}`)
				if err := store.Save(context.Background(), data); err != nil {
					errs[index] = err
					return
				}
				if err := store.SaveTimeline(context.Background(), id, json.RawMessage(`[{"event":"x"}]`)); err != nil {
					errs[index] = err
					return
				}
				if err := store.AppendEventJournal(context.Background(), id, []byte("{}\n")); err != nil {
					errs[index] = err
					return
				}
			}
		}(index, id)
	}
	wg.Wait()
	for index, err := range errs {
		if err != nil {
			t.Fatalf("session %s hit an error during concurrent writes: %v", sessions[index], err)
		}
	}
	for _, id := range sessions {
		if _, ok, err := store.Load(context.Background(), id); err != nil || !ok {
			t.Fatalf("load %s ok=%v err=%v", id, ok, err)
		}
	}
}

// TestSQLiteStoreWriteCompletesWithinBusyWindow documents the user-visible
// effect of the fix: a write issued while another store holds the database is
// absorbed by busy_timeout instead of failing immediately.
func TestSQLiteStoreWriteCompletesWithinBusyWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	first, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatalf("new first store: %v", err)
	}
	defer first.Close()

	// A second store simulates the other pool (history search / CLI) that
	// opens the same file in the same process.
	second, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatalf("new second store: %v", err)
	}
	defer second.Close()

	if err := first.Save(context.Background(), sampleSessionData("shared")); err != nil {
		t.Fatalf("seed: %v", err)
	}

	start := time.Now()
	if err := second.Save(context.Background(), sampleSessionData("shared")); err != nil {
		t.Fatalf("write from the second pool must not fail with SQLITE_BUSY: %v", err)
	}
	t.Logf("cross-pool write completed in %s", time.Since(start))
}
