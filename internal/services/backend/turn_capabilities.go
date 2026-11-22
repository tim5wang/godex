package backend

import (
	"context"
	"strings"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/automation"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/toolruntime"
)

const (
	readDesktopArchitecture    = "desktop_architecture_read"
	previewDesktopArchitecture = "desktop_architecture_preview"
	desktopTaskCallLimit       = 4
)

type turnCapabilityRun struct {
	turnID string
	scope  *toolruntime.TaskCapabilities
}

func (s *Service) runTurnWithCapabilities(ctx context.Context, session *sessionState, options agent.RunOptions, freshTurn bool) error {
	// Retry and resume retain receipts and cannot mint a new action budget.
	if freshTurn && (options.Harness == "" || options.Harness == templates.EngineDefault) {
		options.TaskCapabilities = s.desktopTaskCapabilities(ctx, session, options.TurnID, options.RuntimeContext)
		if options.TaskCapabilities != nil {
			session.openTurnCapabilities(options.TurnID, options.TaskCapabilities)
			defer session.releaseTurnCapabilities(options.TurnID)
		}
	}
	return session.agent.RunWithOptions(ctx, options)
}

func (s *Service) desktopTaskCapabilities(ctx context.Context, session *sessionState, turnID string, runtimeCtx automation.SessionContext) *toolruntime.TaskCapabilities {
	switch message.EnvelopeSource(runtimeCtx.Source) {
	case message.SourceWeb, message.SourceTUI, message.SourceCLI:
	default:
		return nil
	}
	if runtimeCtx.LocatorChannel == "step" || !session.agent.AllowsDesktopTaskActions() {
		return nil
	}
	session.mu.RLock()
	scope, desktopID := session.workContextScope, session.workContextID
	session.mu.RUnlock()
	if desktopID == "" || scope.TenantID != session.memoryOwner.TenantID || scope.OwnerID != session.memoryOwner.UserID {
		return nil
	}
	store, err := s.WorkContexts()
	if err != nil {
		return nil
	}
	actor := identity.Actor{
		Principal: identity.Principal{TenantID: scope.TenantID, UserID: scope.OwnerID, Kind: identity.KindUser, AuthMethod: "session_turn"},
		NodeID:    session.ownerNodeID, SessionID: session.id, TurnID: turnID,
	}
	resource := identity.Resource{NodeID: s.workArchitectureNode(), TenantID: scope.TenantID, OwnerID: scope.OwnerID, ID: desktopID}
	if !store.ArchitectureActionAllowed(ctx, actor, resource, identity.ArchitectureRead, s.now()) {
		return nil
	}
	authorize := func(runCtx context.Context, name string) bool {
		usage, _ := conversation.UsageContextFromContext(runCtx)
		if usage.SessionID != session.id || usage.TurnID != turnID || usage.JobID != "" ||
			!session.agent.AllowsDesktopTaskActions() || s.workArchitectureNode() != resource.NodeID {
			return false
		}
		action := identity.ArchitectureRead
		if name == previewDesktopArchitecture {
			action = identity.ArchitecturePreview
		}
		return store.ArchitectureActionAllowed(runCtx, actor, resource, action, s.now())
	}
	read := toolruntime.NewTypedTool(toolruntime.NewToolSpec(readDesktopArchitecture,
		"Read the current architecture and revision of this task's desktop.", map[string]any{"type": "object"}, nil),
		func(runCtx context.Context, _ struct{}) (toolruntime.ToolResult, error) {
			return s.callWorkArchitectureTool(runCtx, session.id, desktopID, workcontext.ArchitectureCommand{Action: identity.ArchitectureRead})
		})
	preview := toolruntime.NewTypedTool(toolruntime.NewToolSpec(previewDesktopArchitecture,
		"Save a whole architecture draft for the desktop owner to review. Returns a preview ID and leaves the published revision intact.", map[string]any{
			"type": "object", "required": []string{"if_revision", "draft"},
			"properties": map[string]any{"if_revision": map[string]string{"type": "integer"}, "draft": architectureDraftSchema()},
		}, nil), func(runCtx context.Context, command workcontext.ArchitectureCommand) (toolruntime.ToolResult, error) {
		command.Action = identity.ArchitecturePreview
		return s.callWorkArchitectureTool(runCtx, session.id, desktopID, command)
	})
	return toolruntime.NewTaskCapabilities("work_context://"+desktopID, "desktop-architecture/v1", "desktop_session_role", desktopTaskCallLimit, authorize, read, preview)
}

func (s *sessionState) openTurnCapabilities(turnID string, scope *toolruntime.TaskCapabilities) {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	s.capabilityRun = turnCapabilityRun{turnID: turnID, scope: scope}
}

func (s *sessionState) releaseTurnCapabilities(turnID string) {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	run := s.capabilityRun
	if run.turnID != turnID || run.scope == nil {
		return
	}
	run.scope.Release()
	if idx := turnRecordIndex(s.turns, turnID); idx >= 0 {
		summary := run.scope.Snapshot()
		s.turns[idx].Capabilities = &summary
	}
	s.capabilityRun = turnCapabilityRun{}
}

// withTurnCapabilities is called under turnsMu when projecting or persisting
// a turn. The immutable summary never restores live capabilities on reload.
func (s *sessionState) withTurnCapabilities(record TurnRecord) TurnRecord {
	if run := s.capabilityRun; run.turnID == record.ID && run.scope != nil {
		summary := run.scope.Snapshot()
		record.Capabilities = &summary
	}
	return record
}

// RevokeTurnCapabilities closes task-local actions while the turn continues.
func (s *Service) RevokeTurnCapabilities(ctx context.Context, sessionID, turnID string) (toolruntime.TaskCapabilitySummary, error) {
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return toolruntime.TaskCapabilitySummary{}, err
	}
	session.turnsMu.RLock()
	defer session.turnsMu.RUnlock()
	run := session.capabilityRun
	if run.turnID != strings.TrimSpace(turnID) || run.scope == nil {
		return toolruntime.TaskCapabilitySummary{}, newTurnNotFoundError(turnID)
	}
	run.scope.Revoke()
	return run.scope.Snapshot(), nil
}
