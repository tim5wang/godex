package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/core/ptc"
	"github.com/tim5wang/godex/internal/tools"
)

// TestPTCBundleIsRegisteredButOffByDefault is the wiring guard for the opt-in
// contract: the tool must exist (otherwise the bundle cannot offer it), must be
// discoverable and activatable through tool_exchange, and must NOT be callable
// before that activation. A PTC layer that shows up by default would add an
// interpreter between the model and every session's tools without consent.
func TestPTCBundleIsRegisteredButOffByDefault(t *testing.T) {
	a := newTestAgent(t, 4096)
	a.RegisterTools()

	if a.toolHandler.Get(ptc.ToolName) == nil {
		t.Fatal("the ptc tool must be registered so its bundle can offer it")
	}
	if !catalogContainsTool(a.ToolCatalog(), ptc.Bundle, ptc.ToolName) {
		t.Fatalf("ptc must belong to the %q bundle, got %+v", ptc.Bundle, a.ToolCatalog().Bundles)
	}
	if a.toolHandler.IsActive(ptc.ToolName) {
		t.Fatal("ptc must NOT be active before its bundle is enabled")
	}
	// An inactive tool must be unreachable, and the refusal must come from the
	// active-registration check, not from the tool body.
	if _, err := a.toolHandler.Handle(context.Background(), ptc.ToolName, map[string]interface{}{
		"script": `return 1;`,
	}); err == nil {
		t.Fatal("an inactive ptc tool must not be callable")
	}
	// And it must be absent from the model-facing schema list.
	for _, schema := range a.toolHandler.ActiveSchemas() {
		if schema.Name == ptc.ToolName {
			t.Fatal("an inactive ptc tool must not be advertised to the model")
		}
	}
}

// Activation through tool_exchange is the only intended path, and after it the
// tool must actually run a script against the session's real read-only tools.
func TestPTCIsDiscoverableAndUsableAfterToolExchange(t *testing.T) {
	a := newTestAgent(t, 4096)
	a.RegisterTools()

	exchange := tools.NewToolExchangeTool(a.toolHandler)
	for _, query := range []string{"程序化工具调用", "ptc", "programmatic tool calling"} {
		out, err := exchange.Execute(context.Background(), map[string]interface{}{"query": query})
		if err != nil {
			t.Fatalf("tool_exchange query %q: %v", query, err)
		}
		var parsed struct {
			Recommended []struct {
				Name string `json:"name"`
			} `json:"recommended_bundles"`
		}
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("unmarshal %q result: %v", query, err)
		}
		found := false
		for _, rec := range parsed.Recommended {
			if rec.Name == ptc.Bundle {
				found = true
			}
		}
		if !found {
			t.Fatalf("query %q did not recommend %q: %s", query, ptc.Bundle, out)
		}
	}

	if _, err := exchange.Execute(context.Background(), map[string]interface{}{
		"enable_bundles": []interface{}{ptc.Bundle},
	}); err != nil {
		t.Fatalf("enable ptc bundle: %v", err)
	}
	if !a.toolHandler.IsActive(ptc.ToolName) {
		t.Fatal("ptc must be active after tool_exchange enables its bundle")
	}

	// Activating PTC must not have activated any write tool as a side effect.
	for _, writeTool := range []string{"bash", "write_file", "edit_file", "node_exec"} {
		if a.toolHandler.ProgramEligible(writeTool) {
			t.Fatalf("write tool %q must never be program-eligible", writeTool)
		}
	}

	out, err := a.toolHandler.Handle(context.Background(), ptc.ToolName, map[string]interface{}{
		"script": `const r = tools.ls({path: "."}); text("ls_ok:", r.ok);`,
	})
	if err != nil {
		t.Fatalf("ptc run after activation: %v", err)
	}
	if !strings.Contains(out, `"ok":true`) || !strings.Contains(out, "ls_ok:") {
		t.Fatalf("unexpected ptc output: %s", out)
	}
}

// TestPTCDescriptionListsTheRealSurface pins the model-facing promise: the
// description must name exactly the tools a script can actually reach. It is
// built at registration time, before default tools are activated, so this also
// guards against the surface rendering as "none" — a wrong description here
// would steer the model away from using PTC at all.
func TestPTCDescriptionListsTheRealSurface(t *testing.T) {
	a := newTestAgent(t, 4096)
	a.RegisterTools()

	spec := a.toolHandler.Get(ptc.ToolName).Spec()
	const marker = "Tools callable from a script in this session: "
	idx := strings.Index(spec.Description, marker)
	if idx < 0 {
		t.Fatalf("description must list the script-callable surface:\n%s", spec.Description)
	}
	surface := spec.Description[idx+len(marker):]
	if end := strings.Index(surface, "."); end >= 0 {
		surface = surface[:end]
	}

	for _, want := range []string{"read_file", "grep", "find", "ls"} {
		if !strings.Contains(surface, want) {
			t.Fatalf("description omits declared read-only tool %q (surface: %s)", want, surface)
		}
	}
	// glob is in the engine allowlist but has no ParallelReadOnly declaration, so
	// it must NOT be advertised. Write tools must never appear.
	for _, forbidden := range []string{"glob", "write_file", "edit_file", "bash", "node_exec", "ptc"} {
		if strings.Contains(surface, forbidden) {
			t.Fatalf("description advertises %q as script-callable (surface: %s)", forbidden, surface)
		}
	}
	if strings.Contains(surface, "none") {
		t.Fatalf("surface rendered as empty, which is wrong at registration time: %s", surface)
	}
}

// Only the read-only tools the host declares program-eligible may be reachable
// from a script in a real session. This is the session-level counterpart of the
// package-level gate test.
func TestPTCRunOnlySeesDeclaredReadOnlyTools(t *testing.T) {
	a := newTestAgent(t, 4096)
	a.RegisterTools()
	if _, err := tools.NewToolExchangeTool(a.toolHandler).Execute(context.Background(), map[string]interface{}{
		"enable_bundles": []interface{}{ptc.Bundle},
	}); err != nil {
		t.Fatalf("enable ptc bundle: %v", err)
	}

	out, err := a.toolHandler.Handle(context.Background(), ptc.ToolName, map[string]interface{}{
		"script": `
const readOnly = ["read_file", "grep", "find", "ls"];
const writeTools = ["write_file", "edit_file", "bash", "background", "node_exec", "task", "todo_write"];
const reachable = readOnly.filter(n => typeof tools[n] !== "undefined");
const leaks = writeTools.filter(n => typeof tools[n] !== "undefined");
text("reachable:", reachable.sort().join(","));
text("leaks:", leaks.length);`,
	})
	if err != nil {
		t.Fatalf("ptc run: %v", err)
	}
	if !strings.Contains(out, `"leaks: 0"`) && !strings.Contains(out, "leaks: 0") {
		t.Fatalf("a write tool leaked into the sandbox: %s", out)
	}
	if !strings.Contains(out, "read_file") {
		t.Fatalf("expected the declared read-only tools to be reachable: %s", out)
	}
}
