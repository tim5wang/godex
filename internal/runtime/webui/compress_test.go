package webui

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gzipFixture builds a dist dir with one compressible and several
// already-compressed files, returning the dist path.
func gzipFixture(t *testing.T) string {
	t.Helper()
	dist := t.TempDir()
	write := func(name string, body []byte) {
		t.Helper()
		full := filepath.Join(dist, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", name, err)
		}
		if err := os.WriteFile(full, body, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write("index.html", []byte("<!doctype html><html><body>"+strings.Repeat("godex ", 800)+"</body></html>"))
	write("assets/app.js", []byte(strings.Repeat("console.log('compressible asset');\n", 400)))
	write("assets/app.css", []byte(strings.Repeat("body { color: #123456; }\n", 400)))
	// Already-compressed formats: must never be gzipped again.
	write("assets/font.woff2", bytes.Repeat([]byte{0x77, 0x4f, 0x46, 0x32}, 256))
	write("assets/font.woff", bytes.Repeat([]byte{0x77, 0x4f, 0x46, 0x46}, 256))
	write("assets/font.ttf", bytes.Repeat([]byte{0x00, 0x01, 0x00, 0x00}, 256))
	write("assets/logo.png", bytes.Repeat([]byte{0x89, 0x50, 0x4e, 0x47}, 256))
	write("assets/photo.jpg", bytes.Repeat([]byte{0xff, 0xd8, 0xff, 0xe0}, 256))
	write("assets/bundle.js.gz", bytes.Repeat([]byte{0x1f, 0x8b}, 512))
	return dist
}

func newTestServer(t *testing.T, dist string) *httptest.Server {
	t.Helper()
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "api:"+r.URL.Path)
	})
	h, err := NewHandler(api, dist)
	if err != nil {
		t.Fatalf("new handler: %v", err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func doGet(t *testing.T, srv *httptest.Server, path, acceptEncoding string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatalf("new request %s: %v", path, err)
	}
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	// Disable the transport's own gzip handling so we observe the raw wire bytes.
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("get %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return resp, body
}

const gzipAccept = "gzip, deflate, br"

// TestGzipCompressesTextAssetsAndRoundTrips verifies the core behaviour:
// a gzip-capable client gets Content-Encoding: gzip and the decompressed body
// matches the on-disk bytes exactly.
func TestGzipCompressesTextAssetsAndRoundTrips(t *testing.T) {
	dist := gzipFixture(t)
	srv := newTestServer(t, dist)

	for _, path := range []string{"/assets/app.js", "/assets/app.css", "/"} {
		resp, body := doGet(t, srv, path, gzipAccept)
		if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("%s: expected Content-Encoding gzip, got %q", path, got)
		}
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			t.Fatalf("%s: response body is not valid gzip: %v", path, err)
		}
		plain, err := io.ReadAll(zr)
		if err != nil {
			t.Fatalf("%s: gunzip body: %v", path, err)
		}
		diskPath := strings.TrimPrefix(path, "/")
		if diskPath == "" {
			diskPath = "index.html"
		}
		want, err := os.ReadFile(filepath.Join(dist, filepath.FromSlash(diskPath)))
		if err != nil {
			t.Fatalf("%s: read fixture: %v", path, err)
		}
		if !bytes.Equal(plain, want) {
			t.Fatalf("%s: decompressed body mismatch (%d vs %d bytes)", path, len(plain), len(want))
		}
		if len(body) >= len(want) {
			t.Fatalf("%s: gzip did not shrink payload: %d -> %d", path, len(want), len(body))
		}
		// Content-Length must describe the compressed bytes, never the raw ones,
		// or clients truncate the stream.
		if cl := resp.Header.Get("Content-Length"); cl != "" && cl != itoa(len(body)) {
			t.Fatalf("%s: Content-Length %s does not match compressed size %d", path, cl, len(body))
		}
		if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "octet-stream") || ct == "" {
			t.Fatalf("%s: expected a sniffed-from-extension Content-Type, got %q", path, ct)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// TestGzipSkipsAlreadyCompressedFormats proves fonts and images are served raw
// with no Content-Encoding, so no CPU is spent re-compressing them.
func TestGzipSkipsAlreadyCompressedFormats(t *testing.T) {
	dist := gzipFixture(t)
	srv := newTestServer(t, dist)

	for _, path := range []string{
		"/assets/font.woff2", "/assets/font.woff", "/assets/font.ttf",
		"/assets/logo.png", "/assets/photo.jpg", "/assets/bundle.js.gz",
	} {
		resp, body := doGet(t, srv, path, gzipAccept)
		if got := resp.Header.Get("Content-Encoding"); got != "" {
			t.Fatalf("%s: already-compressed format must not be re-encoded, got Content-Encoding %q", path, got)
		}
		want, err := os.ReadFile(filepath.Join(dist, filepath.FromSlash(strings.TrimPrefix(path, "/"))))
		if err != nil {
			t.Fatalf("%s: read fixture: %v", path, err)
		}
		if !bytes.Equal(body, want) {
			t.Fatalf("%s: expected raw bytes passthrough, got %d bytes want %d", path, len(body), len(want))
		}
	}
}

// TestGzipRespectsAcceptEncoding proves a client that does not advertise gzip
// receives the uncompressed representation with no lying Content-Encoding.
func TestGzipRespectsAcceptEncoding(t *testing.T) {
	dist := gzipFixture(t)
	srv := newTestServer(t, dist)

	cases := []struct {
		name           string
		acceptEncoding string
		wantGzip       bool
	}{
		{"absent", "", false},
		{"identity only", "identity", false},
		{"empty", " ", false},
		{"gzip q=0 refuses", "gzip;q=0", false},
		{"gzip refused but deflate ok", "deflate, gzip;q=0", false},
		{"gzip", "gzip", true},
		{"gzip with q", "gzip;q=0.8", true},
		{"wildcard", "*", true},
		{"mixed real browser header", "gzip, deflate, br, zstd", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := doGet(t, srv, "/assets/app.js", tc.acceptEncoding)
			gotEnc := resp.Header.Get("Content-Encoding")
			if tc.wantGzip {
				if gotEnc != "gzip" {
					t.Fatalf("Accept-Encoding %q: expected gzip, got %q", tc.acceptEncoding, gotEnc)
				}
				return
			}
			if gotEnc != "" {
				t.Fatalf("Accept-Encoding %q: must not claim Content-Encoding %q", tc.acceptEncoding, gotEnc)
			}
			if !bytes.HasPrefix(body, []byte("console.log")) {
				t.Fatalf("Accept-Encoding %q: expected raw JS body, got %q", tc.acceptEncoding, string(body[:min(32, len(body))]))
			}
		})
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// TestGzipSetsVaryAcceptEncoding asserts Vary: Accept-Encoding on both the
// compressed and the raw representation, otherwise a shared cache can hand a
// gzip body to a client that cannot decode it.
func TestGzipSetsVaryAcceptEncoding(t *testing.T) {
	dist := gzipFixture(t)
	srv := newTestServer(t, dist)

	for _, accept := range []string{gzipAccept, ""} {
		for _, path := range []string{"/assets/app.js", "/assets/app.css", "/"} {
			resp, _ := doGet(t, srv, path, accept)
			vary := resp.Header.Get("Vary")
			if !strings.Contains(strings.ToLower(vary), "accept-encoding") {
				t.Fatalf("%s (Accept-Encoding=%q): expected Vary to include Accept-Encoding, got %q", path, accept, vary)
			}
		}
	}
}

// TestGzipPreservesCacheControlAndRouting guards the existing contract while
// compression is on: immutable assets, SPA fallback, /api prefix stripping and
// /v1 verbatim forwarding.
func TestGzipPreservesCacheControlAndRouting(t *testing.T) {
	dist := gzipFixture(t)
	srv := newTestServer(t, dist)

	resp, _ := doGet(t, srv, "/assets/app.js", gzipAccept)
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("expected immutable Cache-Control on assets, got %q", cc)
	}

	// /api/* must reach the API handler with the prefix stripped, and must not
	// be gzip-wrapped by the static path.
	resp, body := doGet(t, srv, "/api/meta", gzipAccept)
	if string(body) != "api:/meta" {
		t.Fatalf("expected /api prefix stripped, got %q", string(body))
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" {
		t.Fatalf("API response must not be touched by static compression, got %q", enc)
	}

	// /v1/* forwards verbatim with no prefix stripping.
	resp, body = doGet(t, srv, "/v1/models", gzipAccept)
	if string(body) != "api:/v1/models" {
		t.Fatalf("expected /v1 forwarded verbatim, got %q", string(body))
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" {
		t.Fatalf("/v1 response must not be compressed by the static path, got %q", enc)
	}

	// SPA fallback: an unknown extensionless route still yields index.html.
	resp, body = doGet(t, srv, "/chat/demo", gzipAccept)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected SPA fallback 200, got %d", resp.StatusCode)
	}
	if !bytes.Contains(body, []byte("<html")) && resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected SPA fallback to serve index.html, got %q", string(body[:min(64, len(body))]))
	}
}

// TestGzipRangeRequestsStayUncompressed documents the deliberate limitation:
// Range requests bypass compression so download clients see identity bytes.
func TestGzipRangeRequestsStayUncompressed(t *testing.T) {
	dist := gzipFixture(t)
	srv := newTestServer(t, dist)

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/assets/app.js", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Accept-Encoding", gzipAccept)
	req.Header.Set("Range", "bytes=0-9")
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("range request: %v", err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("Range request must not be gzip-encoded, got %q", got)
	}
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("expected 206 for Range request, got %d", resp.StatusCode)
	}
}

// TestGzipCacheServesRepeatRequestsWithoutRecompressing proves the hot path:
// the second request reuses the cached compressed bytes (same backing array),
// so the ~1.3MB vendor-antd is compressed once per process, not once per request.
func TestGzipCacheServesRepeatRequestsWithoutRecompressing(t *testing.T) {
	dist := gzipFixture(t)
	api := http.NotFoundHandler()
	h, err := NewHandler(api, dist)
	if err != nil {
		t.Fatalf("new handler: %v", err)
	}
	hh, ok := h.(*handler)
	if !ok {
		t.Fatalf("expected *handler, got %T", h)
	}

	get := func() ([]byte, bool) {
		req := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		hh.ServeHTTP(rec, req)
		if rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("expected gzip response, got %q", rec.Header().Get("Content-Encoding"))
		}
		return rec.Body.Bytes(), true
	}

	get()
	if n := hh.compressed.size(); n != 1 {
		t.Fatalf("expected 1 cached entry after first request, got %d", n)
	}
	first, _ := hh.compressed.get(gzipCacheKey("assets/app.js", fileSize(t, dist, "assets/app.js"), modTime(t, dist, "assets/app.js")))
	if first == nil {
		t.Fatalf("expected compressed entry to be cached")
	}

	second, _ := get()
	if n := hh.compressed.size(); n != 1 {
		t.Fatalf("repeat request must not add a cache entry, got %d", n)
	}
	entry, _ := hh.compressed.get(first.key)
	if entry == nil {
		t.Fatalf("expected cache hit on repeat request")
	}
	// Same backing array => served straight from the cache, no re-compression.
	if &entry.data[0] != &first.data[0] {
		t.Fatalf("repeat request recompressed instead of reusing cached bytes")
	}
	if !bytes.Equal(second, entry.data) {
		t.Fatalf("cached bytes differ from what was served")
	}
}

func fileSize(t *testing.T, dist, name string) int64 {
	t.Helper()
	info, err := os.Stat(filepath.Join(dist, filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("stat %s: %v", name, err)
	}
	return info.Size()
}

func modTime(t *testing.T, dist, name string) int64 {
	t.Helper()
	info, err := os.Stat(filepath.Join(dist, filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("stat %s: %v", name, err)
	}
	return info.ModTime().UnixNano()
}

// TestGzipCacheEvictsBeyondBudget checks the LRU stays bounded so a long-lived
// server cannot grow without limit as dist dirs are rebuilt.
func TestGzipCacheEvictsBeyondBudget(t *testing.T) {
	cache := newGzipCache(1000)
	for i := 0; i < 10; i++ {
		cache.put(&gzipEntry{key: string(rune('a' + i)), data: make([]byte, 200)})
	}
	if got := cache.size(); got > 10 {
		t.Fatalf("cache grew past its entry count: %d", got)
	}
	cache.mu.Lock()
	cur := cache.curBytes
	cache.mu.Unlock()
	if cur > 1000 {
		t.Fatalf("cache exceeded byte budget: %d > 1000", cur)
	}
	// The most recent entry must survive eviction.
	if _, ok := cache.get("j"); !ok {
		t.Fatalf("expected most recently used entry to survive eviction")
	}
}

// BenchmarkGzipVendorAssetCompression measures the one-off cost of compressing a
// vendor-sized bundle, and the near-zero cost of a cache hit.
func BenchmarkGzipVendorAssetCompression(b *testing.B) {
	raw := bytes.Repeat([]byte("export const x = { a: 1, b: 'vendor bundle payload' };\n"), 20000)
	b.Logf("raw fixture: %d bytes", len(raw))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := gzipCompress(raw)
		if err != nil {
			b.Fatalf("compress: %v", err)
		}
		if len(out) == 0 {
			b.Fatal("empty output")
		}
	}
}

func BenchmarkGzipCacheHit(b *testing.B) {
	cache := newGzipCache(gzipCacheMaxBytes)
	data, err := gzipCompress(bytes.Repeat([]byte("export const x = 1;\n"), 60000))
	if err != nil {
		b.Fatalf("seed cache: %v", err)
	}
	cache.put(&gzipEntry{key: "assets/vendor.js|1|1", data: data})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := cache.get("assets/vendor.js|1|1"); !ok {
			b.Fatal("expected cache hit")
		}
	}
}

// TestSPAFallbackWithoutAcceptEncoding covers a regression introduced by the
// compression work: the SPA fallback must serve index.html even when the client
// sends no Accept-Encoding. The default http.Get used by the older tests always
// injects gzip, so this path needs an explicit raw request.
func TestSPAFallbackWithoutAcceptEncoding(t *testing.T) {
	dist := gzipFixture(t)
	srv := newTestServer(t, dist)

	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	for _, path := range []string{"/meta", "/chat/demo", "/automation", "/deep/nested/route"} {
		req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatalf("new request %s: %v", path, err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("get %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: expected SPA fallback 200 without Accept-Encoding, got %d body=%q", path, resp.StatusCode, string(body))
		}
		if !bytes.Contains(body, []byte("<html")) {
			t.Fatalf("%s: expected index.html body, got %q", path, string(body[:min(64, len(body))]))
		}
		if enc := resp.Header.Get("Content-Encoding"); enc != "" {
			t.Fatalf("%s: no Accept-Encoding means no Content-Encoding, got %q", path, enc)
		}
		if vary := resp.Header.Get("Vary"); !strings.Contains(strings.ToLower(vary), "accept-encoding") {
			t.Fatalf("%s: expected Vary: Accept-Encoding on the raw index.html, got %q", path, vary)
		}
	}
}

// TestSPAFallbackCompressesIndexHTML proves the fallback HTML is also compressed
// for capable clients, which matters because index.html is the first response of
// every cold page load.
func TestSPAFallbackCompressesIndexHTML(t *testing.T) {
	dist := gzipFixture(t)
	srv := newTestServer(t, dist)

	resp, body := doGet(t, srv, "/meta", gzipAccept)
	if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("expected SPA fallback index.html to be gzipped, got Content-Encoding %q", got)
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("fallback body is not valid gzip: %v", err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip fallback: %v", err)
	}
	if !bytes.Contains(plain, []byte("<html")) {
		t.Fatalf("expected decompressed index.html, got %q", string(plain[:min(64, len(plain))]))
	}
}

// TestHandlerServesAssetAtCleanPath guards that path.Clean normalisation still
// resolves the file, with and without compression.
func TestHandlerServesAssetAtCleanPath(t *testing.T) {
	dist := gzipFixture(t)
	srv := newTestServer(t, dist)

	for _, accept := range []string{gzipAccept, ""} {
		resp, body := doGet(t, srv, "/assets/app.js", accept)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("Accept-Encoding=%q: expected 200 for /assets/app.js, got %d", accept, resp.StatusCode)
		}
		if accept == "" && !bytes.HasPrefix(body, []byte("console.log")) {
			t.Fatalf("expected raw JS bytes without Accept-Encoding")
		}
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Fatalf("Accept-Encoding=%q: expected immutable cache header, got %q", accept, cc)
		}
	}
}
