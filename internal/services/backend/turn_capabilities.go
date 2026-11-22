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
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/toolruntime"
	"github.com/tim5wang/godex/internal/tools"
)

const (
	readDesktopArchitecture    = "desktop_architecture_read"
	previewDesktopArchitecture = "desktop_architecture_preview"
	desktopArchitecturePolicy  = "desktop-architecture/v1"
	desktopActionsPolicy       = "desktop-actions/v2"
	desktopWorkerActionsPolicy = "desktop-actions/v3"
	priorOutcomeUnknown        = "prior_outcome_unknown"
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
	if session.isTaskStepSession() {
		policy, ok := ctx.Value(stepTaskPolicyKey{}).(stepTaskPolicy)
		if !ok || mode != capabilitiesFresh || (options.Harness != "" && options.Harness != templates.EngineDefault) {
			return conversation.NewNonRetryableTurnError("Step task actions require a fresh authenticated Step request")
		}
		scope, err := s.openStepTaskScope(session, options.TurnID, policy)
		if err != nil {
			return conversation.NewNonRetryableTurnError(err.Error())
		}
		return s.runWithTaskCapabilityScope(ctx, session, options, scope)
	}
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
	scope := s.boundDesktopReviewScope(ctx, session, options.TurnID)
	if scope == nil {
		scope = s.desktopTaskCapabilities(ctx, session, options.TurnID, options.RuntimeContext, previous)
	}
	if scope == nil {
		scope = s.unboundDesktopTaskCapabilities(ctx, session, options.TurnID, options.RuntimeContext.Source)
	}
	if scope == nil {
		if previous != nil {
			session.markTurnCapabilitiesUnavailable(options.TurnID)
		}
		return session.agent.RunWithOptions(ctx, options)
	}
	return s.runWithTaskCapabilityScope(ctx, session, options, scope)
}

func (s *Service) openStepTaskScope(session *sessionState, turnID string, policy stepTaskPolicy) (*toolruntime.TaskCapabilities, error) {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	if err := s.validateStepTaskWorkspaceLocked(session, policy.projectDir); err != nil {
		return nil, err
	}
	return session.agent.OpenStepTaskCapabilities(session.id, turnID, policy.names, policy.current), nil
}

func (s *Service) runWithTaskCapabilityScope(ctx context.Context, session *sessionState, options agent.RunOptions, scope *toolruntime.TaskCapabilities) (runErr error) {
	scope.SetCheckpoint(func() error {
		if err := s.writeSessionTurns(session); err != nil {
			return err
		}
		s.emitTurnCapabilitiesChanged(session, options.TurnID)
		return nil
	})
	if !session.openTurnCapabilities(options.TurnID, scope) {
		if session.isTaskStepSession() {
			return conversation.NewNonRetryableTurnError("Step task capability scope was revoked")
		}
		session.markTurnCapabilitiesUnavailable(options.TurnID)
		return session.agent.RunWithOptions(ctx, options)
	}
	options.TaskCapabilities = scope
	defer func() {
		session.releaseTurnCapabilities(options.TurnID, runErr)
	}()
	if err := s.writeSessionTurns(session); err != nil {
		return err
	}
	s.emitTurnCapabilitiesChanged(session, options.TurnID)
	options.Sink = s.watchCapabilityProjection(session, scope, options.Sink)
	return session.agent.RunWithOptions(ctx, options)
}

// A model-request phase occurs after tool schema projection. Only changes in
// selection and exposure require a refresh beyond the receipt checkpoints.
func (s *Service) watchCapabilityProjection(session *sessionState, scope *toolruntime.TaskCapabilities, sink events.Sink) events.Sink {
	var selected, active []string
	return events.SinkFunc(func(event events.Event) {
		if sink != nil {
			sink.Emit(event)
		}
		if event.Type != events.EventRunnerPhaseChanged {
			return
		}
		phase, ok := event.Payload.(events.RunnerPhasePayload)
		if !ok || phase.Phase != conversation.PhaseModelRequest {
			return
		}
		current := scope.Snapshot()
		if slices.Equal(selected, current.Selected) && slices.Equal(active, current.Active) {
			return
		}
		selected, active = current.Selected, current.Active
		s.emitTurnCapabilitiesChanged(session, event.TurnID)
	})
}

func (s *Service) emitTurnCapabilitiesChanged(session *sessionState, turnID string) {
	record, err := session.getTurnRecord(turnID)
	if err != nil || record.Capabilities == nil {
		return
	}
	session.events.Emit(events.Event{
		SessionID: session.id, TurnID: turnID, Type: events.EventTurnCapabilitiesChanged, Timestamp: s.now(), Payload: record.Capabilities,
	})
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
	operatorTurn, _ := ctx.Value(templateDraftAuthorityKey{}).(bool)
	allowTemplateDrafts := previous == nil && operatorTurn && desktopLeadMatches(ctx, store, binding, desktopID, session.id)
	started, _ := session.getTurnRecord(turnID)
	var flowPin desktopFlowPin
	if allowTemplateDrafts {
		flowPin = desktopFlowBinding(ctx, store, binding, desktopID, resource.NodeID)
	}
	authorize := func(runCtx context.Context, name string) bool {
		usage, _ := conversation.UsageContextFromContext(runCtx)
		if usage.SessionID != session.id || usage.TurnID != turnID || usage.JobID != "" ||
			!session.agent.AllowsDesktopTaskActions() || s.workArchitectureNode() != resource.NodeID {
			return false
		}
		if isDesktopTaskboardAction(name) {
			return session.agent.AllowsDesktopTaskboardActions() && desktopLeadMatches(runCtx, store, binding, desktopID, session.id)
		}
		if name == startDesktopFlow {
			return flowPin.resourceID != "" &&
				store.ArchitectureReviewAllowed(runCtx, actor, resource, started.StartedAt, s.now()) &&
				desktopFlowBinding(runCtx, store, binding, desktopID, resource.NodeID) == flowPin
		}
		if name == reviewDesktopArchitecture {
			return session.agent.AllowsDesktopTaskboardActions() &&
				store.ArchitectureReviewAllowed(runCtx, actor, resource, started.StartedAt, s.now())
		}
		if templateDraftAction(name) {
			return allowTemplateDrafts && desktopLeadMatches(runCtx, store, binding, desktopID, session.id)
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
	actions := []toolruntime.Tool{read}
	if store.ArchitectureActionAllowed(ctx, actor, resource, identity.ArchitecturePreview, s.now()) {
		actions = append(actions, preview)
	}
	extra, version := s.desktopExtraActions(ctx, session, store, binding, desktopID, turnID, resource.NodeID, previous, allowTemplateDrafts, authorize)
	actions = append(actions, extra...)
	if flowPin.resourceID != "" {
		actions = append(actions, s.desktopFlowAction(session, turnID, flowPin, authorize))
	}
	scope := toolruntime.NewTaskCapabilities("work_context://"+desktopID, version, "desktop_session_role", desktopTaskCallLimit, authorize, actions...)
	scope.DiscardResultOnRevocation(reviewDesktopArchitecture)
	scope.DiscardResultOnRevocation(startDesktopFlow)
	if uncertainPreview {
		scope.HoldAction(previewDesktopArchitecture, priorOutcomeUnknown)
	}
	return scope
}

func (s *Service) desktopExtraActions(ctx context.Context, session *sessionState, store *workcontext.Store, binding workcontext.Scope, desktopID, turnID, nodeID string, previous *toolruntime.TaskCapabilitySummary, allowTemplateDrafts bool, authorize func(context.Context, string) bool) ([]toolruntime.Tool, string) {
	version := desktopArchitecturePolicy
	if previous != nil {
		version = previous.PolicyVersion
		if version != desktopActionsPolicy && version != desktopWorkerActionsPolicy {
			return nil, desktopArchitecturePolicy
		}
	}
	var actions []toolruntime.Tool
	if session.agent.AllowsDesktopTaskboardActions() && desktopLeadMatches(ctx, store, binding, desktopID, session.id) {
		if delegation := s.desktopTaskboardActions(session, store, binding, desktopID, turnID); len(delegation) != 0 {
			actions = append(actions, delegation...)
			if previous == nil {
				version = desktopWorkerActionsPolicy
			}
		}
		if version == desktopWorkerActionsPolicy {
			actions = append(actions, s.desktopArchitectureReviewAction(session, desktopID, turnID, authorize))
		}
	}
	if allowTemplateDrafts {
		actions = append(actions, s.templateDraftActions(session, turnID, nodeID)...)
		if version == desktopArchitecturePolicy {
			version = desktopActionsPolicy
		}
	}
	return actions, version
}

func (s *sessionState) openTurnCapabilities(turnID string, scope *toolruntime.TaskCapabilities) bool {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	if idx := turnRecordIndex(s.turns, turnID); idx >= 0 {
		if previous := s.turns[idx].Capabilities; previous != nil && !scope.Resume(*previous) {
			return false
		}
	}
	s.capabilityRun = turnCapabilityRun{turnID: turnID, scope: scope}
	return true
}

func (s *sessionState) releaseTurnCapabilities(turnID string, runErr error) {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	run := s.capabilityRun
	if run.turnID != turnID || run.scope == nil {
		return
	}
	var pending tools.ErrPermissionPending
	if errors.As(runErr, &pending) {
		run.scope.Pause(pending)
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

// legacyDesktopActionBlock keeps old tool entry points from admitting an
// action a second way while a turn owns it through task_capabilities.
func (s *sessionState) legacyDesktopActionBlock(ctx context.Context, desktopID, action string, coveredByScope bool) string {
	usage, _ := conversation.UsageContextFromContext(ctx)
	if action == "" || usage.SessionID != s.id || usage.TurnID == "" {
		return ""
	}
	record, err := s.getTurnRecord(usage.TurnID)
	if err != nil || record.Capabilities == nil || record.Capabilities.Authorization != "desktop_session_role" {
		return ""
	}
	capabilities := record.Capabilities
	switch {
	case capabilities.State == "revoked" || slices.Contains(capabilities.RevokedActions, action):
		return "this action was revoked for the turn"
	case capabilities.State == "unavailable" || capabilities.Resource != "work_context://"+desktopID:
		return "the turn's original desktop scope is unavailable"
	case capabilities.ActionHolds[action] == priorOutcomeUnknown:
		return "an earlier attempt of this action has an unknown outcome"
	case coveredByScope && slices.Contains(capabilities.Allowed, action):
		return "discover and select " + action + " with task_capabilities for this turn"
	}
	return ""
}

// RevokeTurnCapabilities closes task-local actions during execution or a resumable pause.
func (s *Service) RevokeTurnCapabilities(ctx context.Context, sessionID, turnID string) (toolruntime.TaskCapabilitySummary, error) {
	return s.revokeTurnCapabilities(ctx, sessionID, turnID, "")
}

// RevokeTurnCapability disallows one action for the remainder of the turn.
func (s *Service) RevokeTurnCapability(ctx context.Context, sessionID, turnID, action string) (toolruntime.TaskCapabilitySummary, error) {
	action = strings.TrimSpace(action)
	if action == "" {
		return toolruntime.TaskCapabilitySummary{}, newTurnNotFoundError(turnID)
	}
	return s.revokeTurnCapabilities(ctx, sessionID, turnID, action)
}

func (s *Service) revokeTurnCapabilities(ctx context.Context, sessionID, turnID, action string) (toolruntime.TaskCapabilitySummary, error) {
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return toolruntime.TaskCapabilitySummary{}, err
	}
	turnID = strings.TrimSpace(turnID)
	summary, ok := session.revokeTurnCapabilities(turnID, action)
	if !ok {
		return toolruntime.TaskCapabilitySummary{}, newTurnNotFoundError(turnID)
	}
	if err := s.writeSessionTurns(session); err != nil {
		return summary, err
	}
	s.emitTurnCapabilitiesChanged(session, turnID)
	if summary.PolicyVersion == desktopWorkerActionsPolicy && (action == "" || action == reviewDesktopArchitecture) {
		return summary, session.agent.CancelInputOnlyWorkers(context.WithoutCancel(ctx), sessionID, turnID, reviewDesktopArchitecture)
	}
	return summary, nil
}

func (s *sessionState) revokeTurnCapabilities(turnID, action string) (toolruntime.TaskCapabilitySummary, bool) {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	if run := s.capabilityRun; run.turnID == turnID && run.scope != nil {
		if action == "" {
			run.scope.Revoke()
		} else if !run.scope.RevokeAction(action) {
			return toolruntime.TaskCapabilitySummary{}, false
		}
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
	if action == "" {
		summary.State, summary.Active = "revoked", nil
	} else if !summary.RevokeAction(action) {
		return toolruntime.TaskCapabilitySummary{}, false
	}
	record.Capabilities = &summary
	return summary.Clone(), true
}
