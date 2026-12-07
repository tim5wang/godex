// godex-feature: webui
// Web 工作台：可拖拽多面板网格布局（Chat、Files、Terminal、Automation、Nodes、
// Notes、Skills、Memory、Usage、Settings、审批面板、subagent、TaskBoard、Agents），
// 移动端自适应；Web dist 嵌入单二进制（//go:embed embedded_dist）。
// 入口：godex serve、/ 路由
// 文档：docs/user-guide.md、docs/spec-of-chat-layout-optimize.md、README
package webui

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"

	uiassets "github.com/tim5wang/godex/internal/uiassets"
)

// NewHandler serves the built web UI and falls back to the API handler for
// backend routes. It prefers a built dist on disk for development, then
// falls back to embedded assets for single-binary deployments.
func NewHandler(api http.Handler, distDir string) (http.Handler, error) {
	if api == nil {
		return nil, fmt.Errorf("missing api handler")
	}
	fsys, err := loadDistFS(distDir)
	if err != nil {
		return nil, err
	}

	return &handler{
		api:        api,
		fs:         fsys,
		fileServer: http.FileServer(http.FS(fsys)),
		compressed: newGzipCache(gzipCacheMaxBytes),
	}, nil
}

func loadDistFS(distDir string) (fs.FS, error) {
	if distDir != "" {
		info, err := os.Stat(distDir)
		switch {
		case err == nil && info.IsDir():
			fsys := os.DirFS(distDir)
			if _, statErr := fs.Stat(fsys, "index.html"); statErr == nil {
				return fsys, nil
			}
		case err == nil && !info.IsDir():
			// Fall through to embedded assets.
		case os.IsNotExist(err):
			// Fall through to embedded assets.
		case err != nil:
			return nil, err
		}
	}

	fsys, err := uiassets.DistFS()
	if err != nil {
		if distDir != "" {
			return nil, fmt.Errorf("web build not found at %s and embedded web ui unavailable: %w", distDir, err)
		}
		return nil, err
	}
	if _, err := fs.Stat(fsys, "index.html"); err != nil {
		if distDir != "" {
			return nil, fmt.Errorf("web build not found at %s and embedded web ui is incomplete: %w", distDir, err)
		}
		return nil, fmt.Errorf("embedded web ui is incomplete: %w", err)
	}
	return fsys, nil
}

type handler struct {
	api        http.Handler
	fs         fs.FS
	fileServer http.Handler
	compressed *gzipCache
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" {
		r2 := r.Clone(r.Context())
		r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/api")
		if r2.URL.Path == "" {
			r2.URL.Path = "/"
		}
		h.api.ServeHTTP(w, r2)
		return
	}
	// /v1/* is the OpenAI-compatible surface (chat completions, models, etc.).
	// Forward verbatim to the API handler so curl/OpenAI clients are not
	// intercepted by the SPA fallthrough below. Do NOT strip a prefix.
	if strings.HasPrefix(r.URL.Path, "/v1/") || r.URL.Path == "/v1" {
		h.api.ServeHTTP(w, r)
		return
	}

	urlPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if urlPath == "." || urlPath == "" {
		urlPath = "index.html"
	}

	if info, err := fs.Stat(h.fs, urlPath); err == nil && !info.IsDir() {
		h.serveFile(w, r, urlPath, info, false)
		return
	}

	// SPA fallback: unknown routes get index.html.
	if info, err := fs.Stat(h.fs, "index.html"); err == nil && !info.IsDir() {
		h.serveFile(w, r, "index.html", info, true)
		return
	}

	r2 := r.Clone(r.Context())
	r2.URL.Path = "/"
	h.fileServer.ServeHTTP(w, r2)
}

// serveFile writes one dist file, gzip-compressing text assets when the client
// accepts it. urlPath is relative to the dist root (no leading slash) and may
// differ from r.URL.Path during the SPA fallback, which spaFallback signals.
//
// Compressed bodies come from a bounded LRU, so a repeat request for vendor-antd
// (~1.3MB) does no compression work at all.
func (h *handler) serveFile(w http.ResponseWriter, r *http.Request, urlPath string, info fs.FileInfo, spaFallback bool) {
	if strings.HasPrefix(urlPath, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}

	// http.FileServer resolves its argument from r.URL.Path, so the fallback
	// must point the request at the dist root: FileServer then maps "/" onto
	// index.html, which is the pre-existing fallback behaviour.
	fr := r
	if spaFallback {
		fr = r.Clone(r.Context())
		fr.URL.Path = "/"
	}

	if !isCompressibleName(urlPath) {
		// Fonts and images are already compressed formats: never re-encode them.
		h.fileServer.ServeHTTP(w, fr)
		return
	}

	// The representation now depends on Accept-Encoding, so every response for
	// this file must advertise it even when we send the raw bytes.
	addVary(w.Header())

	// Two cases keep the plain file server path:
	//   - Byte ranges: a range over a gzip body is legal but surprises download
	//     clients. Documented limitation.
	//   - A request that literally ends in /index.html: FileServer answers it with
	//     a 301 to "./"; answering it inline here would change that.
	if !acceptsGzip(r) || r.Header.Get("Range") != "" || strings.HasSuffix(r.URL.Path, "/index.html") {
		h.fileServer.ServeHTTP(w, fr)
		return
	}

	key := gzipCacheKey(urlPath, info.Size(), info.ModTime().UnixNano())
	entry, ok := h.compressed.get(key)
	if !ok {
		raw, err := fs.ReadFile(h.fs, urlPath)
		if err != nil {
			// Statable but unreadable: let the file server emit the canonical
			// error response instead of inventing one here.
			h.fileServer.ServeHTTP(w, fr)
			return
		}
		data, err := gzipCompress(raw)
		if err != nil {
			h.fileServer.ServeHTTP(w, fr)
			return
		}
		entry = &gzipEntry{key: key, data: data, contentType: contentTypeFor(urlPath)}
		h.compressed.put(entry)
	}

	head := w.Header()
	head.Set("Content-Encoding", "gzip")
	head.Set("Content-Type", entry.contentType)
	// ServeContent derives Content-Length from the compressed bytes (never the raw
	// length, which would truncate the response) and handles HEAD/
	// If-Modified-Since. An empty name keeps the Content-Type set above instead of
	// re-sniffing the gzip stream.
	http.ServeContent(w, r, "", info.ModTime(), bytes.NewReader(entry.data))
}
