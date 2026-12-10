package memorytarget

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/tim5wang/gmem/sqlite"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

const receiptEpisodeID = "godex-g02-import"

// InitializeProjection provisions an empty gmem target for a desktop and
// returns the mapping hash persisted with the cutover receipt.
func InitializeProjection(ctx context.Context, directory string, workspace string, scope workcontext.Scope, desktop string, receipt workcontext.FactCutover) (string, error) {
	if err := ensurePrivate(directory); err != nil {
		return "", err
	}
	root := filepath.Join(directory, "source")
	if err := ensurePrivate(root); err != nil {
		return "", err
	}
	key := PartitionKey(workspace, PartitionSpec{Kind: "desktop", TenantID: scope.TenantID, OwnerID: scope.OwnerID, ID: desktop})
	snapshot := struct {
		Context workcontext.Context `json:"context"`
		Facts   []workcontext.Fact  `json:"facts"`
	}{Context: workcontext.Context{ID: desktop}, Facts: []workcontext.Fact{}}
	raw, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return "", err
	}
	manifest := struct {
		WorkspaceID string          `json:"workspace_id"`
		FrozenAt    time.Time       `json:"frozen_at"`
		Partitions  []PartitionSpec `json:"partitions"`
	}{workspace, receipt.FrozenAt, []PartitionSpec{{
		Kind: "desktop", TenantID: scope.TenantID, OwnerID: scope.OwnerID, ID: desktop, FactsFile: "facts.json",
	}}}
	manifestRaw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", err
	}
	if err := publish(root, "facts.json", raw); err != nil {
		return "", err
	}
	if err := publish(root, "manifest.json", manifestRaw); err != nil {
		return "", err
	}
	mapping := digest(mustJSON(struct {
		WorkspaceID string          `json:"workspace_id"`
		FrozenAt    time.Time       `json:"frozen_at"`
		Partitions  []PartitionSpec `json:"partitions"`
	}{workspace, receipt.FrozenAt, manifest.Partitions}))
	importDir := filepath.Join(directory, "import", mapping)
	if err := ensurePrivate(filepath.Join(directory, "import")); err != nil {
		return "", err
	}
	if err := ensurePrivate(importDir); err != nil {
		return "", err
	}
	path := filepath.Join(importDir, key+".sqlite")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err == nil {
		if err := file.Close(); err != nil {
			return "", err
		}
	}
	db, err := sqlite.Open(ctx, sqlite.Config{Path: (&url.URL{Path: path}).EscapedPath()})
	if err != nil {
		return "", err
	}
	ports := db.Ports()
	err = errors.Join(ports.Store.Tx(ctx, func(txCtx context.Context, tx store.Store) error {
		proof := mapping + ":" + key
		return tx.PutEpisode(txCtx, store.Episode{
			ID: receiptEpisodeID, Namespace: "godex:" + key, Scope: store.ScopeProject,
			Role: "migration", At: receipt.FrozenAt.Unix(),
			Content: proof, ContentHash: digest([]byte(proof)),
		})
	}), db.Close())
	if err != nil {
		return "", err
	}
	return mapping, nil
}

// ensurePrivate creates dir private to its owner, and repairs the mode of one
// that already exists but is too permissive. See gmemruntime.ensurePrivateDir for
// why the repair is safe: 0700 is strictly tighter than any mode that reaches that
// branch, and the directory is ours to create.
func ensurePrivate(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	// Lstat, not Stat: a symlinked component must be rejected, never followed.
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("memory target path %q must be a directory, but it is a symlink or file", dir)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("memory target directory %q must be private (found mode %04o); chmod to 0700 failed: %w", dir, perm, err)
		}
	}
	return nil
}

func publish(dir, name string, raw []byte) error {
	path := filepath.Join(dir, name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(raw)
	return errors.Join(writeErr, file.Close())
}

func mustJSON(value any) []byte {
	raw, _ := json.Marshal(value)
	return raw
}

type PartitionSpec struct {
	Kind      string `json:"kind"`
	TenantID  string `json:"tenant_id,omitempty"`
	OwnerID   string `json:"owner_id,omitempty"`
	ID        string `json:"id,omitempty"`
	FactsFile string `json:"facts_file,omitempty"`
}

func PartitionKey(workspace string, spec PartitionSpec) string {
	return digest(mustJSON([5]string{workspace, spec.Kind, spec.TenantID, spec.OwnerID, spec.ID}))
}
