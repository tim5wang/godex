package remotetools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/contracts/protocol"
)

func TestWorkspaceReceiptReplayAndScope(t *testing.T) {
	export := WorkspaceExport{StateDir: t.TempDir(), WorkspaceDir: t.TempDir(), Directory: "shared/export", NodeID: "tool-node"}
	path := filepath.Join(export.WorkspaceDir, export.Directory)
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(path, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("first.txt")
	id := uuid.New()
	list := func(e WorkspaceExport, tenant, actor string, start bool) protocol.WorkspaceToolReceipt {
		t.Helper()
		receipt, err := e.List(t.Context(), tenant, actor, id, start)
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	if got := list(export, "t1", "alice", false); got.Status != protocol.WorkspaceToolMissing || got.Attempt != 0 {
		t.Fatal(got)
	}
	initial := list(export, "t1", "alice", true)
	if initial.Status != protocol.WorkspaceToolComplete || initial.Attempt != 1 || len(initial.Entries) != 1 || initial.Entries[0].Name != "first.txt" {
		t.Fatal(initial)
	}
	write("later.txt")
	for _, start := range []bool{false, true} {
		if got := list(export, "t1", "alice", start); !reflect.DeepEqual(got, initial) {
			t.Fatalf("replay %v changed: %+v", start, got)
		}
	}
	for _, actor := range [][2]string{{"t1", "bob"}, {"t2", "alice"}} {
		if got := list(export, actor[0], actor[1], false); got.Status != protocol.WorkspaceToolMissing {
			t.Fatalf("receipt visible across principals: %+v", got)
		}
	}
	changed := export
	changed.Directory = "shared"
	if got := list(changed, "t1", "alice", false); got.Status != protocol.WorkspaceToolMissing {
		t.Fatalf("receipt visible across exports: %+v", got)
	}
	for i := range maxEntries {
		write(fmt.Sprintf("entry-%03d", i))
	}
	got, err := export.List(t.Context(), "t1", "alice", uuid.New(), true)
	if err != nil || !got.Truncated || len(got.Entries) != maxEntries {
		t.Fatalf("bounded export: %+v, %v", got, err)
	}

	if err := os.Symlink(path, filepath.Join(export.WorkspaceDir, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", ".", "..", "shared/../../escape", path, "alias", "alias/nested"} {
		changed.Directory = bad
		for _, start := range []bool{true, false} {
			_, err := changed.List(t.Context(), "t1", "alice", id, start)
			if !errors.Is(err, ErrExportUnavailable) {
				t.Errorf("export %q start=%v: %v", bad, start, err)
			}
		}
	}
}

func TestWorkspaceReceiptConcurrentClaimAndFencing(t *testing.T) {
	ctx := t.Context()
	state := t.TempDir()
	first, err := openReceipts(ctx, state)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := openReceipts(ctx, state)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	scope := []byte("scope")
	id := uuid.NewString()
	started := make(chan struct{})
	finish := make(chan struct{})
	defer func() { close(finish) }()
	done := make(chan error, 1)
	var executions atomic.Int32
	go func() {
		_, err := workspaceReceipt(ctx, first, scope, id, true, func() protocol.WorkspaceToolReceipt {
			executions.Add(1)
			close(started)
			<-finish
			return protocol.WorkspaceToolReceipt{Status: protocol.WorkspaceToolComplete, Entries: []protocol.WorkspaceToolEntry{{Name: "old"}}}
		})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("first attempt did not start: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	replacement := func() protocol.WorkspaceToolReceipt {
		executions.Add(1)
		return protocol.WorkspaceToolReceipt{Status: protocol.WorkspaceToolComplete, Entries: []protocol.WorkspaceToolEntry{{Name: "new"}}}
	}
	got, err := workspaceReceipt(ctx, second, scope, id, true, replacement)
	if err != nil || got.Status != protocol.WorkspaceToolRunning || got.Attempt != 1 || executions.Load() != 1 {
		t.Fatalf("duplicate during lease: %+v, %v", got, err)
	}
	if _, err := second.ExecContext(ctx, "UPDATE workspace_list SET lease_until=0 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	got, err = readReceipt(ctx, second, scope, id)
	if err != nil || got.Status != protocol.WorkspaceToolExpired {
		t.Fatalf("expired lookup: %+v, %v", got, err)
	}
	got, err = workspaceReceipt(ctx, second, scope, id, true, replacement)
	if err != nil || got.Status != protocol.WorkspaceToolComplete || got.Attempt != 2 || executions.Load() != 2 {
		t.Fatalf("replacement: %+v, %v", got, err)
	}
	finish <- struct{}{}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	replayed, err := readReceipt(ctx, second, scope, id)
	if err != nil || !reflect.DeepEqual(replayed, got) || replayed.Entries[0].Name != "new" {
		t.Fatalf("late attempt changed receipt: %+v, %v", replayed, err)
	}

	expiredID := uuid.NewString()
	if attempt, err := claim(ctx, second, scope, expiredID, "expired-token", 0); err != nil || attempt != 1 {
		t.Fatalf("expired claim: %d, %v", attempt, err)
	}
	if committed, err := complete(ctx, second, scope, "expired-token", protocol.WorkspaceToolReceipt{ID: expiredID, Attempt: 1, Status: protocol.WorkspaceToolComplete}); err != nil || committed {
		t.Fatalf("expired lease without replacement committed: %t, %v", committed, err)
	}
}
