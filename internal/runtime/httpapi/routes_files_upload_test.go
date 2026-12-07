package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/services/relay"
)

// uploadBody builds the multipart body the Web UI sends: one "file" part, with
// the browser-supplied filename.
func uploadBody(t *testing.T, filename string, data []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile(uploadFormField, filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write part: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	return &buf, writer.FormDataContentType()
}

func doUpload(t *testing.T, handler http.Handler, target, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := uploadBody(t, filename, data)
	r := httptest.NewRequest("POST", target, body)
	r.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestFilesUploadToRoot(t *testing.T) {
	cfg := newTestConfig(t)
	workspace := cfg.WorkspaceDir
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	// The dock sends path="." for the workspace root.
	w := doUpload(t, handler, "/files/upload?path=.", "notes.txt", []byte("hello upload"))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Path string `json:"path"`
		Name string `json:"name"`
		Size int    `json:"size"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Path != "notes.txt" || resp.Name != "notes.txt" || resp.Size != len("hello upload") {
		t.Fatalf("unexpected response %+v", resp)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "notes.txt"))
	if err != nil {
		t.Fatalf("read uploaded file: %v", err)
	}
	if string(data) != "hello upload" {
		t.Fatalf("content = %q", string(data))
	}
}

func TestFilesUploadToSubdirAndEmptyPath(t *testing.T) {
	cfg := newTestConfig(t)
	workspace := cfg.WorkspaceDir
	if err := os.MkdirAll(filepath.Join(workspace, "src", "deep"), 0755); err != nil {
		t.Fatal(err)
	}
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	w := doUpload(t, handler, "/files/upload?path=src/deep", "a.txt", []byte("a"))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(workspace, "src", "deep", "a.txt")); err != nil {
		t.Fatalf("file not written into subdir: %v", err)
	}

	// No path at all also means the workspace root.
	w = doUpload(t, handler, "/files/upload", "b.txt", []byte("b"))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for empty path, got %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(workspace, "b.txt")); err != nil {
		t.Fatalf("file not written at root: %v", err)
	}
}

func TestFilesUploadRejectsTraversal(t *testing.T) {
	cfg := newTestConfig(t)
	workspace := cfg.WorkspaceDir
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)
	outside := filepath.Join(filepath.Dir(workspace), "outside.txt")

	for _, target := range []string{
		"/files/upload?path=..",
		"/files/upload?path=../",
		"/files/upload?path=../outside",
		"/files/upload?path=/etc",
		"/files/upload?path=src//deep",
		"/files/upload?path=src/../..",
		"/files/upload?path=C:/windows",
		"/files/upload?path=" + workspace,
	} {
		t.Run("path="+target, func(t *testing.T) {
			w := doUpload(t, handler, target, "x.txt", []byte("x"))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for %s, got %d: %s", target, w.Code, w.Body.String())
			}
		})
	}

	// A filename must be a leaf name. mime/multipart already base-names the part
	// (Part.FileName() calls filepath.Base), so a separator never survives the
	// stdlib; these cases assert the second line of defence — our own check on a
	// name that still carries a separator or is not a real entry.
	for _, name := range []string{`src\x.txt`, "..", ".", ""} {
		t.Run("name="+name, func(t *testing.T) {
			w := doUpload(t, handler, "/files/upload?path=.", name, []byte("x"))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for filename %q, got %d: %s", name, w.Code, w.Body.String())
			}
		})
	}

	// A path-carrying filename is flattened by the stdlib to its base name, so it
	// lands INSIDE the workspace and never one level up. The point of the
	// assertion is only that nothing escaped. Each case uses a distinct base name
	// so the no-overwrite rule does not turn the second one into a 409.
	for _, tc := range []struct{ sent, base string }{
		{"../victim1.txt", "victim1.txt"},
		{"src/victim2.txt", "victim2.txt"},
		{"/etc/victim3.txt", "victim3.txt"},
	} {
		t.Run("flattened="+tc.sent, func(t *testing.T) {
			w := doUpload(t, handler, "/files/upload?path=.", tc.sent, []byte("inside"))
			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
			}
			if _, err := os.Stat(filepath.Join(workspace, tc.base)); err != nil {
				t.Fatalf("file must land at the workspace root: %v", err)
			}
		})
	}

	if _, err := os.Stat(outside); err == nil {
		t.Fatalf("upload escaped the workspace to %s", outside)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(workspace), "victim1.txt")); err == nil {
		t.Fatal("an upload escaped the workspace")
	}
}

func TestFilesUploadDoesNotOverwrite(t *testing.T) {
	cfg := newTestConfig(t)
	workspace := cfg.WorkspaceDir
	if err := os.WriteFile(filepath.Join(workspace, "keep.txt"), []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	w := doUpload(t, handler, "/files/upload?path=.", "keep.txt", []byte("replacement"))
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", w.Code, w.Body.String())
	}
	data, err := os.ReadFile(filepath.Join(workspace, "keep.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "original" {
		t.Fatalf("existing file was modified: %q", string(data))
	}
}

func TestFilesUploadHonoursRootParam(t *testing.T) {
	cfg := newTestConfig(t)
	other := t.TempDir()
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	target := "/files/upload?path=.&root=" + other
	w := doUpload(t, handler, target, "custom.txt", []byte("cs"))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(other, "custom.txt")); err != nil {
		t.Fatalf("file not written under root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, "custom.txt")); err == nil {
		t.Fatal("root was ignored: file landed in the default workspace")
	}
}

// TestFilesUploadAcceptsNamesContainingEscape guards the reason uploadTargetExists
// lists the parent directory instead of calling Stat: workspacefs rewrites any
// error whose message contains "escape"/"outside" into a path-escape error, and
// the message embeds the file name. A Stat-based existence check would therefore
// reject a first upload of "escape.txt" or "outside.md" with 403.
func TestFilesUploadAcceptsNamesContainingEscape(t *testing.T) {
	cfg := newTestConfig(t)
	workspace := cfg.WorkspaceDir
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	for _, name := range []string{"escape.txt", "outside-notes.md", "escaping.log"} {
		t.Run(name, func(t *testing.T) {
			w := doUpload(t, handler, "/files/upload?path=.", name, []byte("body"))
			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
			}
			if _, err := os.Stat(filepath.Join(workspace, name)); err != nil {
				t.Fatalf("file not written: %v", err)
			}
		})
	}
}

func TestFilesUploadRequiresFileField(t *testing.T) {
	cfg := newTestConfig(t)
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err := writer.WriteField("not_a_file", "value"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/files/upload?path=.", &buf)
	r.Header.Set("Content-Type", writer.FormDataContentType())
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestFilesUploadRejectsOversizeFile(t *testing.T) {
	cfg := newTestConfig(t)
	workspace := cfg.WorkspaceDir
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	// One byte over the per-file cap: rejected on the declared part size, before
	// the body is buffered into a file.
	oversize := bytes.Repeat([]byte("a"), int(maxUploadFileBytes)+1)
	w := doUpload(t, handler, "/files/upload?path=.", "big.bin", oversize)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(workspace, "big.bin")); err == nil {
		t.Fatal("an oversized upload must not be written")
	}
}

func TestFilesUploadRejectsOversizeRequest(t *testing.T) {
	cfg := newTestConfig(t)
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	// Larger than the whole-request cap, so MaxBytesReader trips during parsing.
	oversize := bytes.Repeat([]byte("a"), int(maxUploadRequestBytes)+1024)
	w := doUpload(t, handler, "/files/upload?path=.", "huge.bin", oversize)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d: %s", w.Code, w.Body.String())
	}
}

func TestReadUploadLimited(t *testing.T) {
	data, err := readUploadLimited(strings.NewReader("abc"), 3)
	if err != nil || string(data) != "abc" {
		t.Fatalf("exactly at the limit must pass: %q err=%v", string(data), err)
	}
	if _, err := readUploadLimited(strings.NewReader("abcd"), 3); err != errUploadTooLarge {
		t.Fatalf("expected errUploadTooLarge, got %v", err)
	}
}

func TestIsRequestTooLarge(t *testing.T) {
	limited := http.MaxBytesReader(httptest.NewRecorder(), io.NopCloser(strings.NewReader("xx")), 1)
	_, err := io.ReadAll(limited)
	if err == nil {
		t.Fatal("expected a too-large error")
	}
	if !isRequestTooLarge(err) {
		t.Fatalf("MaxBytesReader error not recognised: %v", err)
	}
	if isRequestTooLarge(io.ErrUnexpectedEOF) {
		t.Fatal("a plain parse error must not be reported as 413")
	}
}

// TestFilesUploadThroughCenterLocalProxy checks the relay URL shape the Web UI
// emits: /api/control/nodes/{id}/proxy/files/upload is stripped back to
// /files/upload and served in-process for a local node.
func TestFilesUploadThroughCenterLocalProxy(t *testing.T) {
	cfg := newTestConfig(t)
	workspace := cfg.WorkspaceDir
	manager := newTestManager(t, cfg)
	api := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	const selfID = "self-node"
	// A self-node proxy serves in-process: no hub and no relay hop are involved.
	proxy := relay.NewProxyHandler(nil, nil)
	proxy.SetLocalHandler(selfID, api)
	handler := NewBridgeProxyHandler(proxy, nil, func(nodeID string) bool { return nodeID == selfID })

	target := "/control/nodes/" + selfID + "/proxy/files/upload?path=uploaded&token="
	if err := os.MkdirAll(filepath.Join(workspace, "uploaded"), 0755); err != nil {
		t.Fatal(err)
	}
	w := doUpload(t, handler, target, "relay.txt", []byte("via relay"))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	data, err := os.ReadFile(filepath.Join(workspace, "uploaded", "relay.txt"))
	if err != nil {
		t.Fatalf("read relayed upload: %v", err)
	}
	if string(data) != "via relay" {
		t.Fatalf("content = %q", string(data))
	}
}

// TestFilesUploadThroughCenterBridge covers the remote-node leg: the center
// bridge must forward the multipart body byte-for-byte with its Content-Type
// boundary, so the target node can parse it.
func TestFilesUploadThroughCenterBridge(t *testing.T) {
	cfg := newTestConfig(t)
	workspace := cfg.WorkspaceDir
	manager := newTestManager(t, cfg)
	api := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	const remoteID = "remote-node"
	var (
		gotPath        string
		gotContentType string
		gotAuth        string
	)
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		gotAuth = r.Header.Get("Authorization")
		rest := strings.TrimPrefix(r.URL.Path, "/api/control/nodes/"+remoteID+"/proxy")
		clone := r.Clone(r.Context())
		clone.URL.Path = rest
		clone.RequestURI = ""
		api.ServeHTTP(w, clone)
	}))
	t.Cleanup(node.Close)

	bridge := NewCenterBridge(node.URL, "tok_center")
	bridge.Client = node.Client()
	handler := NewBridgeProxyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected local serving of %s", r.URL.Path)
		http.Error(w, "local", http.StatusTeapot)
	}), bridge, func(string) bool { return false })

	target := "/control/nodes/" + remoteID + "/proxy/files/upload?path=.&root=&token=tok_center"
	w := doUpload(t, handler, target, "remote.txt", []byte("remote bytes"))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if gotPath != "/api/control/nodes/"+remoteID+"/proxy/files/upload" {
		t.Fatalf("center saw path %q", gotPath)
	}
	if !strings.HasPrefix(gotContentType, "multipart/form-data; boundary=") {
		t.Fatalf("boundary lost in the bridge hop: Content-Type=%q", gotContentType)
	}
	if gotAuth != "Bearer tok_center" {
		t.Fatalf("bridge auth header = %q", gotAuth)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "remote.txt"))
	if err != nil {
		t.Fatalf("read bridged upload: %v", err)
	}
	if string(data) != "remote bytes" {
		t.Fatalf("content = %q", string(data))
	}
	var resp struct {
		Path string `json:"path"`
		Size int    `json:"size"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode bridge response: %v", err)
	}
	if resp.Path != "remote.txt" || resp.Size != len("remote bytes") {
		t.Fatalf("bridge response %+v (size field must survive the hop)", resp)
	}
}
