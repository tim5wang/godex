package memorymigration

import (
	"context"
	"path/filepath"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/memorytarget"
)

func managedDesktopRoot(stateDir string) string {
	return filepath.Join(stateDir, "gmem-dev", "desktops")
}

func managedTrial(root string, scope workcontext.Scope, id, operation string) cutoverTrial {
	return cutoverTrial{scope: scope, desktop: id, operation: operation, directory: filepath.Join(root, operation)}
}

// OpenManagedDesktopFacts remains for offline compatibility tests only.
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
			trial := managedTrial(root, scope, id, receipt.ID)
			if err := ensurePrivateDir(trial.directory); err != nil {
				return "", err
			}
			prepared, err := trial.prepareProjection(ctx, receipt, []workcontext.Fact{})
			if err != nil {
				return "", err
			}
			return prepared.Plan.MappingHash, nil
		},
	})
}
