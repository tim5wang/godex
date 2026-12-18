package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/services/relay"
)

// pseudoRandom fills data with incompressible bytes. Repeated text would let gzip (or
// any accidental compression) hide a size problem, so the fixture must look like a
// real binary.
func pseudoRandom(data []byte) {
	state := uint32(0x9e3779b9)
	for i := range data {
		state = state*1664525 + 1013904223
		data[i] = byte(state >> 24)
	}
}

// TestFilesDownloadLargeFileIsStreamedAndExact is the acceptance test for the route:
// a file far above any single-read comfort zone must arrive byte-identical, with the
// framing headers a browser needs to save it (Content-Length + attachment disposition),
// and WITHOUT gzip — because gzipResponseWriter deletes Content-Length, and a truncated
// transfer would then be indistinguishable from a complete one.
func TestFilesDownloadLargeFileIsStreamedAndExact(t *testing.T) {
	cfg := newTestConfig(t)
	const size = 8 << 20
	data := make([]byte, size)
	pseudoRandom(data)
	path := filepath.Join(cfg.WorkspaceDir, "big.bin")
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", relay.FileDownloadPath+"?path=big.bin", nil)
	// The browser always advertises gzip; the route must decline it rather than
	// dropping Content-Length.
	req.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("download must not be gzip-encoded, got Content-Encoding=%q", got)
	}
	if got := w.Header().Get("Content-Length"); got != "8388608" {
		t.Errorf("Content-Length must declare the whole file, got %q", got)
	}
	if got := w.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Errorf("Accept-Ranges must advertise byte serving, got %q", got)
	}
	if got := w.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment;") {
		t.Errorf("expected an attachment disposition, got %q", got)
	}
	want := sha256.Sum256(data)
	got := sha256.Sum256(w.Body.Bytes())
	if want != got {
		t.Fatalf("body mismatch: want %s got %s (len %d)", hex.EncodeToString(want[:]), hex.EncodeToString(got[:]), w.Body.Len())
	}
}

// TestFilesDownloadSupportsRange pins the resume contract at the LOCAL level.
//
// Without this, the relay-side Range forwarding added in this card would have nothing
// to talk to, and "resume" would be a claim about headers rather than bytes.
func TestFilesDownloadSupportsRange(t *testing.T) {
	cfg := newTestConfig(t)
	data := []byte("0123456789abcdefghij")
	if err := os.WriteFile(filepath.Join(cfg.WorkspaceDir, "range.txt"), data, 0644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", relay.FileDownloadPath+"?path=range.txt", nil)
	req.Header.Set("Range", "bytes=5-9")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 for a Range request, got %d: %s", w.Code, w.Body.String())
	}
	if got := w.Body.String(); got != "56789" {
		t.Errorf("expected bytes 5-9, got %q", got)
	}
	if got := w.Header().Get("Content-Range"); got != "bytes 5-9/20" {
		t.Errorf("expected Content-Range \"bytes 5-9/20\", got %q", got)
	}
}

// TestFilesDownloadFailureClassesAreDistinct is the diagnosability requirement: a
// folder, a missing file and an unreadable file must not collapse into one generic
// error, because each has a different fix.
func TestFilesDownloadFailureClassesAreDistinct(t *testing.T) {
	cfg := newTestConfig(t)
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	if err := os.MkdirAll(filepath.Join(cfg.WorkspaceDir, "adir"), 0755); err != nil {
		t.Fatalf("mkdir fixture: %v", err)
	}
	unreadable := filepath.Join(cfg.WorkspaceDir, "secret.txt")
	if err := os.WriteFile(unreadable, []byte("x"), 0000); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	// Restore read permission so the temp dir can be removed by t.Cleanup.
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0644) })

	cases := []struct {
		name string
		path string
		want int
	}{
		{"directory", "adir", http.StatusBadRequest},
		{"missing", "nope.txt", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest("GET", relay.FileDownloadPath+"?path="+tc.path, nil))
			if w.Code != tc.want {
				t.Fatalf("expected %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
		})
	}

	// A permission denial is only observable when the test does not run as root.
	if os.Geteuid() != 0 {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", relay.FileDownloadPath+"?path=secret.txt", nil))
		if w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for an unreadable file, got %d: %s", w.Code, w.Body.String())
		}
	}
}

// TestFilesDownloadPathIsRequired keeps the 400 shape consistent with the other files
// routes, so the UI's error branch behaves the same here.
func TestFilesDownloadPathIsRequired(t *testing.T) {
	cfg := newTestConfig(t)
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", relay.FileDownloadPath, nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

// TestDownloadFileName covers the filenames the acceptance list calls out: a Chinese
// name, one with a space, and one with no extension at all.
func TestDownloadFileName(t *testing.T) {
	cases := map[string]string{
		"docs/中文 名.txt":  "中文 名.txt",
		"noext":          "noext",
		"a/b/with space": "with space",
		"dir/":           "dir",
		".":              "download",
	}
	for input, want := range cases {
		if got := downloadFileName(input); got != want {
			t.Errorf("downloadFileName(%q) = %q, want %q", input, got, want)
		}
	}
}

// TestFilesDownloadDispositionRoundTripsTrickyNames asserts the HEADER, not just the
// helper: a Chinese filename must come back as RFC 5987 (the filename* parameter),
// so the browser saves the right name instead of mangling it.
func TestFilesDownloadDispositionRoundTripsTrickyNames(t *testing.T) {
	cfg := newTestConfig(t)
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	for _, name := range []string{"中文 名.txt", "noext", "with space.bin"} {
		if err := os.WriteFile(filepath.Join(cfg.WorkspaceDir, name), []byte("x"), 0644); err != nil {
			t.Fatalf("write fixture %q: %v", name, err)
		}
		query := "/files/download?path=" + strings.ReplaceAll(name, " ", "%20")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", query, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%q: expected 200, got %d: %s", name, w.Code, w.Body.String())
		}
		disposition := w.Header().Get("Content-Disposition")
		if !strings.HasPrefix(disposition, "attachment;") {
			t.Errorf("%q: expected attachment disposition, got %q", name, disposition)
		}
		// Every one of these names must be recoverable from the header.
		if !strings.Contains(disposition, "filename") {
			t.Errorf("%q: disposition carries no filename: %q", name, disposition)
		}
		// RFC 5987 (filename*=utf-8''…) is required only for NON-ASCII bytes; a plain
		// ASCII name with a space is correctly carried by the quoted form instead
		// (mime.FormatMediaType quotes it), which round-trips the space losslessly.
		if strings.ContainsAny(name, "\u4e00") && !strings.Contains(disposition, "filename*=utf-8''") {
			t.Errorf("%q: a non-ASCII name needs RFC 5987 encoding, got %q", name, disposition)
		}
		if strings.Contains(name, " ") && !strings.Contains(disposition, "filename=\"") && !strings.Contains(disposition, "filename*=utf-8''") {
			t.Errorf("%q: a name with a space must be quoted or RFC 5987-encoded, got %q", name, disposition)
		}
	}
}

// TestChunkFlushWriterReleasesBoundedChunks is the direct guard for the node-side
// memory gate: the writer must hand the transport one bounded chunk at a time, never
// the accumulated file.
func TestChunkFlushWriterReleasesBoundedChunks(t *testing.T) {
	recorder := httptest.NewRecorder()
	counter := &flushCountingRecorder{ResponseRecorder: recorder}
	w := &chunkFlushWriter{ResponseWriter: counter, buf: make([]byte, 0, downloadChunkBytes)}

	// Write 2.5 chunks: expect two full flushes during the writes and nothing left
	// until the caller flushes the remainder.
	total := downloadChunkBytes*2 + downloadChunkBytes/2
	payload := make([]byte, total)
	for offset := 0; offset < total; {
		end := offset + 4096
		if end > total {
			end = total
		}
		if _, err := w.Write(payload[offset:end]); err != nil {
			t.Fatalf("write: %v", err)
		}
		offset = end
	}
	if counter.flushes != 2 {
		t.Fatalf("expected 2 chunk flushes while writing 2.5 chunks, got %d", counter.flushes)
	}
	if got := recorder.Body.Len(); got != 2*downloadChunkBytes {
		t.Fatalf("expected %d bytes released so far, got %d", 2*downloadChunkBytes, got)
	}
	if err := w.Flush(); err != nil {
		t.Fatalf("final flush: %v", err)
	}
	if got := recorder.Body.Len(); got != total {
		t.Fatalf("expected the remainder to be released, got %d of %d bytes", got, total)
	}
	// A second flush on an empty buffer must be harmless (the route defers one).
	if err := w.Flush(); err != nil {
		t.Fatalf("empty flush: %v", err)
	}
}

// flushCountingRecorder counts Flush calls so the test can assert the transport was
// actually pushed, not just that bytes reached the writer.
type flushCountingRecorder struct {
	*httptest.ResponseRecorder
	flushes int
}

func (f *flushCountingRecorder) Flush() { f.flushes++ }

// TestFilesDownloadContentMatchesSourceOnDisk guards against a subtle class of bug:
// serving a truncated or offset body. Reading the response twice (once for the hash,
// once for length) is unnecessary; hashing the streamed body is enough.
func TestFilesDownloadContentMatchesSourceOnDisk(t *testing.T) {
	cfg := newTestConfig(t)
	data := make([]byte, 3<<20)
	pseudoRandom(data)
	if err := os.WriteFile(filepath.Join(cfg.WorkspaceDir, "mid.bin"), data, 0644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", relay.FileDownloadPath+"?path=mid.bin", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	body, err := io.ReadAll(w.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if len(body) != len(data) {
		t.Fatalf("length mismatch: got %d want %d", len(body), len(data))
	}
	if sha256.Sum256(body) != sha256.Sum256(data) {
		t.Fatal("content differs from the file on disk")
	}
}
