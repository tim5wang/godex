package agent

import (
	"context"
	"errors"
	"slices"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/tools"
)

type runtimeInfoKey struct{}

// Capture only public facts from the request that actually offered the tool.
// Rebuilding the prompt here could see a different tool set or consume notices.
type freeHandRuntimeInfo struct {
	session       string
	model, effort string
	names         []string
	tokens        tools.ContextTokenBreakdown
}

func (info *freeHandRuntimeInfo) capture(req protocol.Request, tokens tools.ContextTokenBreakdown) {
	info.model, info.effort, info.tokens = req.Model, req.ReasoningEffort, tokens
	info.names = info.names[:0]
	for _, schema := range req.Tools {
		info.names = append(info.names, schema.Name)
	}
}

func (a *Agent) syncFreeHandTools(h *tools.ToolHandler) {
	a.syncWorkingContext(h)
	if !a.freeHandEnabled() || h.Get("runtime_info") != nil {
		return
	}
	spec := tools.NewToolSpec("runtime_info", "Read current model, reasoning effort, active tools and skills, permission mode, estimated context and session cache use. No prompt text or file contents.", map[string]any{
		"type": "object", "properties": map[string]any{}, "additionalProperties": false,
	}, nil)
	_, _ = h.RegisterOwned(workingContextOwner, tools.NewTypedTool(spec, a.runtimeInfo), tools.ToolMeta{
		Bundle: "runtime", Summary: "Inspect current model, tools, permissions, token and cache usage.",
	})
}

func (a *Agent) runtimeInfo(ctx context.Context, _ struct{}) (tools.ToolResult, error) {
	info, _ := ctx.Value(runtimeInfoKey{}).(*freeHandRuntimeInfo)
	sid := tools.SessionIDFromContext(ctx)
	usage, _ := conversation.UsageContextFromContext(ctx)
	if info == nil || sid == "" || sid != info.session || (a.sessionID != "" && sid != a.sessionID) ||
		!a.freeHandEnabled() || usage.JobID != "" || a.toolHandler.RestrictsToTaskCapabilities(ctx) ||
		!slices.Contains(info.names, "runtime_info") {
		return tools.ToolResult{}, errors.New("runtime_info requires its original FreeHand run")
	}
	env := a.environmentPromptInput(tools.SessionContextFromContext(ctx))
	return tools.ToolResult{Structured: map[string]any{
		"model": info.model, "reasoning_effort": info.effort, "template": a.TemplateID(),
		"tools": info.names, "skills": a.ActiveSkillNames(),
		"execution_mode": env.ExecutionMode, "approval_mode": env.ApprovalMode, "security_profile": env.SecurityProfile,
		"estimated_context_tokens": info.tokens, "context_window": compactionContextWindowTokensFromConfig(a.cfg),
		"session_cache": a.cacheUsageSnapshot(),
	}}, nil
}
