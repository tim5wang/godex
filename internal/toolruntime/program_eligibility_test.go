package toolruntime

import (
	"context"
	"strings"
	"testing"
)

// newEligibilityTool builds a minimal typed tool with an explicit declaration, so
// the tests below exercise the gate instead of a tool's own behavior.
func newEligibilityTool(t *testing.T, name string, readOnly bool, eligibility ToolCallEligibility) Tool {
	t.Helper()
	spec := NewToolSpec(name, name+" description", map[string]interface{}{
		"type":       "object",
		"properties": map[string]interface{}{"pattern": map[string]string{"type": "string"}},
	}, nil)
	spec.ParallelReadOnly = readOnly
	spec.CallEligibility = eligibility
	return NewTypedTool(spec, func(context.Context, map[string]interface{}) (ToolResult, error) {
		return ToolResult{Text: "ran"}, nil
	})
}

// The default must stay "direct": adding the program channel may never silently
// widen an existing tool's surface.
func TestDefaultCallEligibilityIsDirect(t *testing.T) {
	h := NewToolHandler()
	h.RegisterWithMeta(newEligibilityTool(t, "read_file", true, ""), ToolMeta{DefaultActive: true})
	h.ActivateDefaults()

	if _, err := h.PrepareProgramReadOnlyResult(context.Background(), "read_file", nil); err == nil {
		t.Fatal("a tool with no eligibility declaration must not be callable from a program")
	} else if !strings.Contains(err.Error(), "not declared callable from a program") {
		t.Fatalf("unexpected error: %v", err)
	}
	// Direct calls keep working.
	if body, err := h.PrepareResult(context.Background(), "read_file", nil); body == nil || err != nil {
		t.Fatalf("direct call must still work: %v", err)
	}
}

// A program-eligible read-only tool is reachable from a program and from a direct
// call ("both").
func TestBothEligibilityAllowsDirectAndProgram(t *testing.T) {
	h := NewToolHandler()
	h.RegisterWithMeta(newEligibilityTool(t, "read_file", true, EligibilityBoth), ToolMeta{DefaultActive: true})
	h.ActivateDefaults()

	if body, err := h.PrepareProgramReadOnlyResult(context.Background(), "read_file", nil); body == nil || err != nil {
		t.Fatalf("program call must be allowed: %v", err)
	}
	if body, err := h.PrepareResult(context.Background(), "read_file", nil); body == nil || err != nil {
		t.Fatalf("direct call must be allowed: %v", err)
	}
	if body, err := h.PrepareReadOnlyResult(context.Background(), "read_file", nil); body == nil || err != nil {
		t.Fatalf("parallel read must still be allowed: %v", err)
	}
}

// Program-only tools are callable from a script but not directly by the model, and
// they must not be advertised in the model-facing schema list at all.
func TestProgramOnlyToolIsHiddenFromModelSchemas(t *testing.T) {
	h := NewToolHandler()
	h.RegisterWithMeta(newEligibilityTool(t, "program_tool", true, EligibilityProgram), ToolMeta{DefaultActive: true})
	h.RegisterWithMeta(newEligibilityTool(t, "read_file", true, EligibilityBoth), ToolMeta{DefaultActive: true})
	h.ActivateDefaults()

	if body, err := h.PrepareProgramReadOnlyResult(context.Background(), "program_tool", nil); body == nil || err != nil {
		t.Fatalf("program-only tool must be callable from a program: %v", err)
	}
	if _, err := h.PrepareResult(context.Background(), "program_tool", nil); err == nil {
		t.Fatal("a program-only tool must not be directly callable")
	} else if !strings.Contains(err.Error(), "program-only") {
		t.Fatalf("unexpected error: %v", err)
	}

	names := map[string]bool{}
	for _, schema := range h.ActiveSchemas() {
		names[schema.Name] = true
	}
	if names["program_tool"] {
		t.Fatal("a program-only tool must not appear in the model-facing schema list")
	}
	if !names["read_file"] {
		t.Fatal("a both-eligible tool must stay visible to the model")
	}
}

// Program eligibility is not a substitute for the read-only declaration: a write
// tool marked program-eligible is still refused, because both gates must pass.
func TestProgramCallStillRequiresReadOnlyDeclaration(t *testing.T) {
	h := NewToolHandler()
	// Write tool, incorrectly marked program-eligible. The read-only gate is the
	// second half of the pair and must still reject it.
	h.RegisterWithMeta(newEligibilityTool(t, "write_file", false, EligibilityBoth), ToolMeta{DefaultActive: true})
	h.ActivateDefaults()

	if _, err := h.PrepareProgramReadOnlyResult(context.Background(), "write_file", nil); err == nil {
		t.Fatal("a non-read-only tool must not be callable from a program")
	} else if !strings.Contains(err.Error(), "not declared safe for parallel reads") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// ProgramEligible is the surface hint the PTC tool uses to describe itself, so it
// must agree with the gate on declarations. It intentionally ignores activation
// state (the ptc tool is registered before defaults are activated, and the
// description is built then), so the activation cases are checked against the gate
// instead.
func TestProgramEligibleMatchesTheGate(t *testing.T) {
	h := NewToolHandler()
	h.RegisterWithMeta(newEligibilityTool(t, "read_file", true, EligibilityBoth), ToolMeta{DefaultActive: true})
	h.RegisterWithMeta(newEligibilityTool(t, "grep", true, ""), ToolMeta{DefaultActive: true})
	h.RegisterWithMeta(newEligibilityTool(t, "ls", true, EligibilityBoth), ToolMeta{}) // registered, never activated
	h.ActivateDefaults()

	if !h.ProgramEligible("read_file") {
		t.Fatal("a read-only, program-eligible tool must report true")
	}
	if h.ProgramEligible("grep") {
		t.Fatal("a direct-only tool must report false")
	}
	if h.ProgramEligible("does_not_exist") {
		t.Fatal("an unknown tool must report false")
	}
	// Declaration survives activation: the description can be built at
	// registration time without it turning into "no tools available".
	if !h.ProgramEligible("ls") {
		t.Fatal("declaration must be reported even before activation")
	}

	// The hint must not drift from the authoritative gate.
	if _, err := h.PrepareProgramReadOnlyResult(context.Background(), "read_file", nil); err != nil {
		t.Fatalf("hint said eligible but the gate refused: %v", err)
	}
	if _, err := h.PrepareProgramReadOnlyResult(context.Background(), "grep", nil); err == nil {
		t.Fatal("hint said ineligible but the gate allowed it")
	}
	// Activation is still enforced where it matters: an inactive but declared
	// tool is refused at call time.
	if _, err := h.PrepareProgramReadOnlyResult(context.Background(), "ls", nil); err == nil {
		t.Fatal("an inactive tool must not be callable from a program")
	}
}
