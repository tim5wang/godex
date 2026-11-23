//go:build !gmem_probe

package backend

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

func openWorkContextStore(path string) (*workcontext.Store, error) {
	_, managed := os.Stat(filepath.Join(filepath.Dir(path), "gmem-dev", "enabled"))
	if os.Getenv("GODEX_GMEM_FACT_CUTOVER") != "" || os.Getenv("GODEX_DEV_GMEM") == "1" || managed == nil {
		return nil, errors.New("gmem desktop fact trial requires a gmem_probe build")
	}
	if !os.IsNotExist(managed) {
		return nil, managed
	}
	return workcontext.Open(path)
}
