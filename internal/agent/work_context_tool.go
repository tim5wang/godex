package agent

import (
	"slices"

	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/tools"
)

// bundleWorkContext groups the work desktop ledger capability. It is its own
// bundle (not always_on) so tool_exchange can load and unload it on demand.
const bundleWorkContext = "work_context"

// AllowsDesktopTaskActions checks the template baseline and the effective set.
// A legacy bundle activation must not restore access removed by an exact template.
func (a *Agent) AllowsDesktopTaskActions() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.templateID != "" && a.templateID != templates.BuiltinDefault &&
		(!slices.Contains(a.templateToolBaseline, "work_context") || !slices.Contains(a.templateToolBaseline, "tool_exchange")) {
		return false
	}
	return a.sessionMode != SessionModeMinimal && a.toolHandler.IsActive("work_context") && a.toolHandler.IsActive("tool_exchange")
}

// SetWorkContextTool installs the session-bound application capability. The
// backend supplies the implementation so the Agent does not import its service.
// It is only called at serialized session turn boundaries.
//
// The tool registers into its own bundle with DefaultActive instead of
// AlwaysActive, so tool_exchange can load/unload it on demand instead of it
// being pinned by the always_on bundle (which tool_exchange refuses to touch).
func (a *Agent) SetWorkContextTool(tool tools.Tool) {
	if a == nil || tool == nil {
		return
	}
	alreadyMounted := a.workContextTool != nil
	names := []string{}
	if alreadyMounted && a.toolHandler != nil {
		names = a.toolHandler.ActiveToolNames()
	}
	a.workContextTool = tool
	if a.toolHandler == nil {
		return
	}
	a.registerToolTo(a.toolHandler, tool, tools.ToolMeta{
		Bundle:        bundleWorkContext,
		Summary:       "work desktop: state, resources, main-agent delegation and evidence-backed memory",
		DefaultActive: true,
	})
	// registerWithMetaLocked only auto-activates AlwaysActive tools, and
	// RegisterTools already ran ActivateDefaults before this tool was mounted, so
	// activate the bundle explicitly here; otherwise a bound session would load
	// without the capability. A resumed session's persisted tool set, or a later
	// template/session-mode apply, still wins — so this only sets the default and
	// a user's tool_exchange disable is not clobbered.
	if alreadyMounted {
		a.toolHandler.SetActiveToolsExact(names...)
	} else {
		a.toolHandler.ActivateBundles(bundleWorkContext)
	}
}

func (a *Agent) WorkContextToolMounted() bool { return a.workContextTool != nil }

var workArchitectureToolMeta = tools.ToolMeta{
	Bundle:  "work_architecture",
	Summary: "read and preview the bound desktop architecture, and publish or restore a confirmed revision",
}

// SetWorkArchitectureTool mounts the session-bound capability in its own
// inactive bundle so the regular desktop prompt carries no architecture schema.
func (a *Agent) SetWorkArchitectureTool(tool tools.Tool) {
	if a == nil || tool == nil || a.workArchitectureTool != nil {
		return
	}
	a.workArchitectureTool = tool
	if a.toolHandler != nil {
		a.registerToolTo(a.toolHandler, tool, workArchitectureToolMeta)
	}
}
