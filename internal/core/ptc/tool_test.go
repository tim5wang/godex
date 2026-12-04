package ptc

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/tools"
	"github.com/tim5wang/godex/internal/toolruntime"
)

// newHandler registers the real production read-only tools against a temp
// workspace. Nothing here is a reimplementation: the tool under test drives the
// same handler the agent uses.
func newHandler(t *testing.T) (*toolruntime.ToolHandler, string) {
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
	h.RegisterWithMeta(tools.NewWriteFileTool(dir), toolruntime.ToolMeta{Bundle: "core_code", DefaultActive: true})
	h.ActivateDefaults()
	return h, dir
}

func runPTC(t *testing.T, tool toolruntime.Tool, script string) map[string]any {
	t.Helper()
	out, err := tool.Execute(context.Background(), map[string]interface{}{"script": script})
	if err != nil {
		t.Fatalf("ptc execute: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("ptc output is not JSON (%v): %s", err, out)
	}
	return parsed
}

// The description is the model's only contract, so the isolation guarantees and
// the error semantics must actually be stated there. A model that assumes Node.js
// or persistent state writes a broken first script.
func TestDescriptionStatesIsolationAndErrorSemantics(t *testing.T) {
	h, _ := newHandler(t)
	desc := NewTool(h).Spec().Description

	for _, required := range []string{
		"no state",           // fresh interpreter per run
		"network",            // no network
		"filesystem",         // no filesystem
		"subprocesses",       // no subprocesses
		"Only read-only",     // write tools refused
		"VALUE, not an exception", // error semantics
		"text(",              // emitter
		"read_file",          // concrete surface
	} {
		if !strings.Contains(desc, required) {
			t.Fatalf("description must mention %q, got:\n%s", required, desc)
		}
	}
	// The write tool is registered and active, yet must not be advertised in the
	// script-callable surface list. Naming it in the "refused" sentence is
	// correct and expected; naming it as callable is not.
	const marker = "Tools callable from a script in this session: "
	idx := strings.Index(desc, marker)
	if idx < 0 {
		t.Fatalf("description must list the script-callable tools:\n%s", desc)
	}
	surface := desc[idx+len(marker):]
	if end := strings.Index(surface, "."); end >= 0 {
		surface = surface[:end]
	}
	for _, forbidden := range []string{"write_file", "edit_file", "bash", "background", "node_exec", "ptc"} {
		if strings.Contains(surface, forbidden) {
			t.Fatalf("description advertises %q as script-callable (surface: %s)", forbidden, surface)
		}
	}
	if !strings.Contains(surface, "read_file") {
		t.Fatalf("description must advertise read_file as script-callable (surface: %s)", surface)
	}
}

// End-to-end over the production handler: one model call, several tool calls.
func TestToolFoldsSeveralReadOnlyCallsIntoOneResult(t *testing.T) {
	h, _ := newHandler(t)
	tool := NewTool(h)

	parsed := runPTC(t, tool, `
const a = tools.read_file({path: "alpha.txt"});
const b = tools.read_file({path: "pkg/beta.go"});
const g = tools.grep({pattern: "Beta", path: "."});
text("files:", [a.ok, b.ok, g.ok].filter(Boolean).length);
text("beta_has_func:", String(b.output).includes("func Beta"));`)

	if parsed["ok"] != true {
		t.Fatalf("expected ok:true, got %#v", parsed)
	}
	if got := parsed["calls_total"]; got != float64(3) {
		t.Fatalf("expected 3 nested calls in one host call, got %#v", got)
	}
	if got := parsed["calls_failed"]; got != float64(0) {
		t.Fatalf("expected no failed calls, got %#v", got)
	}
	result, _ := parsed["result"].(string)
	if !strings.Contains(result, "files: 3") || !strings.Contains(result, "beta_has_func: true") {
		t.Fatalf("unexpected emitted summary: %q", result)
	}
}

// Write tools must be unreachable from a script even though they are registered and
// active in the same handler.
func TestWriteToolsAreNotReachableFromTheScript(t *testing.T) {
	h, dir := newHandler(t)
	tool := NewTool(h)

	parsed := runPTC(t, tool, `
const names = ["write_file", "edit_file", "bash", "background", "node_exec"];
return names.filter(n => typeof tools[n] !== "undefined");`)

	if parsed["ok"] != true {
		t.Fatalf("expected ok:true, got %#v", parsed)
	}
	if present, ok := parsed["result"].([]any); ok && len(present) > 0 {
		t.Fatalf("write tools exposed to the sandbox: %v", present)
	}
	// And nothing was written: a script that cannot see the tool cannot create a
	// file through it.
	if _, err := os.Stat(filepath.Join(dir, "pwned.txt")); err == nil {
		t.Fatal("a script must not be able to write files")
	}
}

// A tool error must be a value the script can branch on, so one miss does not kill
// a multi-step exploration.
func TestToolErrorIsAValueNotAnAbort(t *testing.T) {
	h, _ := newHandler(t)
	tool := NewTool(h)

	parsed := runPTC(t, tool, `
const miss = tools.read_file({path: "nope.txt"});
const hit = tools.read_file({path: "alpha.txt"});
text("miss_ok:", miss.ok, "err:", String(miss.error).length > 0, "hit_ok:", hit.ok);`)

	if parsed["ok"] != true {
		t.Fatalf("a tool error must not abort the run: %#v", parsed)
	}
	if parsed["calls_failed"] != float64(1) || parsed["calls_total"] != float64(2) {
		t.Fatalf("expected 1 failure of 2 calls, got %#v/%#v", parsed["calls_failed"], parsed["calls_total"])
	}
	result, _ := parsed["result"].(string)
	if !strings.Contains(result, "miss_ok: false") || !strings.Contains(result, "hit_ok: true") {
		t.Fatalf("unexpected summary: %q", result)
	}
}

// A budget breach is not a data condition: it must abort and be visible, otherwise
// the model believes it saw everything.
func TestCallBudgetBreachAbortsAndIsVisible(t *testing.T) {
	h, _ := newHandler(t)
	tool := NewTool(h)

	parsed := runPTC(t, tool, `for (let i = 0; i < 200; i++) tools.ls({path: "."}); return "done";`)

	if parsed["ok"] != false {
		t.Fatalf("expected failure on budget breach, got %#v", parsed)
	}
	errText, _ := parsed["error"].(string)
	if !strings.Contains(errText, "call budget exceeded") {
		t.Fatalf("expected a budget error, got %q", errText)
	}
}

// The model-supplied timeout is capped so one script cannot occupy a turn.
func TestTimeoutSecondsIsCappedAndApplied(t *testing.T) {
	h, _ := newHandler(t)
	tool := NewTool(h)

	// Far above the cap: it must be clamped rather than rejected, and the run must
	// still finish normally.
	out, err := tool.Execute(context.Background(), map[string]interface{}{
		"script":          `return 1;`,
		"timeout_seconds": 100000,
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !strings.Contains(out, `"ok":true`) {
		t.Fatalf("expected success, got %s", out)
	}

	// A tiny timeout must actually interrupt a spinning script.
	_, err = tool.Execute(context.Background(), map[string]interface{}{
		"script":          `while (true) {}`,
		"timeout_seconds": 1,
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
}

// An empty script is a caller mistake, not a script failure.
func TestEmptyScriptIsRejected(t *testing.T) {
	h, _ := newHandler(t)
	if _, err := NewTool(h).Execute(context.Background(), map[string]interface{}{"script": "   "}); err == nil {
		t.Fatal("expected an error for an empty script")
	}
}

// The tool itself must never be script-callable: nesting PTC inside PTC would
// multiply the budget and the attack surface.
func TestPTCIsNotScriptCallable(t *testing.T) {
	h, _ := newHandler(t)
	tool := NewTool(h)
	if !tool.Spec().CallEligibility.AllowsDirect() {
		t.Fatal("ptc must be directly callable by the model")
	}
	if tool.Spec().CallEligibility.AllowsProgram() {
		t.Fatal("ptc must not be callable from inside a script")
	}
	if h.ProgramEligible(ToolName) {
		t.Fatal("ptc must never report itself program-eligible")
	}
}
