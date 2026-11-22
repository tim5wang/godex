package backend

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/automation"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/toolruntime"
	"github.com/tim5wang/godex/internal/tools"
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

type turnCapabilityMode uint8

const (
	capabilitiesDisabled turnCapabilityMode = iota
	capabilitiesFresh
	capabilitiesResume
)

func (s *Service) runTurnWithCapabilities(ctx context.Context, session *sessionState, options agent.RunOptions, mode turnCapabilityMode) (runErr error) {
	if mode == capabilitiesDisabled || (options.Harness != "" && options.Harness != templates.EngineDefault) {
		return session.agent.RunWithOptions(ctx, options)
	}
	if mode == capabilitiesFresh && options.RuntimeContext.Metadata["recovery_of_turn_id"] != "" {
		return session.agent.RunWithOptions(ctx, options)
	}
	var previous *toolruntime.TaskCapabilitySummary
	if mode == capabilitiesResume {
		record, err := session.getTurnRecord(options.TurnID)
		if err != nil || record.Capabilities == nil || record.Capabilities.State == "revoked" {
			return session.agent.RunWithOptions(ctx, options)
		}
		previous = record.Capabilities
	}
	scope := s.desktopTaskCapabilities(ctx, session, options.TurnID, options.RuntimeContext, previous)
	if scope == nil {
		if previous != nil {
			session.markTurnCapabilitiesUnavailable(options.TurnID)
		}
		return session.agent.RunWithOptions(ctx, options)
	}
	scope.SetCheckpoint(func() error { return s.writeSessionTurns(session) })
	if !session.openTurnCapabilities(options.TurnID, scope) {
		return session.agent.RunWithOptions(ctx, options)
	}
	options.TaskCapabilities = scope
	defer func() {
		var pending tools.ErrPermissionPending
		session.releaseTurnCapabilities(options.TurnID, errors.As(runErr, &pending))
	}()
	if err := s.writeSessionTurns(session); err != nil {
		return err
	}
	return session.agent.RunWithOptions(ctx, options)
}

func (s *sessionState) markTurnCapabilitiesUnavailable(turnID string) {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	if idx := turnRecordIndex(s.turns, turnID); idx >= 0 {
		if previous := s.turns[idx].Capabilities; previous != nil && previous.State != "revoked" {
			summary := previous.Clone()
			summary.State, summary.Active = "unavailable", nil
			s.turns[idx].Capabilities = &summary
		}
	}
}

func (s *Service) desktopTaskCapabilities(ctx context.Context, session *sessionState, turnID string, runtimeCtx automation.SessionContext, previous *toolruntime.TaskCapabilitySummary) *toolruntime.TaskCapabilities {
	switch message.EnvelopeSource(runtimeCtx.Source) {
	case message.SourceWeb, message.SourceTUI, message.SourceCLI:
	default:
		return nil
	}
	if runtimeCtx.LocatorChannel == "step" || !session.agent.AllowsDesktopTaskActions() {
		return nil
	}
	store, err := s.WorkContexts()
	if err != nil {
		return nil
	}
	binding, desktopID, err := store.SessionBinding(ctx, session.id)
	if err != nil || binding.TenantID != session.memoryOwner.TenantID || binding.OwnerID != session.memoryOwner.UserID {
		return nil
	}
	actor := identity.Actor{
		Principal: identity.Principal{TenantID: binding.TenantID, UserID: binding.OwnerID, Kind: identity.KindUser, AuthMethod: "session_turn"},
		NodeID:    session.ownerNodeID, SessionID: session.id, TurnID: turnID,
	}
	resource := identity.Resource{NodeID: s.workArchitectureNode(), TenantID: binding.TenantID, OwnerID: binding.OwnerID, ID: desktopID}
	if !store.ArchitectureActionAllowed(ctx, actor, resource, identity.ArchitectureRead, s.now()) {
		return nil
	}
	uncertainPreview := previous != nil && slices.ContainsFunc(previous.Receipts, func(receipt toolruntime.TaskCapabilityReceipt) bool {
		return receipt.Action == previewDesktopArchitecture && (receipt.Status == "started" || receipt.Status == "unknown")
	})
	authorize := func(runCtx context.Context, name string) bool {
		usage, _ := conversation.UsageContextFromContext(runCtx)
		if usage.SessionID != session.id || usage.TurnID != turnID || usage.JobID != "" ||
			!session.agent.AllowsDesktopTaskActions() || s.workArchitectureNode() != resource.NodeID {
			return false
		}
		action := identity.ArchitectureRead
		if name == previewDesktopArchitecture {
			if uncertainPreview {
				return false
			}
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
	scope := toolruntime.NewTaskCapabilities("work_context://"+desktopID, "desktop-architecture/v1", "desktop_session_role", desktopTaskCallLimit, authorize, read, preview)
	if previous != nil && !scope.Resume(*previous) {
		return nil
	}
	return scope
}

func (s *sessionState) openTurnCapabilities(turnID string, scope *toolruntime.TaskCapabilities) bool {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	if idx := turnRecordIndex(s.turns, turnID); idx >= 0 {
		if previous := s.turns[idx].Capabilities; previous != nil && previous.State == "revoked" {
			return false
		}
	}
	s.capabilityRun = turnCapabilityRun{turnID: turnID, scope: scope}
	return true
}

func (s *sessionState) releaseTurnCapabilities(turnID string, pending bool) {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	run := s.capabilityRun
	if run.turnID != turnID || run.scope == nil {
		return
	}
	if pending {
		run.scope.Pause()
	} else {
		run.scope.Release()
	}
	if idx := turnRecordIndex(s.turns, turnID); idx >= 0 {
		summary := run.scope.Snapshot()
		s.turns[idx].Capabilities = &summary
	}
	s.capabilityRun = turnCapabilityRun{}
}

// withTurnCapabilities is called under turnsMu when projecting or persisting
// a turn. The summary carries accounting and leaves selection to the live scope.
func (s *sessionState) withTurnCapabilities(record TurnRecord) TurnRecord {
	if run := s.capabilityRun; run.turnID == record.ID && run.scope != nil {
		summary := run.scope.Snapshot()
		record.Capabilities = &summary
	}
	return record
}

// RevokeTurnCapabilities closes task-local actions during execution or a resumable pause.
func (s *Service) RevokeTurnCapabilities(ctx context.Context, sessionID, turnID string) (toolruntime.TaskCapabilitySummary, error) {
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return toolruntime.TaskCapabilitySummary{}, err
	}
	summary, ok := session.revokeTurnCapabilities(strings.TrimSpace(turnID))
	if !ok {
		return toolruntime.TaskCapabilitySummary{}, newTurnNotFoundError(turnID)
	}
	return summary, s.writeSessionTurns(session)
}

func (s *sessionState) revokeTurnCapabilities(turnID string) (toolruntime.TaskCapabilitySummary, bool) {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	if run := s.capabilityRun; run.turnID == turnID && run.scope != nil {
		run.scope.Revoke()
		return run.scope.Snapshot(), true
	}
	idx := turnRecordIndex(s.turns, turnID)
	if idx < 0 || s.turns[idx].Capabilities == nil {
		return toolruntime.TaskCapabilitySummary{}, false
	}
	record := &s.turns[idx]
	switch record.Status {
	case "pending_approval", "interrupted", "running":
	default:
		return toolruntime.TaskCapabilitySummary{}, false
	}
	summary := record.Capabilities.Clone()
	summary.State, summary.Active = "revoked", nil
	record.Capabilities = &summary
	return summary.Clone(), true
}
