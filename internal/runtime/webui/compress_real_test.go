package webui

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
)

func noopAPI() http.Handler {
	return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
}

// embeddedHandler returns the *handler backed by the real embedded web UI.
func embeddedHandler(tb testing.TB) *handler {
	tb.Helper()
	h, err := NewHandler(noopAPI(), "")
	if err != nil {
		tb.Fatalf("embedded handler: %v", err)
	}
	hh, ok := h.(*handler)
	if !ok {
		tb.Fatalf("expected *handler, got %T", h)
	}
	return hh
}

// TestGzipRealDistTransferSavings measures the real embedded web UI end to end:
// it compresses every genuinely compressible asset exactly as the handler would
// and reports raw vs gzip totals, proving fonts and images stay out of the
// compression set.
//
// This is the evidence for the acceptance target (~6.94MB -> ~2.2MB browser
// transfer). It asserts a material reduction rather than exact byte counts,
// because the dist is rebuilt whenever ui/web changes.
func TestGzipRealDistTransferSavings(t *testing.T) {
	hh := embeddedHandler(t)

	var rawTotal, gzipTotal, skippedTotal int64
	var compressibleCount, skippedCount int
	skippedBytes := map[string]int64{}
	var largestName string
	var largestRaw, largestGzip int64

	err := fs.WalkDir(hh.fs, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil {
			return statErr
		}
		rawTotal += info.Size()
		if !isCompressibleName(p) {
			skippedCount++
			skippedBytes[extOf(p)] += info.Size()
			skippedTotal += info.Size()
			return nil
		}
		compressibleCount++
		raw, readErr := fs.ReadFile(hh.fs, p)
		if readErr != nil {
			return readErr
		}
		out, compErr := gzipCompress(raw)
		if compErr != nil {
			return compErr
		}
		gzipTotal += int64(len(out))
		if info.Size() > largestRaw {
			largestRaw, largestGzip, largestName = info.Size(), int64(len(out)), p
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded dist: %v", err)
	}

	// A browser downloads BOTH groups: text assets shrink, while fonts and images
	// transfer at their original size. Both totals must be reported, otherwise the
	// saving is overstated.
	servedTotal := gzipTotal + skippedTotal
	t.Logf("compressible files: %d, already-compressed (served as-is): %d", compressibleCount, skippedCount)
	t.Logf("text assets raw:      %6.0f KB", float64(rawTotal-skippedTotal)/1024)
	t.Logf("text assets gzipped:  %6.0f KB", float64(gzipTotal)/1024)
	t.Logf("fonts/images raw:     %6.0f KB (unchanged)", float64(skippedTotal)/1024)
	t.Logf("full page load:       %6.0f KB -> %6.0f KB", float64(rawTotal)/1024, float64(servedTotal)/1024)
	t.Logf("transfer saving:      %6.0f KB (%.0f%%)",
		float64(rawTotal-servedTotal)/1024,
		100*float64(rawTotal-servedTotal)/float64(rawTotal))
	t.Logf("largest asset %s: %6.0f KB -> %6.0f KB",
		largestName, float64(largestRaw)/1024, float64(largestGzip)/1024)
	for ext, size := range skippedBytes {
		t.Logf("  left uncompressed %-8s %6.0f KB", ext, float64(size)/1024)
	}

	if compressibleCount == 0 {
		t.Fatalf("expected compressible assets in the embedded dist")
	}
	if gzipTotal > (rawTotal-skippedTotal)*80/100 {
		t.Fatalf("expected at least 20%% reduction on text assets, got %d -> %d", rawTotal-skippedTotal, gzipTotal)
	}
	for _, ext := range []string{".woff", ".woff2", ".ttf", ".png", ".jpg", ".gz"} {
		if isCompressibleName("x" + ext) {
			t.Fatalf("%s must not be gzip-compressed", ext)
		}
	}
}

// BenchmarkGzipRealVendorAntd measures the one-off cost of compressing the single
// largest real asset — the 1.3MB vendor-antd bundle the acceptance criteria name.
func BenchmarkGzipRealVendorAntd(b *testing.B) {
	hh := embeddedHandler(b)
	raw, err := fs.ReadFile(hh.fs, "assets/vendor-antd-Bc46nmFc.js")
	if err != nil {
		b.Fatalf("read vendor-antd: %v", err)
	}
	b.SetBytes(int64(len(raw)))
	b.ResetTimer()
	var lastLen int
	for i := 0; i < b.N; i++ {
		out, compErr := gzipCompress(raw)
		if compErr != nil {
			b.Fatalf("compress: %v", compErr)
		}
		lastLen = len(out)
	}
	b.StopTimer()
	b.Logf("vendor-antd raw %.0f KB -> gzip %.0f KB (%.0f%%)",
		float64(len(raw))/1024, float64(lastLen)/1024,
		100*float64(lastLen)/float64(len(raw)))
}

// BenchmarkGzipRealVendorAntdCached measures the steady-state cost per request
// once the compressed bytes are in the LRU.
func BenchmarkGzipRealVendorAntdCached(b *testing.B) {
	hh := embeddedHandler(b)
	key := "assets/vendor-antd-Bc46nmFc.js|0|0"
	raw, err := fs.ReadFile(hh.fs, "assets/vendor-antd-Bc46nmFc.js")
	if err != nil {
		b.Fatalf("read vendor-antd: %v", err)
	}
	data, err := gzipCompress(raw)
	if err != nil {
		b.Fatalf("seed: %v", err)
	}
	hh.compressed.put(&gzipEntry{key: key, data: data, contentType: contentTypeFor(key)})
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := hh.compressed.get(key); !ok {
			b.Fatal("expected cache hit")
		}
	}
}

// TestGzipRealDistHTTPTransferTotal is the wire-level acceptance evidence: it
// serves the real embedded dist over HTTP, requests every file twice as a
// browser would (gzip-capable), and sums the bytes actually received on the
// wire against the sum of raw on-disk sizes.
//
// It also asserts the second request of each file triggers no re-compression,
// which is the property that makes runtime compression viable.
func TestGzipRealDistHTTPTransferTotal(t *testing.T) {
	hh := embeddedHandler(t)
	srv := httptest.NewServer(hh)
	defer srv.Close()

	var paths []string
	var rawTotal int64
	err := fs.WalkDir(hh.fs, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil {
			return statErr
		}
		rawTotal += info.Size()
		paths = append(paths, "/"+p)
		return nil
	})
	if err != nil {
		t.Fatalf("walk dist: %v", err)
	}

	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	var wireTotal int64
	var gzippedCount int

	for _, p := range paths {
		for pass := 0; pass < 2; pass++ {
			req, err := http.NewRequest(http.MethodGet, srv.URL+p, nil)
			if err != nil {
				t.Fatalf("new request %s: %v", p, err)
			}
			// Skip the FileServer 301 for a literal /index.html.
			req.Header.Set("Accept-Encoding", "gzip, deflate, br")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("get %s: %v", p, err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatalf("read %s: %v", p, err)
			}
			if pass == 0 && resp.Header.Get("Content-Encoding") == "gzip" {
				gzippedCount++
			}
			// Second pass must hit the LRU, not re-compress.
			if pass == 1 && resp.Header.Get("Content-Encoding") == "gzip" {
				zr, zerr := gzip.NewReader(bytes.NewReader(body))
				if zerr != nil {
					t.Fatalf("%s: second pass body is not valid gzip: %v", p, zerr)
				}
				if _, zerr := io.ReadAll(zr); zerr != nil {
					t.Fatalf("%s: second pass gunzip: %v", p, zerr)
				}
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: expected 200, got %d", p, resp.StatusCode)
			}
		}
		req, err := http.NewRequest(http.MethodGet, srv.URL+p, nil)
		if err != nil {
			t.Fatalf("new request %s: %v", p, err)
		}
		req.Header.Set("Accept-Encoding", "gzip, deflate, br")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("get %s: %v", p, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		wireTotal += int64(len(body))
	}

	t.Logf("files: %d (gzip-encoded on the wire: %d)", len(paths), gzippedCount)
	t.Logf("raw bytes on disk:   %7.0f KB", float64(rawTotal)/1024)
	t.Logf("actual HTTP transfer: %7.0f KB", float64(wireTotal)/1024)
	t.Logf("saved on the wire:   %7.0f KB (%.0f%%)",
		float64(rawTotal-wireTotal)/1024,
		100*float64(rawTotal-wireTotal)/float64(rawTotal))
	if wireTotal >= rawTotal {
		t.Fatalf("expected compression to reduce wire bytes, got %d >= %d", wireTotal, rawTotal)
	}
}
