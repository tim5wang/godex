package toolruntime

import "sort"

// DeclaredBundles is the whitelist of tool bundle names the runtime knows.
//
// ToolMeta.Bundle is a free-form string, so a typo ("core_cod") used to create
// an isolated one-tool bundle that tool_exchange could still activate by exact
// name but no prompt, alias table, or template would ever point at. Nothing
// broke loudly; the capability simply became unreachable.
//
// The list is the union of bundles that exist across the repo:
//   - agent tool registration (core_code, planning, background, task_board,
//     team, subagent, mcp, web, browser, desktop, delivery, packages,
//     external_agents, lsp, notes, remote_workspace, nodes, work_context,
//     work_architecture, ptc)
//   - virtual capability bundle expanded by role/subagent policy (writing)
//   - dynamic components: pluginrt native and WASM packages (plugin, wasm) and
//     the task board plugin (taskboard)
//
// Adding a bundle means adding it here. Registration still succeeds for an
// undeclared name (a dynamic component may legitimately register first and
// declare later); Catalog-side reporting through UndeclaredBundles is what
// turns the typo into a test failure instead of a silent orphan.
var DeclaredBundles = []string{
	"background",
	"browser",
	"core_code",
	"delivery",
	"desktop",
	"external_agents",
	"lsp",
	"mcp",
	"nodes",
	"notes",
	"packages",
	"planning",
	"plugin",
	"ptc",
	"remote_workspace",
	"subagent",
	"task_board",
	"taskboard",
	"team",
	"wasm",
	"web",
	"work_architecture",
	"work_context",
	"writing",
}

// declaredBundleSet is DeclaredBundles as a lookup set.
var declaredBundleSet = func() map[string]struct{} {
	set := make(map[string]struct{}, len(DeclaredBundles))
	for _, name := range DeclaredBundles {
		set[name] = struct{}{}
	}
	return set
}()

// IsDeclaredBundle reports whether name is a known bundle. The always_on
// virtual bundle is always accepted: the runtime creates it implicitly.
func IsDeclaredBundle(name string) bool {
	if name == "" || name == BundleAlwaysOn {
		return true
	}
	_, ok := declaredBundleSet[name]
	return ok
}

// UndeclaredBundles returns the registered bundle names missing from
// DeclaredBundles, sorted. A non-empty result means a ToolMeta.Bundle value is
// misspelled or a new bundle was never declared.
//
// Bundles that currently hold no tools are skipped: re-registering a tool under
// a different bundle leaves its previous (now empty) bundle key behind, and an
// empty name is not evidence of a typo — the tool that would have proven it has
// already moved.
func (h *ToolHandler) UndeclaredBundles() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var undeclared []string
	for name, tools := range h.bundleTools {
		if len(tools) == 0 {
			continue
		}
		if !IsDeclaredBundle(name) {
			undeclared = append(undeclared, name)
		}
	}
	sort.Strings(undeclared)
	return undeclared
}
