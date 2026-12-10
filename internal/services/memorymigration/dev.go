package memorymigration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/fsutil"
	"github.com/tim5wang/godex/internal/platform/processlock"
	"github.com/tim5wang/godex/internal/sessionstore"
)

type devDesktop struct {
	workcontext.Scope
	Desktop   string `json:"desktop_id"`
	Operation string `json:"operation_id,omitempty"`
}

func runDevMigration(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("godex-memory-migrate dev", flag.ContinueOnError)
	address := flags.String("addr", "", "HTTP listen address that must be unused before migration")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected development migration arguments")
	}
	if *address != "" {
		listener, err := net.Listen("tcp", *address)
		if err != nil {
			return fmt.Errorf("stop the existing GoDex process before migration: %w", err)
		}
		defer listener.Close()
	}
	manager, err := config.NewManager(config.Options{})
	if err != nil {
		return err
	}
	return migrateDevMemory(ctx, manager.Current(), out)
}

func migrateDevMemory(ctx context.Context, cfg *config.Config, out io.Writer) error {
	if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.MemoryDir, 0700); err != nil {
		return err
	}
	path := filepath.Join(cfg.StateDir, "work-contexts.sqlite")
	source, err := workcontext.Open(path)
	if err != nil {
		return err
	}
	defer source.Close()
	// gmem-dev holds the per-desktop fact projections and must stay private: the
	// desktop store refuses to open a world-readable one. Create it here, before
	// the lock helper (which mkdirs 0755) and the atomic writer can create it first.
	gmemDir := filepath.Join(cfg.StateDir, "gmem-dev")
	if err := os.MkdirAll(gmemDir, 0o700); err != nil {
		return err
	}
	lock, err := processlock.Acquire(filepath.Join(gmemDir, "migration.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := memory.NewManager(cfg.MemoryDir).MigrateLegacyCandidates(cfg.TempDir); err != nil {
		return fmt.Errorf("migrate temporary memory inbox: %w", err)
	}
	localOwner := memory.Owner{UserID: "local-operator"}
	if err := memory.ImportLegacyPreferences(cfg.MemoryDir, localOwner, memory.PersonalManager(cfg.MemoryDir, localOwner)); err != nil {
		return fmt.Errorf("migrate local operator preferences: %w", err)
	}
	desktops, err := devDesktops(ctx, path)
	if err != nil {
		return err
	}
	durable, err := devDurablePartitions(ctx, cfg, desktops)
	if err != nil {
		return err
	}
	root := managedDesktopRoot(cfg.StateDir)
	for i, desktop := range desktops {
		trial := cutoverTrial{store: source, scope: desktop.Scope, desktop: desktop.Desktop, operation: desktop.Operation, directory: filepath.Join(root, desktop.Operation)}
		if err := migrateDevDesktop(ctx, &trial); err != nil {
			return fmt.Errorf("migrate desktop %s: %w", desktop.Desktop, err)
		}
		desktops[i].Operation = trial.operation
	}
	receipts := make(map[string]memory.DurableCutoverReceipt, len(durable))
	for _, partition := range durable {
		receipt, err := partition.EnsureDurable(ctx)
		if err != nil {
			return fmt.Errorf("migrate durable store %s: %w", partition.Dir(), err)
		}
		receipts[partition.Dir()] = receipt
	}
	report := struct {
		VerifiedAt time.Time                               `json:"verified_at"`
		Desktops   []devDesktop                            `json:"desktops"`
		Durable    map[string]memory.DurableCutoverReceipt `json:"durable"`
	}{time.Now().UTC(), desktops, receipts}
	key := filepath.Join(cfg.StateDir, "gmem-dev")
	if err := fsutil.WriteJSONAtomic(filepath.Join(key, "receipt.json"), report, 0600); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}

func devDesktops(ctx context.Context, path string) ([]devDesktop, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT c.tenant_id,c.owner_id,c.id,COALESCE(f.id,'')
		FROM wc_contexts c LEFT JOIN wc_fact_cutovers f ON c.tenant_id=f.tenant_id AND c.id=f.context_id AND f.phase<>'legacy'
		ORDER BY c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []devDesktop{}
	for rows.Next() {
		var entry devDesktop
		if err := rows.Scan(&entry.TenantID, &entry.OwnerID, &entry.Desktop, &entry.Operation); err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

func migrateDevDesktop(ctx context.Context, trial *cutoverTrial) error {
	if trial.operation != "" {
		receipt, err := trial.store.FactCutover(ctx, trial.scope, trial.desktop, trial.operation)
		if err != nil {
			return err
		}
		if receipt.Phase == workcontext.FactCutoverGmem {
			_, err := trial.target(ctx, receipt.MappingHash)
			return err
		}
	} else {
		trial.operation = uuid.NewString()
		trial.directory = filepath.Join(trial.directory, trial.operation)
	}
	if err := ensurePrivateDir(trial.directory); err != nil {
		return err
	}
	prepared, err := trial.prepare(ctx)
	if err != nil {
		return err
	}
	_, err = trial.commit(ctx, prepared.Plan.MappingHash)
	return err
}

func devDurablePartitions(ctx context.Context, cfg *config.Config, desktops []devDesktop) ([]*memory.Manager, error) {
	base := cfg.MemoryDir
	known := make(map[string]*memory.Manager)
	add := func(m *memory.Manager) { known[m.Dir()] = m }
	add(memory.PersonalManager(base, memory.Owner{UserID: "local-operator"}))
	for _, desktop := range desktops {
		add(memory.PersonalManager(base, memory.Owner{TenantID: desktop.TenantID, UserID: desktop.OwnerID}))
	}
	if err := devSessionPartitions(ctx, cfg, add); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}
	managers := []*memory.Manager{memory.NewLegacyManager(base)}
	for _, entry := range entries {
		if !entry.IsDir() || (!strings.HasPrefix(entry.Name(), "personal__") && !strings.HasPrefix(entry.Name(), "session__")) {
			continue
		}
		path := filepath.Join(base, entry.Name())
		records, err := hasDurableData(path)
		if err != nil {
			return nil, err
		}
		if !records {
			continue
		}
		m := known[path]
		if m == nil {
			return nil, fmt.Errorf("cannot verify the owner binding of %s", path)
		}
		managers = append(managers, m)
	}
	return managers, nil
}

func hasDurableData(path string) (bool, error) {
	if _, err := os.Stat(filepath.Join(path, ".gmem-active.json")); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	raw, err := os.ReadFile(filepath.Join(path, memory.IndexFileName))
	if errors.Is(err, os.ErrNotExist) {
		raw, err = os.ReadFile(filepath.Join(path, memory.EntrypointName))
		return len(strings.TrimSpace(string(raw))) > 0, ignoreMissing(err)
	}
	if err != nil {
		return false, err
	}
	var index struct{ Entries []json.RawMessage }
	if len(strings.TrimSpace(string(raw))) == 0 {
		return false, nil
	}
	err = json.Unmarshal(raw, &index)
	return len(index.Entries) != 0, err
}

func ignoreMissing(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func devSessionPartitions(ctx context.Context, cfg *config.Config, add func(*memory.Manager)) error {
	var loader sessionstore.ManifestLoader = sessionstore.NewJSONStore(cfg.SessionsDir)
	var ids []string
	var err error
	if cfg.Storage.SessionBackend == "sqlite" {
		path := cfg.Storage.SQLitePath
		if path == "" {
			path = filepath.Join(cfg.StateDir, "session-store.sqlite")
		}
		db, err := sessionstore.NewSQLiteStore(path)
		if err != nil {
			return err
		}
		defer db.Close()
		loader = db
		ids, err = db.List(ctx)
	} else {
		var entries []os.DirEntry
		entries, err = os.ReadDir(cfg.SessionsDir)
		err = ignoreMissing(err)
		for _, entry := range entries {
			if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
				ids = append(ids, entry.Name())
			}
		}
	}
	if err != nil {
		return err
	}
	for _, id := range ids {
		raw, exists, err := loader.LoadManifest(ctx, id)
		var saved struct {
			ID    string       `json:"session_id"`
			Node  string       `json:"owner_node_id"`
			Owner memory.Owner `json:"memory_owner"`
		}
		if err != nil {
			return err
		}
		if !exists || json.Unmarshal(raw, &saved) != nil || saved.ID != id || saved.Owner.UserID == "" {
			continue
		}
		add(memory.PersonalManager(cfg.MemoryDir, saved.Owner))
		if saved.Node != "" {
			add(memory.BoundSessionManager(cfg.MemoryDir, saved.Owner, saved.Node, id))
		}
	}
	return nil
}
