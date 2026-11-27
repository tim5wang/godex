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
