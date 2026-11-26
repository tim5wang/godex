// Package workspacepath validates caller-supplied names inside a workspace.
package workspacepath

import (
	"path/filepath"
	"strings"
)

// ValidFileRef accepts one relative file name and rejects empty names,
// traversal, absolute paths and separators. Transcript archive refs are read
// directly from a configured directory, so every caller must pass this gate
// before joining the ref to a host path.
func ValidFileRef(ref string) bool {
	return ref != "" &&
		ref != "." &&
		ref != ".." &&
		filepath.Base(ref) == ref &&
		!filepath.IsAbs(ref) &&
		!strings.ContainsAny(ref, `/\`)
}
