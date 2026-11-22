package remotetools

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	_ "modernc.org/sqlite"
)

const (
	workspaceLease = 15 * time.Second
	maxEntries     = 100
	sqlNowMillis   = "CAST(unixepoch('subsec') * 1000 AS INTEGER)"
)

var ErrExportUnavailable = errors.New("workspace export unavailable")

type WorkspaceExport struct {
	StateDir     string
	WorkspaceDir string
	Directory    string
	NodeID       string
}

// List opens the configured export before starting or replaying a
// read. A newly claimed read may finish after the Relay connection closes.
func (e WorkspaceExport) List(ctx context.Context, tenant, actor string, id uuid.UUID, start bool) (protocol.WorkspaceToolReceipt, error) {
	export := filepath.Clean(e.Directory)
	if !filepath.IsLocal(export) || export == "." {
		return protocol.WorkspaceToolReceipt{}, ErrExportUnavailable
	}
	root, err := openExport(e.WorkspaceDir, export)
	if err != nil {
		return protocol.WorkspaceToolReceipt{}, ErrExportUnavailable
	}
	defer root.Close()
	scopeData, _ := json.Marshal([]string{e.NodeID, tenant, actor, e.WorkspaceDir, export})
	scope := sha256.Sum256(scopeData)

	if start {
		// Check admission cancellation before allowing this bounded read to
		// survive the response connection. SQLite fences every completion.
		if err := ctx.Err(); err != nil {
			return protocol.WorkspaceToolReceipt{}, err
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), workspaceLease)
		defer cancel()
	}

	db, err := openReceipts(ctx, e.StateDir)
	if err != nil {
		return protocol.WorkspaceToolReceipt{}, err
	}
	defer db.Close()
	return workspaceReceipt(ctx, db, scope[:], id.String(), start, func() protocol.WorkspaceToolReceipt {
		return listExport(root)
	})
}

// Walk pinned directory handles and reject links at every export component.
// Comparing the open handle with Lstat also catches a concurrent replacement.
func openExport(workspace, export string) (*os.Root, error) {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Split(export, string(filepath.Separator)) {
		info, err := root.Lstat(name)
		if err != nil || !info.IsDir() {
			root.Close()
			return nil, ErrExportUnavailable
		}
		child, err := root.OpenRoot(name)
		root.Close()
		if err != nil {
			return nil, err
		}
		opened, err := child.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			child.Close()
			return nil, ErrExportUnavailable
		}
		root = child
	}
	return root, nil
}

func listExport(root *os.Root) protocol.WorkspaceToolReceipt {
	receipt := protocol.WorkspaceToolReceipt{Status: protocol.WorkspaceToolFailed}
	dir, err := root.Open(".")
	if err != nil {
		return receipt
	}
	defer dir.Close()
	entries, err := dir.ReadDir(maxEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return receipt
	}
	receipt.Status = protocol.WorkspaceToolComplete
	receipt.Truncated = len(entries) > maxEntries
	for _, entry := range entries[:min(len(entries), maxEntries)] {
		receipt.Entries = append(receipt.Entries, protocol.WorkspaceToolEntry{
			Name: entry.Name(),
			Kind: entryKind(entry.Type()),
		})
	}
	slices.SortFunc(receipt.Entries, func(a, b protocol.WorkspaceToolEntry) int { return strings.Compare(a.Name, b.Name) })
	return receipt
}

func entryKind(mode os.FileMode) string {
	switch {
	case mode.IsDir():
		return "directory"
	case mode.IsRegular():
		return "file"
	case mode&os.ModeSymlink != 0:
		return "symlink"
	default:
		return "other"
	}
}

func openReceipts(ctx context.Context, state string) (*sql.DB, error) {
	dir := filepath.Join(state, "remote-tools")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "workspace-list.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `PRAGMA busy_timeout=2000;
		CREATE TABLE IF NOT EXISTS workspace_list (
			scope BLOB NOT NULL,
			id TEXT NOT NULL,
			attempt INTEGER NOT NULL,
			lease_token TEXT NOT NULL,
			lease_until INTEGER NOT NULL,
			receipt BLOB,
			PRIMARY KEY(scope, id)
		)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func workspaceReceipt(ctx context.Context, db *sql.DB, scope []byte, id string, start bool, list func() protocol.WorkspaceToolReceipt) (protocol.WorkspaceToolReceipt, error) {
	if start {
		token := uuid.NewString()
		attempt, err := claim(ctx, db, scope, id, token, workspaceLease)
		if err != nil {
			return protocol.WorkspaceToolReceipt{}, err
		}
		if attempt > 0 {
			receipt := list()
			receipt.ID, receipt.Attempt = id, attempt
			committed, err := complete(ctx, db, scope, token, receipt)
			if err != nil || committed {
				return receipt, err
			}
		}
	}
	return readReceipt(ctx, db, scope, id)
}

func claim(ctx context.Context, db *sql.DB, scope []byte, id, token string, ttl time.Duration) (int, error) {
	var attempt int
	err := db.QueryRowContext(ctx, `INSERT INTO workspace_list(scope, id, attempt, lease_token, lease_until)
		VALUES (?, ?, 1, ?, `+sqlNowMillis+` + ?)
		ON CONFLICT(scope, id) DO UPDATE SET
			attempt=attempt+1, lease_token=excluded.lease_token, lease_until=excluded.lease_until
		WHERE receipt IS NULL AND lease_until <= `+sqlNowMillis+`
		RETURNING attempt`, scope, id, token, ttl.Milliseconds()).Scan(&attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return attempt, err
}

func complete(ctx context.Context, db *sql.DB, scope []byte, token string, receipt protocol.WorkspaceToolReceipt) (bool, error) {
	body, err := json.Marshal(receipt)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `UPDATE workspace_list SET receipt=?
		WHERE scope=? AND id=? AND lease_token=? AND receipt IS NULL AND lease_until > `+sqlNowMillis, body, scope, receipt.ID, token)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

func readReceipt(ctx context.Context, db *sql.DB, scope []byte, id string) (protocol.WorkspaceToolReceipt, error) {
	receipt := protocol.WorkspaceToolReceipt{ID: id, Status: protocol.WorkspaceToolMissing}
	var body []byte
	var expired bool
	err := db.QueryRowContext(ctx, `SELECT attempt, lease_until <= `+sqlNowMillis+`, receipt
		FROM workspace_list WHERE scope=? AND id=?`, scope, id).Scan(&receipt.Attempt, &expired, &body)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return receipt, nil
	case err != nil:
		return receipt, err
	case body != nil:
		if err := json.Unmarshal(body, &receipt); err != nil {
			return receipt, fmt.Errorf("decode workspace receipt: %w", err)
		}
	case expired:
		receipt.Status = protocol.WorkspaceToolExpired
	default:
		receipt.Status = protocol.WorkspaceToolRunning
	}
	return receipt, nil
}
