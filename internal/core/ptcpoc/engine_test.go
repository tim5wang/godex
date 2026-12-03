package ptcpoc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/toolruntime"
	"github.com/tim5wang/godex/internal/tools"
)

// newTestHandler registers the production read-only tools against a temp
// workspace, exactly as the host would. Nothing here is a POC reimplementation:
// the tools and the runtime are the real ones.
func newTestHandler(t *testing.T) (*toolruntime.ToolHandler, string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write("alpha.txt", "alpha line\n")
	write("pkg/beta.go", "package pkg\n\nfunc Beta() {}\n")

	h := toolruntime.NewToolHandler()
	h.RegisterWithMeta(tools.NewReadFileTool(dir), toolruntime.ToolMeta{Bundle: "core_code", DefaultActive: true})
	h.RegisterWithMeta(tools.NewGrepTool(dir), toolruntime.ToolMeta{Bundle: "core_code", DefaultActive: true})
	h.RegisterWithMeta(tools.NewFindTool(dir), toolruntime.ToolMeta{Bundle: "core_code", DefaultActive: true})
	h.RegisterWithMeta(tools.NewLsTool(dir), toolruntime.ToolMeta{Bundle: "core_code", DefaultActive: true})
	h.RegisterWithMeta(tools.NewGlobTool(dir, 100), toolruntime.ToolMeta{Bundle: "core_code", DefaultActive: true})
	h.ActivateDefaults()
	return h, dir
}

func mustEngine(t *testing.T, inv Invoker, opts RunOptions) *Engine {
	t.Helper()
	e, err := New(inv, opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

// The core claim under test: N tool calls inside one script need only one host
// round-trip, and all four read-only tools are reachable.
func TestRunAggregatesMultipleReadOnlyToolsInOneCall(t *testing.T) {
	h, _ := newTestHandler(t)
	e := mustEngine(t, h, RunOptions{})

	script := `
const a = tools.read_file({path: "alpha.txt"});
const b = tools.read_file({path: "pkg/beta.go"});
const c = tools.grep({pattern: "Beta", path: "."});
const d = tools.find({pattern: "**/*.go"});
const e = tools.ls({path: "."});
return {
  alpha: a.output.trim(),
  betaHasFunc: b.output.includes("func Beta"),
  grepOK: c.ok && c.output.includes("Beta"),
  found: d.ok,
  listed: e.ok,
};`

	res, err := e.Run(context.Background(), script)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.OK {
		t.Fatalf("script failed: %s", res.Error)
	}
	if res.CallsTotal != 5 {
		t.Fatalf("expected 5 in-script tool calls, got %d", res.CallsTotal)
	}
	if res.CallsFailed != 0 {
		t.Fatalf("expected no failed calls, got %d: %+v", res.CallsFailed, res.Calls)
	}
	got, ok := res.Result.(map[string]any)
	if !ok {
		t.Fatalf("expected object result, got %T", res.Result)
	}
	if got["alpha"] != "1\talpha line" && !strings.Contains(toStr(got["alpha"]), "alpha line") {
		t.Fatalf("unexpected alpha content: %#v", got["alpha"])
	}
	if got["betaHasFunc"] != true {
		t.Fatalf("expected betaHasFunc true, got %#v", got["betaHasFunc"])
	}
	for _, want := range []string{"grepOK", "found", "listed"} {
		if got[want] != true {
			t.Fatalf("expected %s true, got %#v", want, got[want])
		}
	}
}

func toStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// Tool failures must come back as values the script can branch on, not as an
// aborted run — otherwise a single miss kills a 10-call exploration.
func TestToolErrorReturnsValueAndScriptContinues(t *testing.T) {
	h, _ := newTestHandler(t)
	e := mustEngine(t, h, RunOptions{})

	res, err := e.Run(context.Background(), `
const missing = tools.read_file({path: "does/not/exist.txt"});
if (missing.ok !== false) throw new Error("expected ok:false");
const next = tools.read_file({path: "alpha.txt"});
return {err: missing.error.length > 0, recovered: next.ok};`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.OK {
		t.Fatalf("script should survive a tool error: %s", res.Error)
	}
	if res.CallsFailed != 1 || res.CallsTotal != 2 {
		t.Fatalf("expected 1 failure of 2 calls, got %d/%d", res.CallsFailed, res.CallsTotal)
	}
	got := res.Result.(map[string]any)
	if got["err"] != true || got["recovered"] != true {
		t.Fatalf("unexpected result: %#v", got)
	}
}

// Aborting on a budget breach is deliberate: silently returning partial data
// would let the model believe it saw the whole corpus.
func TestCallBudgetAbortsScript(t *testing.T) {
	h, _ := newTestHandler(t)
	e := mustEngine(t, h, RunOptions{MaxCalls: 2})

	res, err := e.Run(context.Background(), `
for (let i = 0; i < 5; i++) tools.read_file({path: "alpha.txt"});
return "done";`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.OK {
		t.Fatal("expected abort, got success")
	}
	if !strings.Contains(res.Error, "call budget exceeded") {
		t.Fatalf("expected budget error, got %q", res.Error)
	}
	if res.CallsTotal != 2 {
		t.Fatalf("expected exactly 2 calls executed, got %d", res.CallsTotal)
	}
}

func TestOutputTruncationIsMarked(t *testing.T) {
	h, _ := newTestHandler(t)
	e := mustEngine(t, h, RunOptions{MaxCallBytes: 16})

	res, err := e.Run(context.Background(), `
const r = tools.read_file({path: "pkg/beta.go"});
return {truncated: r.truncated, bytes: r.bytes, hasMarker: r.output.includes("[truncated")};`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.OK {
		t.Fatalf("script failed: %s", res.Error)
	}
	got := res.Result.(map[string]any)
	if got["truncated"] != true || got["hasMarker"] != true {
		t.Fatalf("expected marked truncation, got %#v", got)
	}
	if n, _ := got["bytes"].(int64); n > 40 {
		t.Fatalf("clamped output too large: %d", n)
	}
}

func TestWriteToolsAreNotReachable(t *testing.T) {
	h, dir := newTestHandler(t)
	// Even if a write tool were registered, the sandbox must not expose it.
	h.RegisterWithMeta(tools.NewWriteFileTool(dir), toolruntime.ToolMeta{Bundle: "core_code", DefaultActive: true})
	e := mustEngine(t, h, RunOptions{})

	res, err := e.Run(context.Background(), `return typeof tools.write_file;`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.OK {
		t.Fatalf("script failed: %s", res.Error)
	}
	if res.Result != "undefined" {
		t.Fatalf("write_file must not be exposed to scripts, got %#v", res.Result)
	}
}

// The allowlist alone is not enough: the host declaration is the source of
// truth. A tool that stops being declared read-only must fail the call. The
// refusal surfaces as a per-call error value (same channel as a missing file),
// so the script sees it but cannot bypass it, and the tool body never runs.
func TestHostReadOnlyDeclarationIsEnforced(t *testing.T) {
	e := mustEngine(t, &notReadOnlyInvoker{}, RunOptions{})
	res, err := e.Run(context.Background(), `
const r = tools.grep({pattern: "x"});
return {ok: r.ok, sawError: String(r.error).length > 0};`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.OK {
		t.Fatalf("script should observe the refusal, got: %s", res.Error)
	}
	if res.CallsTotal != 1 || res.CallsFailed != 1 {
		t.Fatalf("expected 1 failing call, got %d/%d", res.CallsFailed, res.CallsTotal)
	}
	if !strings.Contains(res.Calls[0].Error, "not declared safe for parallel reads") {
		t.Fatalf("unexpected call error: %q", res.Calls[0].Error)
	}
	got := res.Result.(map[string]any)
	if got["ok"] != false || got["sawError"] != true {
		t.Fatalf("unexpected result: %#v", got)
	}
}

func TestRunTimeoutInterruptsScript(t *testing.T) {
	h, _ := newTestHandler(t)
	e := mustEngine(t, h, RunOptions{Timeout: 200 * time.Millisecond})

	res, err := e.Run(context.Background(), `while (true) {}`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.OK {
		t.Fatal("expected timeout")
	}
	if !strings.Contains(res.Error, "exceeded") {
		t.Fatalf("unexpected error: %q", res.Error)
	}
}

func TestNewRequiresInvoker(t *testing.T) {
	if _, err := New(nil, RunOptions{}); err == nil {
		t.Fatal("expected error for nil invoker")
	}
}

// ---- fakes ----

// notReadOnlyInvoker mimics a handler that refuses the read-only gate, which is
// what a real handler does for any tool not declared ParallelReadOnly.
type notReadOnlyInvoker struct{}

func (notReadOnlyInvoker) Handle(context.Context, string, map[string]interface{}) (string, error) {
	return "", errors.New("should not be called")
}

func (notReadOnlyInvoker) PrepareReadOnlyResult(context.Context, string, map[string]interface{}) (func(context.Context) (toolruntime.ToolResult, error), error) {
	return nil, errors.New(`tool "grep" is not declared safe for parallel reads`)
}

// Guarantee the production handler still satisfies the narrow interfaces.
var _ Invoker = (*toolruntime.ToolHandler)(nil)
var _ readOnlyPreparer = (*toolruntime.ToolHandler)(nil)

// Concurrent runs must not share state (a real host serves several sessions).
func TestEngineIsReusableAcrossConcurrentRuns(t *testing.T) {
	h, _ := newTestHandler(t)
	e := mustEngine(t, h, RunOptions{})

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := e.Run(context.Background(), `
const a = tools.read_file({path: "alpha.txt"});
const b = tools.ls({path: "."});
if (!a.ok || !b.ok) throw new Error("call failed");
return a.output.includes("alpha");`)
			if err != nil {
				errs <- err
				return
			}
			if !res.OK {
				errs <- errors.New(res.Error)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent run failed: %v", err)
	}
}

func TestClampStringKeepsRuneBoundary(t *testing.T) {
	text := strings.Repeat("中", 10) // 3 bytes each
	got, truncated := clampString(text, 10)
	if !truncated {
		t.Fatal("expected truncation")
	}
	if !utf8ValidPrefix(got) {
		t.Fatalf("clamp broke rune boundary: %q", got)
	}
	if !strings.Contains(got, "[truncated ") || strings.Contains(got, "[truncated 0 bytes]") {
		t.Fatalf("missing or bogus marker: %q", got)
	}
}

func utf8ValidPrefix(s string) bool {
	for _, r := range s {
		if r == '\uFFFD' {
			return false
		}
	}
	return true
}
