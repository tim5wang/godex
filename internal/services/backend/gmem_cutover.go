//go:build gmem_probe

package backend

import (
	"os"
	"path/filepath"

	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/memorymigration"
)

func openWorkContextStore(path string) (*workcontext.Store, error) {
	if config := os.Getenv("GODEX_GMEM_FACT_CUTOVER"); config != "" {
		return memorymigration.OpenDesktopFactTrial(path, config)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "gmem-dev", "enabled")); err == nil || os.Getenv("GODEX_DEV_GMEM") == "1" {
		return memorymigration.OpenManagedDesktopFacts(path)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return workcontext.Open(path)
}
