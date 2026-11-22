package agent

import (
	"slices"

	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/tools"
)

// AllowsDesktopTaskboardActions reports the template's taskboard opt-in. The
// host still checks the desktop binding, lead role and resource on each call.
func (a *Agent) AllowsDesktopTaskboardActions() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.templateID == templates.BuiltinWorkDesk && slices.Contains(a.templateToolBaseline, "taskboard")
}

// DeactivateTaskboard removes the taskboard tool from this session's active set.
//
// Used for a work-desk conversation that is NOT the lead: it has no delegation
// window, and the ledger is global, so leaving the tool mounted would hand it the
// whole board. Fail-closed by construction — the capability disappears rather than
// being scoped to nothing (which would answer every call with a refusal).
func (a *Agent) DeactivateTaskboard() {
	if a == nil || a.toolHandler == nil {
		return
	}
	names := a.toolHandler.ActiveToolNames()
	kept := make([]string, 0, len(names))
	for _, name := range names {
		if name != "taskboard" {
			kept = append(kept, name)
		}
	}
	a.toolHandler.SetActiveToolsExact(kept...)
}

// SetTaskboardScope re-mounts the taskboard tool narrowed to ONE work desktop's
// delegated cards.
//
// Why a re-mount rather than a flag on the existing tool: the tool is built by the
// taskboard package and registered with the bundle metadata here, so the window
// has to be decided before construction. Re-registering the same name replaces the
// previous registration (same anonymous owner), so the catalog keeps exactly one
// "taskboard" entry — an agent's learned usage is unchanged, only its reach.
//
// Called from the backend at session load, after the session's role is known: a
// lead gets the scoped form, a PJM gets the unscoped one. Deciding here rather
// than inside the tool keeps the policy ("who may see the whole board") in the
// layer that knows the session.
func (a *Agent) SetTaskboardScope(scope *taskboard.CardScope) {
	if a == nil || a.toolHandler == nil || a.taskboard == nil {
		return
	}
	names := a.toolHandler.ActiveToolNames()
	a.registerToolTo(a.toolHandler, taskboard.NewScopedTaskboardTool(a.taskboard, a.taskboardExec, scope), tools.ToolMeta{
		Bundle:        bundleTaskBoard,
		Summary:       "cross-session project task board (scoped to this desktop's delegated cards)",
		DefaultActive: true,
	})
	// RegisterTools already ran ActivateDefaults, and the replacement registration
	// does not itself re-activate anything, so restore the exact active set the
	// session had. Without this a resumed session could load with taskboard
	// silently absent — a capability regression disguised as a scope change.
	a.toolHandler.SetActiveToolsExact(names...)
}
