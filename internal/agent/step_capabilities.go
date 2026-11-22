package agent

import (
	"context"
	"strings"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/toolruntime"
	"github.com/tim5wang/godex/internal/tools"
)

// OpenStepTaskCapabilities uses existing, workspace-bound read registrations.
func (a *Agent) OpenStepTaskCapabilities(sessionID, turnID string, names []string, current func() bool) *toolruntime.TaskCapabilities {
	return a.toolHandler.NewReadOnlyTaskCapabilities("session://"+sessionID, "step-workspace-read/v1", "biz_key_tool_scope", 4, names, func(ctx context.Context) bool {
		usage, _ := conversation.UsageContextFromContext(ctx)
		return usage.SessionID == sessionID && usage.TurnID == turnID && usage.JobID == "" && current()
	})
}

func (a *Agent) contextPrompts(ctx context.Context, profile string) (string, []runtimePromptSection, error) {
	session := tools.SessionContextFromContext(ctx)
	if !a.toolHandler.RestrictsToTaskCapabilities(ctx) {
		system, err := a.buildRuntimeSystemPrompt(profile)
		if err != nil {
			return "", nil, err
		}
		sections, err := a.buildDynamicRuntimePromptSections(profile, session)
		return system, sections, err
	}
	instructions, err := a.buildInstructionPrompt()
	if err != nil {
		return "", nil, err
	}
	system := strings.Join(filterNonEmpty(
		a.buildSystemPrompt(),
		conciseDefaultResponsePrompt,
		a.templatePersonaPrompt(),
		a.templateBasePromptSection(),
		instructions,
		"Use only the tool schemas supplied with this request. If task_capabilities is available, consult it to discover the read actions authorized for this task.",
	), "\n\n")
	sections := appendRuntimePromptSection(nil, "environment", protocol.KindBackground, buildEnvironmentPrompt(a.environmentPromptInput(session)))
	return system, sections, nil
}

func (a *Agent) contextNotifications(ctx context.Context) ([]protocol.Message, func()) {
	if a.toolHandler.RestrictsToTaskCapabilities(ctx) {
		return nil, func() {}
	}
	return a.collectRuntimeMessages(true)
}
