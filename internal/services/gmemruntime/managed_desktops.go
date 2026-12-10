package gmemruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/memorytarget"
)

// ensurePrivateDir guarantees dir exists, is a real directory (not a symlink or
// file), and is readable only by its owner.
//
// A directory that exists but is too permissive is REPAIRED rather than rejected.
// The directory is one we create ourselves, and 0700 is strictly tighter than any
// mode that reaches this branch, so tightening cannot widen access or lose data.
// Without the repair, whoever created the directory first decided whether the
// desktop would ever open: godex-memory-migrate acquires a lock below gmem-dev and
// the generic write helpers used to mkdir 0755, which left every request failing
// for the lifetime of the process with a message that named neither the path nor
// the mode actually found.
func ensurePrivateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	// Lstat, not Stat: a symlinked component must be rejected, never followed.
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("runtime memory path %q must be a directory, but it is a symlink or file", dir)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("runtime memory directory %q must be private (found mode %04o); chmod to 0700 failed: %w", dir, perm, err)
		}
	}
	return nil
}

func managedDesktopRoot(stateDir string) string {
	return filepath.Join(stateDir, "gmem-dev", "desktops")
}

func OpenManagedDesktopFacts(path string) (*workcontext.Store, error) {
	root := managedDesktopRoot(filepath.Dir(path))
	if err := ensurePrivateDir(filepath.Dir(root)); err != nil {
		return nil, err
	}
	if err := ensurePrivateDir(root); err != nil {
		return nil, err
	}
	return workcontext.OpenWithManagedFacts(path, &workcontext.ManagedFactAuthorities{
		Resolve: func(scope workcontext.Scope, id, operation string) workcontext.FactAuthority {
			parsed, err := uuid.Parse(operation)
			if err != nil || parsed == uuid.Nil || parsed.String() != operation {
				return nil
			}
			return memorytarget.New(scope, id, operation, filepath.Join(root, operation))
		},
		Initialize: func(ctx context.Context, scope workcontext.Scope, id string, receipt workcontext.FactCutover) (string, error) {
			return memorytarget.InitializeProjection(ctx, filepath.Join(root, receipt.ID), receipt.ID, scope, id, receipt)
		},
	})
}
