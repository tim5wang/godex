//go:build gmem_probe

package backend

import (
	"os"

	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/memorymigration"
)

func openWorkContextStore(path string) (*workcontext.Store, error) {
	if config := os.Getenv("GODEX_GMEM_FACT_CUTOVER"); config != "" {
		return memorymigration.OpenDesktopFactTrial(path, config)
	}
	return workcontext.Open(path)
}
