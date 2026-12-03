package toolruntime

import (
	"testing"
)

// TestDeclaredBundlesCoversRegisteredBundles is the whitelist's own regression
// guard: every bundle name the repo registers must be declared, so adding a
// bundle without declaring it fails here instead of silently orphaning it.
func TestDeclaredBundlesCoversRegisteredBundles(t *testing.T) {
	for _, name := range []string{
		"core_code", "writing", "planning", "background", "task_board", "team",
		"subagent", "mcp", "web", "browser", "desktop", "delivery", "packages",
		"external_agents", "lsp", "notes", "remote_workspace", "nodes",
		"work_context", "work_architecture", "plugin", "wasm", "taskboard",
	} {
		if !IsDeclaredBundle(name) {
			t.Fatalf("bundle %q is registered in the repo but missing from DeclaredBundles", name)
		}
	}
}

func TestIsDeclaredBundleAcceptsVirtualAlwaysOn(t *testing.T) {
	if !IsDeclaredBundle(BundleAlwaysOn) {
		t.Fatalf("the %q virtual bundle must always be accepted", BundleAlwaysOn)
	}
	if !IsDeclaredBundle("") {
		t.Fatal("an empty bundle is the ungrouped case and must be accepted")
	}
	if IsDeclaredBundle("core_cod") {
		t.Fatal("a misspelled bundle must not be accepted")
	}
}

// TestUndeclaredBundlesExposesTypos is the mechanism that turns a silent
// orphan bundle into a visible, testable defect.
func TestUndeclaredBundlesExposesTypos(t *testing.T) {
	handler := NewToolHandler()
	handler.RegisterWithMeta(fakeTool{name: "bash"}, ToolMeta{
		Bundle:        "core_code",
		Summary:       "core tools",
		DefaultActive: true,
	})
	if undeclared := handler.UndeclaredBundles(); len(undeclared) != 0 {
		t.Fatalf("declared bundles reported as undeclared: %v", undeclared)
	}

	handler.RegisterWithMeta(fakeTool{name: "node_list"}, ToolMeta{
		Bundle:  "node", // typo for "nodes"
		Summary: "nodes",
	})
	undeclared := handler.UndeclaredBundles()
	if len(undeclared) != 1 || undeclared[0] != "node" {
		t.Fatalf("expected the typo bundle %q to be reported, got %v", "node", undeclared)
	}

	// Registering with the declared name clears the report: the typo bundle
	// disappears with its only tool.
	handler.RegisterWithMeta(fakeTool{name: "node_list"}, ToolMeta{
		Bundle:  "nodes",
		Summary: "nodes",
	})
	if undeclared := handler.UndeclaredBundles(); len(undeclared) != 0 {
		t.Fatalf("re-registering under a declared bundle left %v", undeclared)
	}
}

// TestDeclaredBundlesHasNoDuplicatesAndIsSorted keeps the list reviewable.
func TestDeclaredBundlesHasNoDuplicatesAndIsSorted(t *testing.T) {
	seen := map[string]struct{}{}
	prev := ""
	for _, name := range DeclaredBundles {
		if name == "" {
			t.Fatal("DeclaredBundles contains an empty name")
		}
		if _, dup := seen[name]; dup {
			t.Fatalf("DeclaredBundles contains %q twice", name)
		}
		seen[name] = struct{}{}
		if prev != "" && name < prev {
			t.Fatalf("DeclaredBundles is not sorted: %q after %q", name, prev)
		}
		prev = name
	}
}
