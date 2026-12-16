package toolruntime

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/domain/automation"
	"github.com/tim5wang/godex/internal/platform/stringutil"
)

type fakeTool struct {
	name string
}

func (t fakeTool) Name() string { return t.name }

func (t fakeTool) Description() string { return t.name + " description" }

func (t fakeTool) Spec() ToolSpec {
	return NewToolSpec(t.name, t.Description(), map[string]interface{}{
		"type":       "object",
		"properties": map[string]interface{}{},
	}, nil)
}

func (t fakeTool) Execute(ctx context.Context, args map[string]interface{}) (string, error) {
	return executeToolRuntime(ctx, t, args, nil, nil)
}

func (t fakeTool) prepare(raw map[string]interface{}, sessionCtx automation.SessionContext) (ToolCall, error) {
	return ToolCall{
		Name:            t.name,
		RawInput:        cloneStringAnyMap(raw),
		NormalizedInput: cloneStringAnyMap(raw),
		SessionContext:  sessionCtx.Clone(),
	}, nil
}

func (t fakeTool) refresh(call *ToolCall) error {
	_ = call
	return nil
}

func (t fakeTool) invoke(ctx context.Context, call *ToolCall) (ToolResult, error) {
	_ = ctx
	_ = call
	return ToolResult{Text: t.name + " ok"}, nil
}

type requiredArgTool struct {
	fakeTool
}

func (t requiredArgTool) Spec() ToolSpec {
	return NewToolSpec(t.name, t.Description(), map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"path":    map[string]interface{}{"type": "string"},
			"content": map[string]interface{}{"type": "string"},
		},
		"required": []string{"path", "content"},
	}, nil)
}

func TestToolHandlerActivateDefaults(t *testing.T) {
	handler := NewToolHandler()
	handler.RegisterWithMeta(fakeTool{name: "bash"}, ToolMeta{
		Bundle:        "core_code",
		Summary:       "core tools",
		DefaultActive: true,
	})
	handler.RegisterWithMeta(fakeTool{name: "background"}, ToolMeta{
		Bundle:  "background",
		Summary: "background tools",
	})
	handler.RegisterWithMeta(fakeTool{name: "compress"}, ToolMeta{AlwaysActive: true})

	handler.ActivateDefaults()

	if !handler.IsActive("bash") {
		t.Fatal("expected default-active tool to be active")
	}
	if handler.IsActive("background") {
		t.Fatal("expected non-default tool to remain inactive")
	}
	if !handler.IsActive("compress") {
		t.Fatal("expected always-active tool to be active")
	}
}

func TestToolHandlerResetActiveToolsToDefaultsDropsTransientBundles(t *testing.T) {
	handler := NewToolHandler()
	handler.RegisterWithMeta(fakeTool{name: "bash"}, ToolMeta{
		Bundle:        "core_code",
		Summary:       "core tools",
		DefaultActive: true,
	})
	handler.RegisterWithMeta(fakeTool{name: "background"}, ToolMeta{
		Bundle:  "background",
		Summary: "background tools",
	})
	handler.RegisterWithMeta(fakeTool{name: "compress"}, ToolMeta{AlwaysActive: true})
	handler.ActivateDefaults()
	handler.ActivateBundles("background")

	handler.ResetActiveToolsToDefaults()

	if !handler.IsActive("bash") {
		t.Fatal("expected default-active tool to be active after reset")
	}
	if !handler.IsActive("compress") {
		t.Fatal("expected always-active tool to be active after reset")
	}
	if handler.IsActive("background") {
		t.Fatal("expected transient bundle tool to be inactive after reset")
	}
}

func TestToolHandlerRejectsInactiveTool(t *testing.T) {
	handler := NewToolHandler()
	handler.RegisterWithMeta(fakeTool{name: "background"}, ToolMeta{
		Bundle:  "background",
		Summary: "background tools",
	})

	_, err := handler.Handle(context.Background(), "background", map[string]interface{}{})
	var inactive ErrToolInactive
	if !errors.As(err, &inactive) {
		t.Fatalf("expected inactive tool error, got %v", err)
	}
	if inactive.Bundle != "background" {
		t.Fatalf("expected inactive bundle %q, got %q", "background", inactive.Bundle)
	}
}

func TestToolHandlerRejectsMissingRequiredArgumentsBeforeExecution(t *testing.T) {
	handler := NewToolHandler()
	handler.Register(requiredArgTool{fakeTool{name: "write_file"}})

	_, err := handler.Handle(context.Background(), "write_file", map[string]interface{}{"content": "hello"})
	var invalid ErrToolInvalidInput
	if !errors.As(err, &invalid) {
		t.Fatalf("expected invalid input error, got %v", err)
	}
	if invalid.Tool != "write_file" || len(invalid.Missing) != 1 || invalid.Missing[0] != "path" {
		t.Fatalf("unexpected invalid input details: %+v", invalid)
	}
}

func TestToolHandlerUnknownToolErrorSuggestsActiveAlternatives(t *testing.T) {
	handler := NewToolHandler()
	handler.RegisterWithMeta(fakeTool{name: "bash"}, ToolMeta{Bundle: "core_code", DefaultActive: true})
	handler.RegisterWithMeta(fakeTool{name: "read_file"}, ToolMeta{Bundle: "core_code", DefaultActive: true})
	handler.ActivateDefaults()

	_, err := handler.Handle(context.Background(), "grep", map[string]interface{}{"pattern": "foo"})
	var notFound ErrToolNotFound
	if !errors.As(err, &notFound) {
		t.Fatalf("expected tool not found error, got %v", err)
	}
	message := err.Error()
	for _, want := range []string{"tool not found: grep", "Active tools:", "bash", "read_file"} {
		if !strings.Contains(message, want) {
			t.Fatalf("expected error to contain %q, got %q", want, message)
		}
	}
	if strings.Contains(message, "not a separate tool") {
		t.Fatalf("expected no stale grep hint, got %q", message)
	}
}

func TestToolHandlerCannotDeactivateAlwaysActiveBundles(t *testing.T) {
	handler := NewToolHandler()
	handler.RegisterWithMeta(fakeTool{name: "compress"}, ToolMeta{
		Bundle:       "ops",
		Summary:      "ops tools",
		AlwaysActive: true,
	})
	handler.ActivateDefaults()

	changed, blocked := handler.DeactivateBundles("ops")
	if len(changed) != 0 {
		t.Fatalf("expected no changed bundles, got %v", changed)
	}
	if len(blocked) != 1 || blocked[0] != "ops" {
		t.Fatalf("expected blocked bundle %q, got %v", "ops", blocked)
	}
	if !handler.IsActive("compress") {
		t.Fatal("expected always-active tool to remain active")
	}
}

func TestToolHandlerCannotDynamicallyChangeAlwaysOnVirtualBundle(t *testing.T) {
	handler := NewToolHandler()
	handler.RegisterWithMeta(fakeTool{name: "compress"}, ToolMeta{AlwaysActive: true})
	handler.SetActiveToolsExact()

	if changed := handler.ActivateBundles(BundleAlwaysOn); len(changed) != 0 {
		t.Fatalf("expected always_on activation to be ignored, got %v", changed)
	}
	if handler.IsActive("compress") {
		t.Fatal("expected direct bundle activation not to bypass template pinning")
	}

	handler.SetActiveToolsExact("compress")
	changed, blocked := handler.DeactivateBundles(BundleAlwaysOn)
	if len(changed) != 0 || len(blocked) != 1 || blocked[0] != BundleAlwaysOn {
		t.Fatalf("expected always_on deactivation blocked, changed=%v blocked=%v", changed, blocked)
	}
	if !handler.IsActive("compress") {
		t.Fatal("expected template-pinned always_on tool to remain active")
	}
}

func TestToolHandlerSetActiveToolsReplacesSetPreservingAlwaysActive(t *testing.T) {
	handler := NewToolHandler()
	handler.RegisterWithMeta(fakeTool{name: "bash"}, ToolMeta{
		Bundle:        "core_code",
		Summary:       "core tools",
		DefaultActive: true,
	})
	handler.RegisterWithMeta(fakeTool{name: "read_file"}, ToolMeta{
		Bundle:        "core_code",
		Summary:       "core tools",
		DefaultActive: true,
	})
	handler.RegisterWithMeta(fakeTool{name: "grep"}, ToolMeta{
		Bundle:        "core_code",
		Summary:       "core tools",
		DefaultActive: true,
	})
	handler.RegisterWithMeta(fakeTool{name: "compress"}, ToolMeta{AlwaysActive: true})
	handler.ActivateDefaults()

	handler.SetActiveTools("read_file", "bash")

	for _, want := range []string{"read_file", "bash", "compress"} {
		if !handler.IsActive(want) {
			t.Fatalf("expected %q active after SetActiveTools, got inactive", want)
		}
	}
	if handler.IsActive("grep") {
		t.Fatal("expected default-active but unlisted tool to be deactivated by SetActiveTools")
	}
}

func TestRemoveStringDoesNotMutateInputSlice(t *testing.T) {
	items := []string{"core", "background", "team"}
	alias := append([]string{}, items...)

	filtered := stringutil.Remove(items, "background")

	if !reflect.DeepEqual(items, alias) {
		t.Fatalf("expected original slice to stay unchanged, got %v", items)
	}
	expected := []string{"core", "team"}
	if !reflect.DeepEqual(filtered, expected) {
		t.Fatalf("expected filtered slice %v, got %v", expected, filtered)
	}
}

func TestActiveSchemasDuringBundleChanges(t *testing.T) {
	h := NewToolHandler()
	h.RegisterWithMeta(fakeTool{name: "always"}, ToolMeta{AlwaysActive: true})
	h.RegisterWithMeta(fakeTool{name: "optional"}, ToolMeta{Bundle: "extra"})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			h.ActivateBundles("extra")
			h.DeactivateBundles("extra")
		}
	}()
	for range 100 {
		for _, schemas := range [][]protocol.ToolSchema{h.ActiveSchemas(), h.ActiveSchemas("absent", "optional", "always", "always")} {
			if len(schemas) < 1 || len(schemas) > 2 || schemas[0].Name != "always" || (len(schemas) == 2 && schemas[1].Name != "optional") {
				t.Fatalf("unexpected schemas %v", schemas)
			}
		}
		if len(h.Schemas()) != 2 || len(h.Schemas("always", "always", "absent")) != 1 {
			t.Fatal("registration list changed")
		}
	}
	<-done
}

func BenchmarkActiveSchemasFiveOf200(b *testing.B) {
	h := NewToolHandler()
	for i := range 200 {
		h.RegisterWithMeta(fakeTool{name: fmt.Sprintf("tool%03d", i)}, ToolMeta{Bundle: "optional"})
	}
	h.SetActiveToolsExact("tool001", "tool007", "tool035", "tool042", "tool180")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if len(h.ActiveSchemas()) != 5 {
			b.Fatal("wrong active tool count")
		}
	}
}
