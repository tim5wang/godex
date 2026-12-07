package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/tools"
)

// The editor's completion route has one job that is easy to get wrong in a way
// nothing else notices: it must NEVER make typing worse. So these tests fix the
// three properties the front end depends on — a missing language server is a
// normal 200 answer with available:false (never an HTTP error), the buffer the
// caller sends is the buffer that reaches the language server, and the client pool
// hands out ONE client per workspace instead of one per request.

// fakeCompletion recods what the route asked for and answers with a fixed outcome.
type fakeCompletion struct {
	outcome completionOutcome
	calls   int
	last    struct {
		workspaceDir string
		filePath     string
		content      string
		line, char   int
		limit        int
	}
}

func (f *fakeCompletion) Complete(_ context.Context, workspaceDir, filePath, content string, line, character, limit int) completionOutcome {
	f.calls++
	f.last.workspaceDir = workspaceDir
	f.last.filePath = filePath
	f.last.content = content
	f.last.line = line
	f.last.char = character
	f.last.limit = limit
	return f.outcome
}

func completionHandler(t *testing.T, cfgWorkspace string, provider fileCompletionProvider) http.Handler {
	t.Helper()
	cfg := newTestConfig(t)
	if cfgWorkspace != "" {
		cfg.WorkspaceDir = cfgWorkspace
	}
	manager := newTestManager(t, cfg)
	return NewHandlerWithDependencies(Dependencies{Config: manager, FileCompletion: provider})
}

func postCompletion(t *testing.T, handler http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/files/completion", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func decodeCompletion(t *testing.T, w *httptest.ResponseRecorder) fileCompletionResponse {
	t.Helper()
	var resp fileCompletionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", w.Body.String(), err)
	}
	return resp
}

// An unavailable language server must be a SUCCESS with available:false. A 5xx (or
// even a 200 with a missing `items`) would turn "gopls is not installed" into a
// visible failure on every keystroke.
func TestFileCompletionUnavailableIsNormalAnswer(t *testing.T) {
	provider := &fakeCompletion{outcome: completionOutcome{Reason: completionReasonNotInstalled, Language: "go"}}
	handler := completionHandler(t, "", provider)

	w := postCompletion(t, handler, `{"path":"main.go","content":"package main\n","line":1,"character":0}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for an unavailable server, got %d: %s", w.Code, w.Body.String())
	}
	resp := decodeCompletion(t, w)
	if resp.Available {
		t.Fatal("available must be false when the provider reports no server")
	}
	if resp.Reason != completionReasonNotInstalled {
		t.Fatalf("expected reason %q, got %q", completionReasonNotInstalled, resp.Reason)
	}
	// `items` must be present and empty, not null: the front end indexes it.
	if resp.Items == nil {
		t.Fatal("items must be [] rather than null")
	}
	if !strings.Contains(w.Body.String(), `"items":[]`) {
		t.Fatalf("expected an empty items array in the body, got %s", w.Body.String())
	}
}

// The whole reason this route exists: the text the editor holds is what the
// language server sees, not whatever is on disk.
func TestFileCompletionForwardsTheCallerBuffer(t *testing.T) {
	provider := &fakeCompletion{outcome: completionOutcome{Available: true, Language: "go"}}
	handler := completionHandler(t, "", provider)

	const buffer = "package main\n\nfunc main() { unsaved := 1; _ = unsav }\n"
	w := postCompletion(t, handler, `{"path":"main.go","content":"package main\n\nfunc main() { unsaved := 1; _ = unsav }\n","line":2,"character":35}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if provider.last.content != buffer {
		t.Fatalf("the request buffer must reach the provider verbatim.\nwant %q\ngot  %q", buffer, provider.last.content)
	}
	if provider.last.line != 2 || provider.last.char != 35 {
		t.Fatalf("position must be forwarded as sent, got line=%d char=%d", provider.last.line, provider.last.char)
	}
	// The provider must be given a resolution of the file against the workspace, so
	// the language server's URIs point at a real location.
	if !strings.HasSuffix(provider.last.filePath, "main.go") || !filepath.IsAbs(provider.last.filePath) {
		t.Fatalf("expected an absolute path ending in main.go, got %q", provider.last.filePath)
	}
	if provider.last.workspaceDir == "" {
		t.Fatal("the provider must receive the workspace directory to root its language server at")
	}
}

func TestFileCompletionRejectsInvalidRequests(t *testing.T) {
	provider := &fakeCompletion{outcome: completionOutcome{Available: true}}
	handler := completionHandler(t, "", provider)

	cases := []struct {
		name string
		body string
	}{
		{"missing path", `{"content":"x","line":0,"character":0}`},
		{"blank path", `{"path":"   ","content":"x","line":0,"character":0}`},
		{"negative line", `{"path":"a.go","content":"x","line":-1,"character":0}`},
		{"negative character", `{"path":"a.go","content":"x","line":0,"character":-5}`},
		{"malformed json", `{"path":`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := postCompletion(t, handler, tc.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
			}
		})
	}
	if provider.calls != 0 {
		t.Fatalf("an invalid request must not reach the provider, got %d calls", provider.calls)
	}
}

// Bounds: a bare prefix can match thousands of symbols, and the buffer can exceed
// what any language server will finish inside the request timeout. Both must be
// capped here rather than bounded by luck.
func TestFileCompletionAppliesLimitAndContentCap(t *testing.T) {
	provider := &fakeCompletion{outcome: completionOutcome{Available: true, Language: "go"}}
	handler := completionHandler(t, "", provider)

	// Default when the caller sends nothing.
	postCompletion(t, handler, `{"path":"a.go","content":"package a","line":0,"character":9}`)
	if provider.last.limit != defaultCompletionLimit {
		t.Fatalf("expected the default limit %d, got %d", defaultCompletionLimit, provider.last.limit)
	}

	// A caller-supplied limit is honoured, but clamped to the ceiling.
	postCompletion(t, handler, `{"path":"a.go","content":"package a","line":0,"character":9,"limit":7}`)
	if provider.last.limit != 7 {
		t.Fatalf("expected the requested limit 7, got %d", provider.last.limit)
	}
	postCompletion(t, handler, `{"path":"a.go","content":"package a","line":0,"character":9,"limit":100000}`)
	if provider.last.limit != maxCompletionLimit {
		t.Fatalf("expected the limit clamped to %d, got %d", maxCompletionLimit, provider.last.limit)
	}

	// An oversized buffer degrades instead of being sent.
	before := provider.calls
	huge := strings.Repeat("x", maxCompletionContentBytes+1)
	w := postCompletion(t, handler, `{"path":"a.go","content":"`+huge+`","line":0,"character":0}`)
	if w.Code != http.StatusOK {
		t.Fatalf("an oversized buffer must not be a request failure, got %d", w.Code)
	}
	if got := decodeCompletion(t, w); got.Available || got.Reason != completionReasonTooLarge {
		t.Fatalf("expected available:false reason %q, got %+v", completionReasonTooLarge, got)
	}
	if provider.calls != before {
		t.Fatal("an oversized buffer must not reach the provider")
	}
}

// The language server runs on this machine, so an SSH workspace has nothing local
// to root it at. Saying so explicitly is what keeps the editor on its local
// sources instead of waiting for a reply that can never come.
func TestFileCompletionSkipsRemoteWorkspace(t *testing.T) {
	provider := &fakeCompletion{outcome: completionOutcome{Available: true}}
	cfg := newTestConfig(t)
	manager := newTestManager(t, cfg)
	// The execution mode must be seeded through the manager: newTestManager builds
	// the live config from its own values, so assigning to cfg afterwards has no
	// effect on what manager.Current() returns.
	if _, err := manager.Update(context.Background(), config.UpdateRequest{Values: map[string]any{
		"tools.execution.mode":       "ssh",
		"tools.execution.ssh_target": "user@host",
	}}); err != nil {
		t.Fatalf("seed ssh execution mode: %v", err)
	}
	if got := manager.Current().Tools.Execution.Mode; got != "ssh" {
		t.Fatalf("expected ssh mode to be applied, got %q", got)
	}
	handler := NewHandlerWithDependencies(Dependencies{Config: manager, FileCompletion: provider})

	w := postCompletion(t, handler, `{"path":"main.go","content":"package main","line":0,"character":5}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if got := decodeCompletion(t, w); got.Available {
		t.Fatal("a remote workspace must not report available:true")
	}
	if provider.calls != 0 {
		t.Fatal("a remote workspace must not start a local language server")
	}
}

// A path outside the workspace (or an escape attempt) is refused the same way:
// unavailable, because the editor cannot act on it either.
func TestFileCompletionRejectsEscapingPath(t *testing.T) {
	provider := &fakeCompletion{outcome: completionOutcome{Available: true}}
	handler := completionHandler(t, "", provider)

	w := postCompletion(t, handler, `{"path":"../../etc/passwd","content":"x","line":0,"character":0}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 (degrade, not error), got %d: %s", w.Code, w.Body.String())
	}
	if got := decodeCompletion(t, w); got.Available {
		t.Fatal("an escaping path must not be reported as available")
	}
	if provider.calls != 0 {
		t.Fatal("an invalid path must not reach the provider")
	}
}

// Items must survive the round trip with the fields the editor maps onto a
// CodeMirror completion (label/detail/insertText/documentation).
func TestFileCompletionReturnsItems(t *testing.T) {
	provider := &fakeCompletion{outcome: completionOutcome{
		Available: true,
		Language:  "go",
		Items: []tools.LSPCompletionItem{
			{Label: "Println", Detail: "func(a ...any) (n int, err error)", InsertText: "Println"},
			{Label: "Sprintf", Documentation: "formats per a format spec"},
		},
	}}
	handler := completionHandler(t, "", provider)

	w := postCompletion(t, handler, `{"path":"a.go","content":"package a","line":0,"character":9}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var raw struct {
		Available bool `json:"available"`
		Items     []struct {
			Label         string `json:"label"`
			Detail        string `json:"detail"`
			InsertText    string `json:"insertText"`
			Documentation string `json:"documentation"`
		} `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !raw.Available || len(raw.Items) != 2 {
		t.Fatalf("expected available with 2 items, got %+v", raw)
	}
	if raw.Items[0].Label != "Println" || raw.Items[0].Detail == "" || raw.Items[0].InsertText != "Println" {
		t.Fatalf("first item lost fields: %+v", raw.Items[0])
	}
	if raw.Items[1].Documentation == "" {
		t.Fatalf("documentation must be forwarded, got %+v", raw.Items[1])
	}
}

// Pool reuse is the property that keeps this feature from spawning a language
// server per keystroke batch. Counting constructor calls is the direct assertion;
// it needs no real gopls because the pool is injected with a fake factory.
func TestLSPClientPoolReusesPerWorkspace(t *testing.T) {
	spawned := map[string]int{}
	pool := &lspClientPool{
		clients: make(map[string]*tools.LSPClient),
		newClient: func(workspace string) *tools.LSPClient {
			spawned[workspace]++
			return tools.NewLSPClient(workspace)
		},
	}

	first := pool.forWorkspace("/ws/a")
	second := pool.forWorkspace("/ws/a")
	if first != second {
		t.Fatal("the same workspace must reuse one client (and therefore one set of server processes)")
	}
	if spawned["/ws/a"] != 1 {
		t.Fatalf("expected exactly one client for /ws/a, got %d", spawned["/ws/a"])
	}

	other := pool.forWorkspace("/ws/b")
	if other == first {
		t.Fatal("different workspaces must not share a client (the server is rooted at one workspace)")
	}
	if spawned["/ws/b"] != 1 {
		t.Fatalf("expected one client for /ws/b, got %d", spawned["/ws/b"])
	}

	// Many requests, still one client.
	for i := 0; i < 25; i++ {
		if pool.forWorkspace("/ws/a") != first {
			t.Fatalf("iteration %d returned a different client", i)
		}
	}
	if spawned["/ws/a"] != 1 {
		t.Fatalf("25 more requests must not create another client, spawned %d", spawned["/ws/a"])
	}

	// And it must be safe under concurrency, which is how HTTP actually calls it.
	done := make(chan *tools.LSPClient, 16)
	for i := 0; i < 16; i++ {
		go func() { done <- pool.forWorkspace("/ws/c") }()
	}
	var want *tools.LSPClient
	for i := 0; i < 16; i++ {
		got := <-done
		if want == nil {
			want = got
		}
		if got != want {
			t.Fatal("concurrent lookups returned different clients for one workspace")
		}
	}
	if spawned["/ws/c"] != 1 {
		t.Fatalf("concurrent lookups must create exactly one client, spawned %d", spawned["/ws/c"])
	}
}

// End-to-end through the REAL provider, without needing any language server: an
// extension no configured server handles must degrade to available:false.
func TestFileCompletionUnsupportedLanguageUsesRealProvider(t *testing.T) {
	workspace := t.TempDir()
	handler := completionHandler(t, workspace, nil) // nil → the real LSP-backed provider
	if err := os.WriteFile(filepath.Join(workspace, "notes.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	w := postCompletion(t, handler, `{"path":"notes.txt","content":"hello","line":0,"character":2}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	resp := decodeCompletion(t, w)
	if resp.Available {
		t.Fatal("a .txt file has no configured language server and must report available:false")
	}
	if resp.Reason != completionReasonUnsupported {
		t.Fatalf("expected reason %q, got %q", completionReasonUnsupported, resp.Reason)
	}
}
