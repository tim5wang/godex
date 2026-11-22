package backend

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/toolruntime"
)

var ErrTemplateDraftDenied = errors.New("template draft requires a current operator")

const (
	inspectAgentTemplate  = "inspect_agent_template"
	proposeAgentTemplate  = "prepare_agent_template_draft"
	deliveryTemplateDraft = "agent_template_draft"
)

func templateDraftAction(name string) bool {
	return name == inspectAgentTemplate || name == proposeAgentTemplate
}

func (s *Service) templateDraftActions(session *sessionState, turnID, nodeID string) []toolruntime.Tool {
	owner := templates.TemplateDraftOwner{
		TenantID: session.memoryOwner.TenantID, UserID: session.memoryOwner.UserID, NodeID: nodeID,
	}
	str := map[string]string{"type": "string"}
	inspect := toolruntime.NewTypedTool(toolruntime.NewToolSpec(inspectAgentTemplate,
		"Inspect a template by ID and obtain its revision before proposing a change.", map[string]any{
			"type": "object", "required": []string{"id"}, "properties": map[string]any{"id": str},
		}, nil), func(_ context.Context, args struct {
		ID string `json:"id"`
	}) (toolruntime.ToolResult, error) {
		s.configMu.RLock()
		defer s.configMu.RUnlock()
		template, err := s.templateManager().InspectForDraft(args.ID)
		return toolruntime.ToolResult{Structured: template}, err
	})
	propose := toolruntime.NewTypedTool(toolruntime.NewToolSpec(proposeAgentTemplate,
		"Prepare an Agent template draft for the operator to review and publish. Include the inspected revision for an edit and use an empty revision for a new template.",
		templateDraftToolSchema(), nil), func(_ context.Context, args templates.TemplateDraftInput) (toolruntime.ToolResult, error) {
		s.configMu.RLock()
		defer s.configMu.RUnlock()
		if err := s.validateTemplateDraftTargets(args.Template); err != nil {
			return toolruntime.ToolResult{}, err
		}
		draft, err := s.templateManager().CreateDraft(owner, session.id, turnID, args)
		if err != nil {
			return toolruntime.ToolResult{}, err
		}
		return toolruntime.ToolResult{
			Structured: map[string]string{"draft_id": draft.ID, "template_id": draft.Proposed.Template.ID, "revision": draft.Proposed.Revision},
			Metadata: map[string]any{toolruntime.TaskCapabilityReceiptDelivery: protocol.DeliveryRef{
				Kind: deliveryTemplateDraft, ResourceID: draft.Proposed.Template.ID, ID: draft.ID,
			}},
		}, nil
	})
	return []toolruntime.Tool{inspect, propose}
}

func templateDraftToolSchema() map[string]any {
	str := map[string]string{"type": "string"}
	properties := map[string]any{}
	for _, name := range []string{"id", "name", "description", "avatar", "color", "persona", "profile", "base_prompt", "model_hint", "budget_hint", "memory", "engine", "project_dir"} {
		properties[name] = str
	}
	for _, name := range []string{"scenarios", "bundles", "tools", "step_task_actions", "write_scope", "mcp_servers", "skills", "packages"} {
		properties[name] = map[string]any{"type": "array", "items": str}
	}
	for _, name := range []string{"write_enabled", "trim_heavy_sections"} {
		properties[name] = map[string]string{"type": "boolean"}
	}
	return map[string]any{
		"type": "object", "required": []string{"schema_version", "if_revision", "template"},
		"properties": map[string]any{
			"schema_version": map[string]any{"type": "integer", "enum": []int{templates.TemplateDraftSchemaVersion}},
			"if_revision":    str,
			"template": map[string]any{
				"type": "object", "required": []string{"id", "name"}, "properties": properties,
			},
		},
	}
}

// validateTemplateDraftTargets runs with configMu held so the same registry
// snapshot is checked while creating and while approving a draft.
func (s *Service) validateTemplateDraftTargets(t templates.AgentTemplate) error {
	engine := templates.NormalizeEngineID(t.Engine)
	options := s.AgentTemplateFormOptions()
	if !slices.Contains(options.Engines, engine) {
		return fmt.Errorf("%w: engine %q is unavailable", templates.ErrTemplateDraftInvalid, engine)
	}
	if model := strings.TrimSpace(t.ModelHint); model != "" {
		if _, ok := s.cfg.ModelProfileByID(model); !ok {
			return fmt.Errorf("%w: select a configured model profile", templates.ErrTemplateDraftInvalid)
		}
	}
	for _, name := range t.Tools {
		if !slices.Contains(options.Tools, name) {
			return fmt.Errorf("%w: tool %q is unavailable", templates.ErrTemplateDraftInvalid, name)
		}
	}
	for _, name := range t.Bundles {
		if !slices.ContainsFunc(options.Bundles, func(bundle ToolBundleOption) bool { return bundle.Name == name }) {
			return fmt.Errorf("%w: tool bundle %q is unavailable", templates.ErrTemplateDraftInvalid, name)
		}
	}
	return nil
}

func (s *Service) ReadAgentTemplateDraft(principal identity.Principal, id string) (templates.TemplateDraft, error) {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	owner, err := s.templateDraftOperator(principal)
	if err != nil {
		return templates.TemplateDraft{}, err
	}
	return s.templateManager().GetDraft(owner, id)
}

func (s *Service) ApproveAgentTemplateDraft(principal identity.Principal, id string) (templates.TemplateSnapshot, error) {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	owner, err := s.templateDraftOperator(principal)
	if err != nil {
		return templates.TemplateSnapshot{}, err
	}
	return s.templateManager().ApproveDraft(owner, id, s.validateTemplateDraftTargets)
}

func (s *Service) templateDraftOperator(principal identity.Principal) (templates.TemplateDraftOwner, error) {
	if !principal.IsHumanOperator() {
		return templates.TemplateDraftOwner{}, ErrTemplateDraftDenied
	}
	return templates.TemplateDraftOwner{TenantID: principal.TenantID, UserID: principal.UserID, NodeID: s.localSessionNodeID()}, nil
}
