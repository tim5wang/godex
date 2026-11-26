package memorytarget

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"time"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

type DesktopSnapshot struct {
	Context workcontext.Context `json:"context"`
	Facts   []workcontext.Fact  `json:"facts"`
}

func digest(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

func (t Authority) DatabasePath(mapping string) string {
	return filepath.Join(t.directory, "import", mapping, t.Key()+".sqlite")
}

func memoryID(partition, sourceID string) string {
	return "godex:" + digest([]byte(partition+":"+sourceID))
}

func (t Authority) Key() string {
	raw, _ := json.Marshal([5]string{t.operation, "desktop", t.scope.TenantID, t.scope.OwnerID, t.desktop})
	return digest(raw)
}

func expirySecond(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	expires := at.Unix()
	if at.Nanosecond() != 0 {
		expires++
	}
	return expires
}
