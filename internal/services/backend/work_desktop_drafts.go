package backend

import (
	"context"
	"errors"
	"strings"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/toolruntime"
)

const (
	proposeDesktopAction = "create_desktop_draft"
	deliveryDesktopDraft = "desktop_create_draft"
)

func (s *Service) unboundDesktopTaskCapabilities(ctx context.Context, session *sessionState, turnID, source string) *toolruntime.TaskCapabilities {
	switch message.EnvelopeSource(source) {
	case message.SourceWeb, message.SourceTUI, message.SourceCLI:
	default:
		return nil
	}
	nodeID := s.workArchitectureNode()
	if session.locator.Metadata["template"] != templates.BuiltinWorkDesk ||
		!session.agent.AllowsDesktopTaskActions() || session.ownerNodeID != nodeID || session.memoryOwner.UserID == "" {
		return nil
	}
	store, err := s.WorkContexts()
	if err != nil {
		return nil
	}
	isUnbound := func(ctx context.Context) bool {
		_, _, err := store.SessionBinding(ctx, session.id)
		return errors.Is(err, workcontext.ErrNotFound)
	}
	if !isUnbound(ctx) {
		return nil
	}
	scope := workcontext.Scope{TenantID: session.memoryOwner.TenantID, OwnerID: session.memoryOwner.UserID}
	action := toolruntime.NewTypedTool(toolruntime.NewToolSpec(proposeDesktopAction,
		"Prepare a desktop for the owner to review. The proposal may include linking this conversation on confirmation.", map[string]any{
			"type": "object", "required": []string{"title", "goal", "bind_session"},
			"properties": map[string]any{
				"title": map[string]string{"type": "string"}, "goal": map[string]string{"type": "string"},
				"background": map[string]string{"type": "string"}, "bind_session": map[string]string{"type": "boolean"},
			},
		}, nil), func(ctx context.Context, input workcontext.DesktopDraftInput) (toolruntime.ToolResult, error) {
		draft, err := store.ProposeDesktop(ctx, scope, nodeID, session.id, turnID, input)
		if err != nil {
			return toolruntime.ToolResult{}, err
		}
		return toolruntime.ToolResult{Structured: draft, Metadata: map[string]any{
			toolruntime.TaskCapabilityReceiptDelivery: protocol.DeliveryRef{
				Kind: deliveryDesktopDraft, ResourceID: session.id, ID: draft.ID,
			},
		}}, nil
	})
	return toolruntime.NewTaskCapabilities("session://"+session.id, "desktop-setup/v1", "unbound_desktop_session", 1,
		func(ctx context.Context, _ string) bool {
			usage, _ := conversation.UsageContextFromContext(ctx)
			return usage.SessionID == session.id && usage.TurnID == turnID && usage.JobID == "" &&
				s.workArchitectureNode() == nodeID && session.agent.AllowsDesktopTaskActions() && isUnbound(ctx)
		}, action)
}

// ReadDesktopDraft resolves a proposal for the current authenticated desktop owner.
func (s *Service) ReadDesktopDraft(ctx context.Context, principal identity.Principal, id string) (workcontext.DesktopDraft, error) {
	if !principal.Valid() || (principal.Kind != identity.KindUser && !principal.IsHumanOperator()) {
		return workcontext.DesktopDraft{}, workcontext.ErrDesktopDraftDenied
	}
	store, err := s.WorkContexts()
	if err != nil {
		return workcontext.DesktopDraft{}, err
	}
	scope := workcontext.Scope{TenantID: principal.TenantID, OwnerID: principal.UserID}
	return store.GetDesktopDraft(ctx, scope, s.workArchitectureNode(), strings.TrimSpace(id))
}

func (s *Service) ConfirmDesktopDraft(ctx context.Context, principal identity.Principal, id string) (workcontext.DesktopDraftReceipt, error) {
	draft, err := s.ReadDesktopDraft(ctx, principal, id)
	if err != nil {
		return workcontext.DesktopDraftReceipt{}, err
	}
	if draft.Result != nil {
		return *draft.Result, nil
	}
	nodeID := s.workArchitectureNode()
	scope := workcontext.Scope{TenantID: principal.TenantID, OwnerID: principal.UserID}
	if draft.Input.BindSession {
		ownerCtx := memory.WithOwner(ctx, memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID})
		_, err := s.OpenSessionRef(ownerCtx, SessionRef{OwnerNodeID: nodeID, SessionID: draft.SessionID})
		if err != nil {
			if errors.Is(err, ErrSessionNotFound) {
				err = workcontext.ErrNotFound
			}
			return workcontext.DesktopDraftReceipt{}, err
		}
	}
	store, err := s.WorkContexts()
	if err != nil {
		return workcontext.DesktopDraftReceipt{}, err
	}
	return store.CommitDesktopDraft(ctx, scope, nodeID, draft.ID)
}
