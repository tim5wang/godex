package httpapi

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/platform/workspacefs"
	"github.com/tim5wang/godex/internal/services/relay"
)

// Upload bounds. workspacefs.FS has no streaming write API (WriteFile takes a
// []byte), so the whole part is buffered before it is written; these constants
// are what keep a single request from exhausting the agent's heap.
const (
	// maxUploadFileBytes caps one uploaded file.
	maxUploadFileBytes int64 = 32 << 20 // 32 MiB
	// maxUploadRequestBytes caps the entire multipart body: the file plus the
	// boundary/framing/field overhead. Kept above the file cap so a file that is
	// exactly at the limit still parses.
	maxUploadRequestBytes = maxUploadFileBytes + (1 << 20)
	// uploadFormField is the FormData field name the Web UI sends; see
	// ui/web/src/features/files/FilesPanel.tsx (form.append("file", file)).
	uploadFormField = "file"
)

func registerFileRoutes(mux *http.ServeMux, protected func(http.Handler) http.Handler, manager *config.Manager, completion fileCompletionProvider) {
	mux.Handle("GET /files/list", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fsys, err := resolveFileRoot(r, manager)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		defer fsys.Close()
		dir := r.URL.Query().Get("dir")
		if dir == "" {
			dir = "."
		}
		items, err := fsys.ReadDir(dir)
		if err != nil {
			writeFileError(w, err)
			return
		}
		// Per-entry stat (item.Info()) is deliberately avoided here: the tree
		// UI only consumes name/isDir, and a stat() per entry is the dominant
		// cost on large directories (and each stat is a remote round-trip on
		// SSH/SFTP-backed workspaces), which made folder expansion feel stuck.
		type fileEntry struct {
			Name  string `json:"name"`
			IsDir bool   `json:"isDir"`
		}
		result := make([]fileEntry, 0, len(items))
		for _, item := range items {
			result = append(result, fileEntry{
				Name:  item.Name(),
				IsDir: item.IsDir(),
			})
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"items": result})
	})))

	mux.Handle("GET /files/read", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fsys, err := resolveFileRoot(r, manager)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		defer fsys.Close()
		path := r.URL.Query().Get("path")
		if path == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("path is required"))
			return
		}
		data, err := fsys.ReadFile(path)
		if err != nil {
			writeFileError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"path":    path,
			"content": string(data),
			"size":    len(data),
		})
	})))

	// GET /files/download?path=<rel>&root=<workspace>
	//
	// The streaming counterpart to /files/read: /files/read buffers the WHOLE file
	// into memory and returns it as JSON, which is why it cannot serve a large
	// file. This route never holds more than downloadChunkBytes at once, so a
	// multi-GB workspace file transfers with a flat heap.
	//
	// Reached from the Web UI in BOTH modes through the same URL shape: locally it
	// is this handler, and in relay mode the center forwards
	// /control/nodes/{id}/proxy/files/download here (relay.FileDownloadPath is the
	// shared constant the proxy's timeout exemption is keyed on).
	mux.Handle("GET "+relay.FileDownloadPath, protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fsys, err := resolveFileRoot(r, manager)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		defer fsys.Close()
		path := r.URL.Query().Get("path")
		if path == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("path is required"))
			return
		}
		// Stat BEFORE opening so the three failure classes stay distinguishable:
		// a directory, a missing file and a permission denial are different
		// problems with different fixes, and the Web UI branches on the status.
		info, err := fsys.Stat(path)
		if err != nil {
			writeFileError(w, err)
			return
		}
		if info.IsDir() {
			writeError(w, http.StatusBadRequest, fmt.Errorf("%s is a directory; only files can be downloaded", path))
			return
		}
		file, err := fsys.Open(path)
		if err != nil {
			writeFileError(w, err)
			return
		}
		defer file.Close()

		name := downloadFileName(path)
		// mime.FormatMediaType emits RFC 5987 `filename*=utf-8''...` when the name
		// has non-ASCII bytes, so a Chinese filename survives instead of being
		// mangled or dropped by the browser.
		if disposition := mime.FormatMediaType("attachment", map[string]string{"filename": name}); disposition != "" {
			w.Header().Set("Content-Disposition", disposition)
		}
		if contentType := mime.TypeByExtension(filepath.Ext(name)); contentType != "" {
			w.Header().Set("Content-Type", contentType)
		} // else ServeContent sniffs the first 512 bytes; an empty type is not a guess.
		w.Header().Set("X-Content-Type-Options", "nosniff")

		// ServeContent is what makes Range / If-Range / HEAD / Content-Range work,
		// so resume is a property of this handler rather than a second code path.
		// Everything else here exists to feed it a writer that releases each chunk
		// instead of accumulating the file.
		stream := &chunkFlushWriter{ResponseWriter: w, buf: make([]byte, 0, downloadChunkBytes)}
		defer func() { _ = stream.Flush() }()
		http.ServeContent(stream, r, name, info.ModTime(), file)
	})))

	mux.Handle("GET /files/stat", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fsys, err := resolveFileRoot(r, manager)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		defer fsys.Close()
		path := r.URL.Query().Get("path")
		if path == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("path is required"))
			return
		}
		// One stat for ONE path, on demand. This is the deliberate counterpart to
		// /files/list: the tree's hover tooltip needs size/mtime, but paying that
		// cost per entry is what made folder expansion feel stuck on large and
		// SSH/SFTP-backed workspaces, so the metadata is fetched only for the row
		// the user actually hovers.
		info, err := fsys.Stat(path)
		if err != nil {
			writeFileError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"path":  path,
			"isDir": info.IsDir(),
			"size":  info.Size(),
			// RFC3339 UTC: the browser renders it in the user's own timezone, and a
			// fixed zone keeps the payload unambiguous regardless of server locale.
			"modified": info.ModTime().UTC().Format(time.RFC3339),
		})
	})))

	mux.Handle("PUT /files/write", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Root    string `json:"root"`
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if req.Path == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("path is required"))
			return
		}
		fsys, err := resolveFileRootFromParam(r, manager, req.Root)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		defer fsys.Close()
		data := []byte(req.Content)
		if err := fsys.WriteFile(req.Path, data, 0644); err != nil {
			writeFileError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"path": req.Path,
			"size": len(data),
		})
	})))

	mux.Handle("DELETE /files", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fsys, err := resolveFileRoot(r, manager)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		defer fsys.Close()
		path := r.URL.Query().Get("path")
		if path == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("path is required"))
			return
		}
		if err := fsys.RemoveAll(path); err != nil {
			writeFileError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})))

	mux.Handle("POST /files/mkdir", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Root string `json:"root"`
			Path string `json:"path"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if req.Path == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("path is required"))
			return
		}
		fsys, err := resolveFileRootFromParam(r, manager, req.Root)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		defer fsys.Close()
		if err := fsys.MkdirAll(req.Path, 0755); err != nil {
			writeFileError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"path": req.Path})
	})))

	mux.Handle("POST /files/rename", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Root string `json:"root"`
			From string `json:"from"`
			To   string `json:"to"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if req.From == "" || req.To == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("from and to are required"))
			return
		}
		fsys, err := resolveFileRootFromParam(r, manager, req.Root)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		defer fsys.Close()
		if err := fsys.Rename(req.From, req.To); err != nil {
			writeFileError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"from": req.From, "to": req.To})
	})))

	// POST /files/upload?path=<dest dir>&root=<workspace>&token=<web token>
	//
	// multipart/form-data with the file in the "file" field. The Web UI builds
	// this URL with apiUrl(), so in relay mode the same handler is reached through
	// /api/control/nodes/{id}/proxy/files/upload and writes into the TARGET node's
	// workspace (the node strips the proxy prefix, then the center bridge
	// forwards the raw body with its Content-Type boundary intact).
	mux.Handle("POST /files/upload", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Validate the destination directory BEFORE touching the body: a rejected
		// path should not cost a 32 MiB read.
		dir, err := normalizeUploadDir(r.URL.Query().Get("path"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxUploadRequestBytes)
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			if isRequestTooLarge(err) {
				writeError(w, http.StatusRequestEntityTooLarge, fmt.Errorf("upload exceeds the %d byte limit", maxUploadFileBytes))
				return
			}
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		file, header, err := r.FormFile(uploadFormField)
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("multipart field %q is required: %w", uploadFormField, err))
			return
		}
		defer file.Close()
		// The client-supplied filename is only a leaf name; anything that could
		// address another directory is rejected instead of being rewritten, so the
		// caller learns the name was refused rather than silently getting a
		// different file.
		name, err := normalizeUploadName(header.Filename)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		target := name
		if dir != "." {
			target = dir + "/" + name
		}
		if header.Size > maxUploadFileBytes {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Errorf("upload exceeds the %d byte limit", maxUploadFileBytes))
			return
		}
		fsys, err := resolveFileRoot(r, manager)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		defer fsys.Close()
		// Never overwrite a user file. workspacefs.FS exposes no O_EXCL write, so
		// the check-then-write window is inherent; it is narrow (this surface is
		// operator-gated) and the alternative — silently truncating — loses data.
		exists, err := uploadTargetExists(fsys, dir, name)
		if err != nil {
			writeFileError(w, err)
			return
		}
		if exists {
			writeError(w, http.StatusConflict, fmt.Errorf("%s already exists", target))
			return
		}
		data, err := readUploadLimited(file, maxUploadFileBytes)
		if err != nil {
			if errors.Is(err, errUploadTooLarge) {
				writeError(w, http.StatusRequestEntityTooLarge, fmt.Errorf("upload exceeds the %d byte limit", maxUploadFileBytes))
				return
			}
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if err := fsys.WriteFile(target, data, 0644); err != nil {
			writeFileError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"path": target,
			"name": name,
			"size": len(data),
		})
	})))

	// GET /files/search?q=...&mode=name|content&root=...
	mux.Handle("GET /files/search", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fsys, err := resolveFileRoot(r, manager)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		defer fsys.Close()
		query := strings.TrimSpace(r.URL.Query().Get("q"))
		mode := strings.TrimSpace(r.URL.Query().Get("mode"))
		if query == "" {
			writeJSON(w, http.StatusOK, map[string]interface{}{"items": []interface{}{}})
			return
		}
		if mode == "" {
			mode = "name"
		}
		results, err := searchFiles(fsys, query, mode)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"items": results})
	})))

	// Editor completion. Registered HERE so it inherits the same gate as every other
	// files route: a surface added later must not land on a weaker one by accident.
	// The provider is passed through unchanged (nil disables the route, which is what
	// an embedder without language servers wants).
	registerFileCompletionRoute(mux, protected, manager, completion)
}

func resolveFileRoot(r *http.Request, manager *config.Manager) (workspacefs.FS, error) {
	root := r.URL.Query().Get("root")
	return resolveFileRootFromParam(r, manager, root)
}

// uploadTargetExists reports whether something already occupies dir/name.
//
// Implemented with a parent-directory listing rather than Stat(name). Both are
// correct now that workspacefs classifies escapes on the inner os.Root error
// instead of the whole message text, but the listing keeps this check immune to
// any future change in how a per-path error is worded, and it costs one readdir
// regardless of how the filesystem backend reports a missing entry. A missing
// directory is not an error here: WriteFile creates it.
func uploadTargetExists(fsys workspacefs.FS, dir, name string) (bool, error) {
	entries, err := fsys.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, fs.ErrNotExist) {
			// The destination directory does not exist yet; WriteFile creates it.
			return false, nil
		}
		return false, err
	}
	for _, entry := range entries {
		if entry.Name() == name {
			return true, nil
		}
	}
	return false, nil
}

// errUploadTooLarge reports a part that grew past the per-file cap while it was
// being read, i.e. a file whose declared size lied (a chunked upload).
var errUploadTooLarge = errors.New("upload too large")

// isRequestTooLarge reports whether a multipart parse error means the body hit
// http.MaxBytesReader's limit, as opposed to malformed framing.
func isRequestTooLarge(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}

// normalizeUploadDir turns the ?path= destination directory into a
// slash-separated workspace-relative path. "" and "." both mean the workspace
// root. Absolute paths, drive letters and any `..` segment are REJECTED rather
// than cleaned: the whole point of the check is that a caller cannot address
// anything outside the workspace, and silently rewriting "../x" to "x" would
// hide a bad request behind a successful write somewhere else.
func normalizeUploadDir(dir string) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" || dir == "." {
		return ".", nil
	}
	// Accept a leading "./" the tree sends for the workspace root.
	dir = strings.TrimPrefix(dir, "./")
	dir = strings.TrimSuffix(dir, "/")
	return checkUploadRelPath(dir, "path")
}

// normalizeUploadName validates the client-supplied filename. Only a leaf name
// is accepted: a browser normally sends just the base name, so a value carrying
// a separator is either a hand-written request or a path-traversal attempt, and
// both are refused.
func normalizeUploadName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("uploaded file has no name")
	}
	if strings.ContainsAny(name, "/\\") {
		return "", fmt.Errorf("filename must not contain a path separator: %s", name)
	}
	if _, err := checkUploadRelPath(name, "filename"); err != nil {
		return "", err
	}
	return name, nil
}

// checkUploadRelPath rejects the forms that could escape the workspace or name
// a non-entry. It is deliberately stricter than filepath.Clean: an empty
// segment ("a//b") is rejected instead of collapsed, because collapsing hides
// exactly the malformed input this exists to catch.
func checkUploadRelPath(rel, field string) (string, error) {
	if rel == "" || rel == "." {
		return "", fmt.Errorf("%s is empty", field)
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		return "", fmt.Errorf("%s must be a workspace-relative path: %s", field, rel)
	}
	// Windows drive letters and UNC prefixes have no meaning on the workspace
	// FS, but accepting them would make the check platform-dependent.
	if len(rel) >= 2 && rel[1] == ':' {
		return "", fmt.Errorf("%s must be a workspace-relative path: %s", field, rel)
	}
	for _, segment := range strings.Split(rel, "/") {
		if segment == "" {
			return "", fmt.Errorf("%s contains an empty path segment: %s", field, rel)
		}
		if segment == "." || segment == ".." {
			return "", fmt.Errorf("%s must not contain %q segments: %s", field, segment, rel)
		}
	}
	return rel, nil
}

// readUploadLimited buffers the part, refusing to grow past limit. The extra
// byte read is what distinguishes "exactly at the limit" from "over it".
func readUploadLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errUploadTooLarge
	}
	return data, nil
}

func resolveFileRootFromParam(r *http.Request, manager *config.Manager, root string) (workspacefs.FS, error) {
	cfg := manager.Current()
	exec := cfg.Tools.Execution
	mode := strings.ToLower(strings.TrimSpace(exec.Mode))

	// SSH mode: create SFTP-backed FS
	if mode == "ssh" && strings.TrimSpace(exec.SSHTarget) != "" {
		workspace := strings.TrimSpace(exec.SSHWorkspace)
		if workspace == "" {
			workspace = "/tmp/godex-workspace"
		}
		return workspacefs.NewSSHFS(workspacefs.SSHConfig{
			Target:     exec.SSHTarget,
			Workspace:  workspace,
			SSHOptions: exec.SSHOptions,
		})
	}

	// Local/Docker mode: local OS filesystem
	if strings.TrimSpace(root) == "" {
		root = cfg.WorkspaceDir
	}
	return workspacefs.New(root)
}

// downloadChunkBytes is how much of a file is buffered before one flush turns it
// into a stream chunk.
//
// It is the whole point of this route on the relay path: streamWriter.Write only
// fills a buffer, and only Flush() converts that buffer into a FrameStream. A
// handler that never flushes therefore ships the entire file inside ONE frame at
// Close() — which is what made a large download exhaust the node's heap.
//
// 256 KiB, not larger: each chunk becomes ONE relay frame (base64'd inside JSON)
// and the hub bounds a frame write with a 5 s deadline (hubConn.write), so an
// over-sized chunk would time out the link on a slow uplink before it helped.
// The buffer is allocated once per request and reused, so heap use is one chunk
// regardless of file size.
const downloadChunkBytes = 256 << 10

// chunkFlushWriter writes through to the underlying ResponseWriter in bounded
// pieces, flushing after each one.
type chunkFlushWriter struct {
	http.ResponseWriter
	buf []byte
}

func (c *chunkFlushWriter) Write(p []byte) (int, error) {
	c.buf = append(c.buf, p...)
	if len(c.buf) >= downloadChunkBytes {
		if err := c.Flush(); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Flush releases whatever is buffered and pushes it to the client immediately.
// Safe to call on an empty buffer and safe to call twice (the deferred flush after
// ServeContent returns is a no-op when the last chunk was already sent).
func (c *chunkFlushWriter) Flush() error {
	if len(c.buf) == 0 {
		return nil
	}
	if _, err := c.ResponseWriter.Write(c.buf); err != nil {
		return err
	}
	c.buf = c.buf[:0]
	if flusher, ok := c.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
	return nil
}

// downloadFileName is the leaf of a workspace-relative path.
//
// Backslashes are treated as separators too: the path may have come from a client
// that normalized it differently, and a name containing one would otherwise reach
// Content-Disposition intact.
func downloadFileName(path string) string {
	trimmed := strings.TrimRight(path, "/\\")
	leaf := trimmed
	if idx := strings.LastIndexAny(trimmed, "/\\"); idx >= 0 {
		leaf = trimmed[idx+1:]
	}
	if leaf == "" || leaf == "." {
		// Non-empty on purpose: an empty filename makes FormatMediaType return ""
		// and the browser then falls back to the URL's own last segment.
		return "download"
	}
	return leaf
}

func writeFileError(w http.ResponseWriter, err error) {
	if os.IsNotExist(err) || errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	if os.IsPermission(err) || errors.Is(err, fs.ErrPermission) {
		writeError(w, http.StatusForbidden, err)
		return
	}
	// Escape is an explicit sentinel now, so a file NAMED "escape.txt" cannot be
	// mistaken for a traversal attempt. The text fallback stays for the SFTP /
	// afero backend, whose error strings are produced elsewhere; it is checked
	// after the sentinel so the osFS path never depends on message text.
	if errors.Is(err, workspacefs.ErrEscape) {
		writeError(w, http.StatusForbidden, err)
		return
	}
	text := strings.ToLower(err.Error())
	if strings.Contains(text, "escapes workspace") {
		writeError(w, http.StatusForbidden, err)
		return
	}
	writeError(w, http.StatusInternalServerError, err)
}

type fileSearchResult struct {
	Path  string `json:"path"`
	IsDir bool   `json:"isDir"`
	Size  int64  `json:"size"`
}

var skipDirs = map[string]bool{
	".git": true, "node_modules": true, ".godex": true,
	"__pycache__": true, ".venv": true, "vendor": true,
}

func searchFiles(fsys workspacefs.FS, query, mode string) ([]fileSearchResult, error) {
	queryLower := strings.ToLower(query)
	var results []fileSearchResult
	const maxResults = 200

	// walkDir recursively traverses the workspace via the FS interface,
	// so it works for both local (os.Root) and remote (SFTP) backends.
	var walkDir func(relDir string) error
	walkDir = func(relDir string) error {
		if len(results) >= maxResults {
			return filepath.SkipAll
		}
		entries, err := fsys.ReadDir(relDir)
		if err != nil {
			return nil // skip inaccessible
		}
		for _, entry := range entries {
			if len(results) >= maxResults {
				return filepath.SkipAll
			}
			name := entry.Name()
			rel := filepath.Join(relDir, name)
			if relDir == "." {
				rel = name
			}

			if entry.IsDir() {
				if skipDirs[name] {
					continue
				}
				// Recurse into subdirectory
				if err := walkDir(rel); err != nil {
					return err
				}
				// Directory name match
				if mode == "name" && strings.Contains(strings.ToLower(name), queryLower) {
					info, _ := entry.Info()
					size := int64(0)
					if info != nil {
						size = info.Size()
					}
					results = append(results, fileSearchResult{
						Path:  rel,
						IsDir: true,
						Size:  size,
					})
				}
				continue
			}

			// File matching
			if mode == "name" {
				if !strings.Contains(strings.ToLower(name), queryLower) {
					continue
				}
			} else {
				// content mode: skip large files
				info, infoErr := entry.Info()
				if infoErr != nil || info.Size() > 512*1024 {
					continue
				}
				data, readErr := fsys.ReadFile(rel)
				if readErr != nil {
					continue
				}
				if !strings.Contains(strings.ToLower(string(data)), queryLower) {
					continue
				}
			}

			info, _ := entry.Info()
			size := int64(0)
			if info != nil {
				size = info.Size()
			}
			results = append(results, fileSearchResult{
				Path:  rel,
				IsDir: false,
				Size:  size,
			})
		}
		return nil
	}

	err := walkDir(".")
	if err != nil && err != filepath.SkipAll {
		return nil, err
	}
	return results, nil
}
