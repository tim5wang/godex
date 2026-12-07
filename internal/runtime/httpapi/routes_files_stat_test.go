package httpapi

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// statResp mirrors the documented shape of GET /files/stat so a rename or a
// dropped field is a test failure rather than a silently broken tooltip.
type statResp struct {
	Path     string `json:"path"`
	IsDir    bool   `json:"isDir"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
}

func statFile(t *testing.T, handler http.Handler, query string) statResp {
	t.Helper()
	r := httptest.NewRequest("GET", "/files/stat?"+query, nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp statResp
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return resp
}

func TestFilesStatFile(t *testing.T) {
	cfg := newTestConfig(t)
	workspace := cfg.WorkspaceDir
	const content = "hello world"
	if err := os.WriteFile(filepath.Join(workspace, "hello.txt"), []byte(content), 0644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	resp := statFile(t, handler, "path=hello.txt")

	if resp.Path != "hello.txt" {
		t.Errorf("path = %q, want hello.txt", resp.Path)
	}
	if resp.IsDir {
		t.Error("isDir = true, want false for a regular file")
	}
	if resp.Size != int64(len(content)) {
		t.Errorf("size = %d, want %d", resp.Size, len(content))
	}
	// The tooltip renders this as a local time, so the wire format must be an
	// absolute, zone-qualified instant rather than a server-local bare string.
	parsed, err := time.Parse(time.RFC3339, resp.Modified)
	if err != nil {
		t.Fatalf("modified %q is not RFC3339: %v", resp.Modified, err)
	}
	if !strings.HasSuffix(resp.Modified, "Z") {
		t.Errorf("modified %q must be UTC (trailing Z)", resp.Modified)
	}
	if parsed.IsZero() {
		t.Error("modified must not be the zero time")
	}
}

func TestFilesStatDir(t *testing.T) {
	cfg := newTestConfig(t)
	workspace := cfg.WorkspaceDir
	if err := os.MkdirAll(filepath.Join(workspace, "sub"), 0755); err != nil {
		t.Fatalf("seed: %v", err)
	}
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	resp := statFile(t, handler, "path=sub")

	if !resp.IsDir {
		t.Error("isDir = false, want true for a directory")
	}
	if _, err := time.Parse(time.RFC3339, resp.Modified); err != nil {
		t.Fatalf("modified %q is not RFC3339: %v", resp.Modified, err)
	}
}

func TestFilesStatCustomRoot(t *testing.T) {
	cfg := newTestConfig(t)
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "custom.txt"), []byte("cs"), 0644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	// The tree passes the workspace root it is browsing, so stat must resolve
	// against the same root list/read do rather than the configured workspace.
	resp := statFile(t, handler, "path=custom.txt&root="+other)

	if resp.Size != 2 {
		t.Errorf("size = %d, want 2", resp.Size)
	}
	if resp.IsDir {
		t.Error("isDir = true, want false")
	}
}

func TestFilesStatRequiresPath(t *testing.T) {
	cfg := newTestConfig(t)
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	r := httptest.NewRequest("GET", "/files/stat", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestFilesStatNotFound(t *testing.T) {
	cfg := newTestConfig(t)
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	r := httptest.NewRequest("GET", "/files/stat?path=nosuch.txt", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	// The UI treats any failure as "show the path only", but a missing entry is
	// still a 404 and not a 500, so a deleted file does not look like a server bug.
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", w.Code, w.Body.String())
	}
}

func TestFilesStatEscape(t *testing.T) {
	cfg := newTestConfig(t)
	manager := newTestManager(t, cfg)
	handler := NewHandlerWithRuntime(manager, nil, nil, nil, nil, nil, nil, nil)

	r := httptest.NewRequest("GET", "/files/stat?path=../../../etc/passwd", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if w.Code != http.StatusForbidden && w.Code != http.StatusNotFound {
		t.Fatalf("expected 403 or 404 for path escape, got %d: %s", w.Code, w.Body.String())
	}
}

// TestFilesListDoesNotStatEntries is the guard for the performance property the
// hover tooltip must not undo.
//
// /files/list deliberately returns only name/isDir. Adding a size/mtime for the
// tooltip would look harmless and would re-introduce one stat per entry, which
// on a large directory (and especially over SSH/SFTP, where every stat is a
// remote round-trip) is what made folder expansion feel stuck. A behavioural
// test cannot see this — an unstatted list returns the same JSON — so the
// handler's SOURCE is inspected for any per-entry metadata call.
func TestFilesListDoesNotStatEntries(t *testing.T) {
	_, currentFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path")
	}
	sourcePath := filepath.Join(filepath.Dir(currentFile), "routes_files.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, sourcePath, nil, 0)
	if err != nil {
		t.Fatalf("parse routes_files.go: %v", err)
	}

	var listHandler ast.Node
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Handle" {
			return true
		}
		literal, ok := call.Args[0].(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		if strings.Trim(literal.Value, `"`) != "GET /files/list" {
			return true
		}
		listHandler = call.Args[1]
		return false
	})
	if listHandler == nil {
		t.Fatal(`handler for "GET /files/list" not found in routes_files.go`)
	}

	var offenders []string
	ast.Inspect(listHandler, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		// DirEntry.Info() and FS.Stat() are the two ways to pay a per-entry stat;
		// .Size()/.ModTime() are only reachable through one of them.
		if selector.Sel.Name != "Info" && selector.Sel.Name != "Stat" {
			return true
		}
		position := fset.Position(call.Pos())
		offenders = append(offenders, position.String())
		return true
	})
	if len(offenders) > 0 {
		t.Fatalf("GET /files/list must not stat entries (use GET /files/stat lazily instead); found metadata calls at: %s",
			strings.Join(offenders, ", "))
	}
}
