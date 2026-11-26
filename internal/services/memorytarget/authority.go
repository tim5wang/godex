package memorytarget

import (
	"context"
	"os"
	"path/filepath"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

// Authority is the gmem-backed implementation of work-context FactAuthority.
// Runtime code reaches it without importing offline migration planning.
type Authority struct {
	scope     workcontext.Scope
	desktop   string
	operation string
	directory string
}

func New(scope workcontext.Scope, desktop, operation, directory string) Authority {
	return Authority{scope: scope, desktop: desktop, operation: operation, directory: directory}
}

func Open(ctx context.Context, path string) (*workcontext.Store, error) {
	dir := filepath.Dir(path)
	store, err := workcontext.Open(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		store.Close()
		return nil, err
	}
	return store, nil
}
