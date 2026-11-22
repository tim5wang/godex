//go:build !gmem_probe

package backend

import (
	"errors"
	"os"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

func openWorkContextStore(path string) (*workcontext.Store, error) {
	if os.Getenv("GODEX_GMEM_FACT_CUTOVER") != "" {
		return nil, errors.New("gmem desktop fact trial requires a gmem_probe build")
	}
	return workcontext.Open(path)
}
