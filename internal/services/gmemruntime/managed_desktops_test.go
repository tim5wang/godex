package gmemruntime

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

func TestNewDesktopInitializesGmemAuthority(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work-contexts.sqlite")
	store, err := OpenManagedDesktopFacts(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	desktop, err := store.Create(context.Background(), scope, workcontext.ContextInput{Title: "fresh"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateFact(context.Background(), scope, desktop.ID, workcontext.FactInput{
		Title: "fact", Content: "fresh desktop memory", Kind: "conclusion", Scope: "desktop",
	}); err != nil {
		t.Fatal(err)
	}
	receipt, err := store.FactCutover(context.Background(), scope, desktop.ID, "")
	if err == nil {
		t.Fatal("operation-less lookup unexpectedly returned a receipt")
	}
	var operation, mapping string
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT id,mapping_hash FROM wc_fact_cutovers
		WHERE tenant_id=? AND owner_id=? AND context_id=? AND phase='gmem'`,
		scope.TenantID, scope.OwnerID, desktop.ID).Scan(&operation, &mapping); err != nil {
		t.Fatal(err)
	}
	receipt, err = store.FactCutover(context.Background(), scope, desktop.ID, operation)
	if err != nil || receipt.Phase != workcontext.FactCutoverGmem || receipt.MappingHash != mapping {
		t.Fatalf("cutover receipt: %+v %v", receipt, err)
	}
	key := filepath.Join(filepath.Dir(path), "gmem-dev", "desktops", operation, "import", mapping)
	entries, err := os.ReadDir(key)
	if err != nil || len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".sqlite") {
		t.Fatalf("gmem target directory: %v %v", entries, err)
	}
}

func TestManagedFactsRejectUnknownAuthority(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work-contexts.sqlite")
	store, err := OpenManagedDesktopFacts(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	desktop, err := store.Create(ctx, scope, workcontext.ContextInput{Title: "broken initialization"})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE wc_fact_cutovers SET id='' WHERE tenant_id=? AND owner_id=? AND context_id=?`,
		scope.TenantID, scope.OwnerID, desktop.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Facts(ctx, scope, desktop.ID); !errors.Is(err, workcontext.ErrConflict) {
		t.Fatalf("managed facts with an unknown lifecycle = %v, want ErrConflict", err)
	}
	if _, err := store.RecallCurrent(ctx, scope, desktop.ID, "fallback"); !errors.Is(err, workcontext.ErrConflict) {
		t.Fatalf("managed recall with an unknown lifecycle = %v, want ErrConflict", err)
	}
	if _, err := store.CreateFact(ctx, scope, desktop.ID, workcontext.FactInput{
		Title: "blocked", Content: "must not write SQLite", Kind: "fact", Scope: "desktop",
	}); !errors.Is(err, workcontext.ErrConflict) {
		t.Fatalf("managed write with an unknown lifecycle = %v, want ErrConflict", err)
	}
}

// A directory that already exists with loose permissions must be repaired, not
// rejected. Whoever creates gmem-dev first used to decide whether the desktop
// would ever open: godex-memory-migrate takes a lock below it and the generic
// atomic writer mkdirs 0755, so a migration run left every later request failing.
func TestEnsurePrivateDirRepairsLooseMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gmem-dev")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(dir); err != nil {
		t.Fatalf("ensurePrivateDir on a 0755 directory = %v, want repair", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("mode after repair = %04o, want 0700", perm)
	}
}

// A symlinked component must never be followed: repairing its mode would mean
// chmod-ing a directory outside the store.
func TestEnsurePrivateDirRejectsSymlinkWithPath(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "real")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "gmem-dev")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	err := ensurePrivateDir(link)
	if err == nil {
		t.Fatal("ensurePrivateDir accepted a symlink")
	}
	// The message must name the offending path: the old one named neither the
	// path nor the mode, which left the operator with nothing to act on.
	if !strings.Contains(err.Error(), link) {
		t.Fatalf("error %q does not name the offending path", err)
	}
}
