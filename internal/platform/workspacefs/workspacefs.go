package workspacefs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ---------------------------------------------------------------------------
// Interface
// ---------------------------------------------------------------------------

// FS is a narrow file boundary rooted at one workspace.  Implementations may
// be backed by the local OS (osFS) or a remote filesystem (e.g. afero over
// SFTP — see afero_fs.go).
type FS interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm os.FileMode) error
	ReadDir(name string) ([]fs.DirEntry, error)
	Stat(name string) (os.FileInfo, error)
	Open(name string) (io.ReadSeekCloser, error)
	Abs(name string) (string, error)
	Close() error
	Dir() string

	// Extended operations for file management (Phase 5).
	RemoveAll(name string) error
	MkdirAll(name string, perm os.FileMode) error
	Rename(oldname, newname string) error
}

// Backend selects which FS implementation New creates.
type Backend int

const (
	BackendOS    Backend = iota // local OS filesystem (the default)
	BackendAfero                // afero-backed (local or SFTP)
)

// Config controls FS creation.
type Config struct {
	Backend      Backend
	WorkspaceDir string
	Allowlist    []string
	// AferoFs is only consulted when Backend == BackendAfero.  Pass an
	// afero.Fs that is already rooted at the desired workspace (e.g.
	// afero.NewOsFs() or sftpfs.New() wrapped with BasePathFs).
	AferoFs interface{ Name() string } // afero.Fs interface — we avoid a hard import so callers import afero themselves.
}

// ---------------------------------------------------------------------------
// Constructors
// ---------------------------------------------------------------------------

// New opens a local (osFS) workspace with the given allowlist.  This is the
// backward-compatible convenience function.
func New(workspace string, allowlist ...string) (FS, error) {
	return newOSFS(workspace, allowlist)
}

// NewWithConfig opens a workspace FS using the requested backend.
func NewWithConfig(cfg Config) (FS, error) {
	switch cfg.Backend {
	case BackendAfero:
		return newAferoFS(cfg)
	default:
		return newOSFS(cfg.WorkspaceDir, cfg.Allowlist)
	}
}

// ---------------------------------------------------------------------------
// Shared helpers
// ---------------------------------------------------------------------------

// errAllowedExternal is a sentinel returned by path resolution when the path
// is outside the workspace root but inside one of the configured allowlisted
// directories (e.g. ~/.godex/memory).  Read-only operations (ReadFile, Stat,
// ReadDir) fall back to os.* for these paths; write operations reject them.
var errAllowedExternal = errors.New("path is allowed external")

// DefaultReadAllowlist is a set of absolute directory prefixes that are
// automatically added to every FS's allowlist.  Callers should set it once at
// startup (e.g. to include ~/.godex/memory, ~/.godex/state, ~/.godex/skills,
// ~/.godex/tmp) so that read-only file tools can access godex's own state
// directories even when they sit outside the workspace tree.
var DefaultReadAllowlist []string

func mergeAllowlists(perCall []string) ([]string, error) {
	allow := make([]string, 0, len(DefaultReadAllowlist)+len(perCall))
	for _, a := range DefaultReadAllowlist {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if !filepath.IsAbs(a) {
			var err error
			a, err = filepath.Abs(a)
			if err != nil {
				return nil, fmt.Errorf("workspacefs: default allowlist path %q: %w", a, err)
			}
		}
		allow = append(allow, filepath.Clean(a))
	}
	for _, a := range perCall {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if !filepath.IsAbs(a) {
			var err error
			a, err = filepath.Abs(a)
			if err != nil {
				return nil, fmt.Errorf("workspacefs: resolve allowlist path %q: %w", a, err)
			}
		}
		allow = append(allow, filepath.Clean(a))
	}
	return allow, nil
}

func isInAllowlist(absPath string, allowlist []string) bool {
	for _, prefix := range allowlist {
		if absPath == prefix || strings.HasPrefix(absPath, prefix+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func inside(root, target string) (bool, error) {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil {
		return false, err
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel), nil
}

// ErrEscape marks an error caused by a path that leaves the workspace. It is
// exported so upper layers can map it to 403 without parsing error text, the
// way they previously had to.
var ErrEscape = errors.New("path escapes workspace")

// escapePathError is the concrete error returned for a path leaving the
// workspace. It reproduces the historical message verbatim — callers still
// match on "escapes workspace", and users see the same wording as before —
// while remaining checkable with errors.Is(err, ErrEscape). Wrapping the
// sentinel with %w instead would append its own text and print the phrase twice.
type escapePathError struct{ name string }

func (e *escapePathError) Error() string {
	return fmt.Sprintf("path escapes workspace (outside workspace): %s", e.name)
}

// Is reports escapePathError as ErrEscape so upper layers can map it to 403
// without inspecting message text.
func (e *escapePathError) Is(target error) bool { return target == ErrEscape }

// escapeError builds an ErrEscape for the given path.
func escapeError(name string) error {
	return &escapePathError{name: name}
}

// escapeErrText is the message of the os package's unexported errPathEscapes
// sentinel (GOROOT/src/os/file.go). os does not export it, so it can only be
// recognised by text.
const escapeErrText = "path escapes from parent"

// isEscapeErr reports whether err is os.Root rejecting a path that leaves the
// root (via "..", an absolute path, or a symlink pointing outside).
//
// The match is deliberately restricted to the INNER error of the *fs.PathError.
// That inner error is built by the os package and never interpolates the
// caller's file name, so a file merely NAMED "escape.txt" cannot trigger it.
func isEscapeErr(err error) bool {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) && pathErr.Err != nil {
		return strings.Contains(pathErr.Err.Error(), escapeErrText)
	}
	return false
}

// wrapEscape classifies an error returned by an os.Root operation.
//
// It must NOT inspect the whole error text. os.Root embeds the caller's file
// name in the PathError message, so the previous full-text match turned every
// ENOENT for a file named "escape.txt" / "outside.md" into a bogus path-escape
// error (reported to the user as 403 instead of 404), and swallowed genuine
// EINVAL errors through the "invalid argument" clause as well.
//
// Now only a real escape is rewritten, and everything else is returned
// untouched so errors.Is(err, fs.ErrNotExist) / fs.ErrPermission still work.
func wrapEscape(name string, err error) error {
	if err == nil {
		return nil
	}
	if isEscapeErr(err) {
		return escapeError(name)
	}
	return err
}
