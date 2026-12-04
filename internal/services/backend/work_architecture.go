package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/security"
	"github.com/tim5wang/godex/internal/toolruntime"
	"github.com/tim5wang/godex/internal/tools"
)

const deliveryArchitecturePreview = "architecture_preview"

// RunWorkArchitecture runs an interactive operation as the principal already
// authenticated by the transport. The backing node comes from the local host.
func (s *Service) RunWorkArchitecture(ctx context.Context, principal identity.Principal, contextID string, command workcontext.ArchitectureCommand) (workcontext.ArchitectureResult, error) {
	s.configMu.RLock()
	requireRevision := s.cfg != nil && s.cfg.Runtime.RequireArchitectureRevision
	s.configMu.RUnlock()
	if requireRevision && command.Action == identity.ArchitectureReplace && command.IfRevision == nil {
		return workcontext.ArchitectureResult{}, workcontext.ErrArchitectureRevisionRequired
	}
	nodeID := s.workArchitectureNode()
	return s.runWorkArchitecture(ctx, identity.Actor{Principal: principal, NodeID: nodeID}, nodeID, contextID, command)
}

// ReadWorkArchitecturePreview resolves a preview on the serving node for the authenticated viewer.
func (s *Service) ReadWorkArchitecturePreview(ctx context.Context, principal identity.Principal, contextID, previewID string) (workcontext.ArchitectureResult, error) {
	store, err := s.WorkContexts()
	if err != nil {
		return workcontext.ArchitectureResult{}, err
	}
	resource := identity.Resource{
		NodeID: s.workArchitectureNode(), ID: strings.TrimSpace(contextID),
		TenantID: principal.TenantID, OwnerID: principal.UserID,
	}
	return store.ReadArchitecturePreview(ctx, principal, resource, strings.TrimSpace(previewID), s.now())
}

func (s *Service) WorkArchitectureDeliveries(ctx context.Context, principal identity.Principal, contextID string) ([]workcontext.ArchitectureDeliveryCard, error) {
	store, err := s.WorkContexts()
	if err != nil {
		return nil, err
	}
	resource := identity.Resource{NodeID: s.workArchitectureNode(), ID: strings.TrimSpace(contextID),
		TenantID: principal.TenantID, OwnerID: principal.UserID}
	return store.ArchitectureDeliveries(ctx, principal, resource, s.now())
}

func (s *Service) DiscardWorkArchitecturePreview(ctx context.Context, principal identity.Principal, contextID, previewID string) error {
	store, err := s.WorkContexts()
	if err != nil {
		return err
	}
	resource := identity.Resource{NodeID: s.workArchitectureNode(), ID: strings.TrimSpace(contextID),
		TenantID: principal.TenantID, OwnerID: principal.UserID}
	return store.DiscardArchitecturePreview(ctx, principal, resource, strings.TrimSpace(previewID), s.now())
}

func (s *Service) workArchitectureNode() string {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	return s.localSessionNodeID()
}

func (s *Service) runWorkArchitecture(ctx context.Context, actor identity.Actor, nodeID, contextID string, command workcontext.ArchitectureCommand) (workcontext.ArchitectureResult, error) {
	store, err := s.WorkContexts()
	if err != nil {
		return workcontext.ArchitectureResult{}, err
	}
	resource := identity.Resource{
		NodeID: nodeID, ID: strings.TrimSpace(contextID),
		TenantID: actor.Principal.TenantID, OwnerID: actor.Principal.UserID,
	}
	result, decision, err := store.RunArchitecture(ctx, actor, resource, command, s.now())
	if !result.Replayed {
		s.auditArchitectureOperation(actor, resource, command, decision, result, err)
	}
	return result, err
}

func (s *Service) auditArchitectureOperation(actor identity.Actor, resource identity.Resource, command workcontext.ArchitectureCommand, decision identity.Decision, result workcontext.ArchitectureResult, err error) {
	outcome, severity := "completed", "info"
	if err != nil {
		outcome, severity = "rejected", "warning"
	}
	metadata := map[string]string{
		"tenant_id": resource.TenantID, "owner_id": resource.OwnerID,
		"node_id": resource.NodeID, "desktop_id": resource.ID,
		"actor_id": actor.Principal.UserID, "turn_id": actor.TurnID,
		"decision": decision.Reason, "outcome": outcome, "grant_id": decision.DelegationID,
	}
	if command.Action == identity.ArchitectureReplace {
		metadata["unconditional"] = strconv.FormatBool(command.IfRevision == nil)
	}
	if err == nil {
		metadata["revision"] = strconv.Itoa(result.Architecture.Revision)
		metadata["preview_id"] = result.PreviewID
	}
	s.appendSecurityEvent(security.SecurityEvent{
		Category: architectureAuditCategory, Action: string(command.Action), Severity: severity,
		SessionID: actor.SessionID, Source: actor.Principal.AuthMethod,
		Summary: "Desktop architecture operation " + outcome, Metadata: metadata,
	})
}

func (s *Service) callWorkArchitectureTool(ctx context.Context, sessionID, expectedDesktopID string, command workcontext.ArchitectureCommand) (tools.ToolResult, error) {
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return tools.ToolResult{}, err
	}
	usage, _ := conversation.UsageContextFromContext(ctx)
	if usage.SessionID != sessionID || usage.TurnID == "" {
		return tools.ToolResult{}, fmt.Errorf("%w: architecture tools require a session turn", workcontext.ErrArchitectureDenied)
	}
	// The runner sets the usage context, including a new turn ID on approval
	// resume. A resume can execute before that turn has a persisted record.
	store, err := s.WorkContexts()
	if err != nil {
		return tools.ToolResult{}, err
	}
	scope, contextID, err := store.SessionBinding(ctx, sessionID)
	if err != nil {
		return tools.ToolResult{}, err
	}
	if expectedDesktopID != "" && contextID != expectedDesktopID {
		return tools.ToolResult{}, fmt.Errorf("%w: desktop binding changed", workcontext.ErrArchitectureDenied)
	}
	if expectedDesktopID == "" {
		var action string
		switch command.Action {
		case identity.ArchitectureRead:
			action = readDesktopArchitecture
		case identity.ArchitecturePreview:
			action = previewDesktopArchitecture
		}
		if reason := session.legacyDesktopActionBlock(ctx, contextID, action, true); reason != "" {
			return tools.ToolResult{}, fmt.Errorf("%w: %s", workcontext.ErrArchitectureDenied, reason)
		}
	}
	owner := session.memoryOwner
	if owner.TenantID != scope.TenantID || owner.UserID != scope.OwnerID {
		return tools.ToolResult{}, workcontext.ErrNotFound
	}
	actor := identity.Actor{
		Principal: identity.Principal{TenantID: owner.TenantID, UserID: owner.UserID, Kind: identity.KindUser, AuthMethod: "session_turn"},
		NodeID:    session.ownerNodeID, SessionID: sessionID, TurnID: usage.TurnID, JobID: usage.JobID,
		Grant: identity.OperationGrantFromContext(ctx),
	}
	result, err := s.runWorkArchitecture(ctx, actor, s.workArchitectureNode(), contextID, command)
	if err != nil {
		return tools.ToolResult{}, err
	}
	raw, err := json.Marshal(result)
	output := tools.ToolResult{Text: string(raw), Structured: result}
	if expectedDesktopID != "" && result.PreviewID != "" {
		output.Metadata = map[string]any{
			toolruntime.TaskCapabilityReceiptDelivery: architecturePreviewDelivery(contextID, result.PreviewID),
		}
	}
	return output, err
}

func architecturePreviewDelivery(desktopID, previewID string) protocol.DeliveryRef {
	return protocol.DeliveryRef{Kind: deliveryArchitecturePreview, ResourceID: desktopID, ID: previewID}
}

// normalizeDesktopReceipts completes historical references when loading persisted turns.
func normalizeDesktopReceipts(summary *toolruntime.TaskCapabilitySummary) *toolruntime.TaskCapabilitySummary {
	if summary == nil || summary.PolicyVersion != desktopArchitecturePolicy || summary.Authorization != "desktop_session_role" {
		return summary
	}
	id, ok := strings.CutPrefix(summary.Resource, "work_context://")
	if !ok || id == "" {
		return summary
	}
	var normalized *toolruntime.TaskCapabilitySummary
	for i, receipt := range summary.Receipts {
		if receipt.Action == previewDesktopArchitecture && receipt.Status == "completed" && receipt.Ref != "" && receipt.Delivery == (protocol.DeliveryRef{}) {
			if normalized == nil {
				value := summary.Clone()
				normalized = &value
			}
			normalized.Receipts[i].Delivery = architecturePreviewDelivery(id, receipt.Ref)
		}
	}
	if normalized != nil {
		return normalized
	}
	return summary
}

func architectureToolAction(action string) identity.Action {
	switch action {
	case "read":
		return identity.ArchitectureRead
	case "preview":
		return identity.ArchitecturePreview
	case "commit":
		return identity.ArchitectureCommit
	case "withdraw":
		return identity.ArchitectureWithdraw
	default:
		return ""
	}
}

type workArchitectureArgs struct {
	Action string `json:"action"`
	workcontext.ArchitectureCommand
}

func (s *Service) newWorkArchitectureTool(sessionID string) tools.Tool {
	spec := tools.NewToolSpec("work_architecture", "Read or preview the current desktop architecture. For a preview supply if_revision and a whole draft. Give the returned preview ID to the owner. Commit and withdraw require a matching host grant.", workArchitectureToolSchema(), nil)
	return tools.NewTypedTool(spec, func(ctx context.Context, input workArchitectureArgs) (tools.ToolResult, error) {
		input.ArchitectureCommand.Action = architectureToolAction(input.Action)
		return s.callWorkArchitectureTool(ctx, sessionID, "", input.ArchitectureCommand)
	})
}

func workArchitectureToolSchema() map[string]any {
	text := map[string]string{"type": "string"}
	return map[string]any{
		"type": "object", "required": []string{"action"},
		"properties": map[string]any{
			"action":      map[string]any{"type": "string", "enum": []string{"read", "preview", "commit", "withdraw"}},
			"if_revision": map[string]string{"type": "integer"},
			"preview_id":  text, "idempotency_key": text,
			"draft": architectureDraftSchema(),
		},
	}
}

func architectureDraftSchema() map[string]any {
	text := map[string]string{"type": "string"}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"nodes": map[string]any{"type": "array", "items": map[string]any{
				"type": "object", "required": []string{"id", "name", "kind"},
				"properties": map[string]any{
					"id": text, "name": text, "parent_id": text, "note": text,
					"kind":  map[string]any{"type": "string", "enum": workcontext.ValidArchitectureKinds},
					"paths": map[string]any{"type": "array", "items": text},
				},
			}},
			"edges": map[string]any{"type": "array", "description": "Directed flows between node ids (calls, data, hand-offs), as the real system works. Containment is parent_id, not an edge.", "items": map[string]any{
				"type": "object", "required": []string{"from", "to"},
				"properties": map[string]any{"from": text, "to": text, "label": text},
			}},
		},
	}
}
