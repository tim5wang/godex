package gmemruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/memorytarget"
)

func ensurePrivateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("runtime memory directory must be private and must not be a symlink")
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
