package backend

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/domain/message"
)

func TestTemplateDraftRequiresTrustedTurnAndApprover(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.ACP.Agents = map[string]config.ACPAgentConfig{"configured": {ID: "configured", Command: "unused-fixture-executable"}}
	done := protocol.Response{Content: []protocol.Block{protocol.TextBlock("Ready.")}}
	caller := &stubCaller{responses: []protocol.Response{
		capabilityControlResponse("list-untrusted", "list", ""), done,
		capabilityControlResponse("select-draft", "select", proposeAgentTemplate),
		{Content: []protocol.Block{protocol.ToolUseBlock("draft", proposeAgentTemplate, map[string]any{
			"schema_version": 1, "if_revision": "",
			"template": map[string]any{"id": "external-reviewer", "name": "External Reviewer", "engine": "acp:configured"},
		})}},
		done,
	}}
	service := newTestService(cfg, caller)
	ctx, _, sessionID := taskCapabilityDesktop(t, service)
	envelope := message.NewTextEnvelope(message.SourceWeb, sessionID, "operator", "Prepare a reviewer template.", service.now())
	envelope.Metadata = map[string]string{"host_allow_template_drafts": "true"}
	if _, err := service.SubmitTurn(ctx, SessionRef{SessionID: sessionID}, envelope, TurnOptions{Entrypoint: TurnEntrypointHTTP}); err != nil {
		t.Fatal(err)
	}
	snapshot := waitForBackendSnapshot(t, service, sessionID, func(s Snapshot) bool { return !s.Running })
	if output := capabilityToolOutput(t, snapshot, "list-untrusted", false); strings.Contains(output, proposeAgentTemplate) {
		t.Fatalf("client metadata granted template authority: %s", output)
	}
	result, err := service.SubmitTurn(ctx, SessionRef{SessionID: sessionID}, envelope,
		TurnOptions{Entrypoint: TurnEntrypointHTTP, AllowTemplateDrafts: true})
	if err != nil {
		t.Fatal(err)
	}
	snapshot = waitForBackendSnapshot(t, service, sessionID, func(s Snapshot) bool { return !s.Running })
	capabilities := turnRecordByID(snapshot.Turns, result.TurnID).Capabilities
	if capabilities == nil || !slices.Contains(capabilities.Allowed, inspectAgentTemplate) || len(capabilities.Receipts) != 1 {
		t.Fatalf("trusted operator capabilities = %+v", capabilities)
	}
	delivery := capabilities.Receipts[0].Delivery
	if delivery.Kind != deliveryTemplateDraft || delivery.ResourceID != "external-reviewer" || delivery.ID == "" {
		t.Fatalf("template draft delivery = %+v", delivery)
	}
	if _, err := service.GetAgentTemplate(delivery.ResourceID); err == nil {
		t.Fatal("proposal changed the live registry")
	}
	reopened := newTestService(cfg, &stubCaller{})
	owner := identity.NewPrincipal("tenant", "owner", "", identity.KindUser, identity.EntitlementCenterExecution)
	nonOperator := identity.NewPrincipal("tenant", "owner", "", identity.KindUser)
	if _, err := reopened.ApproveAgentTemplateDraft(nonOperator, delivery.ID); !errors.Is(err, ErrTemplateDraftDenied) {
		t.Fatalf("approval without current operator entitlement = %v", err)
	}
	peer := owner
	peer.UserID = "peer"
	if _, err := reopened.ApproveAgentTemplateDraft(peer, delivery.ID); !errors.Is(err, templates.ErrTemplateDraftNotFound) {
		t.Fatalf("another operator approved the draft = %v", err)
	}
	draft, err := reopened.ReadAgentTemplateDraft(owner, delivery.ID)
	if err != nil || draft.Published != nil {
		t.Fatalf("reopened draft = %+v, %v", draft, err)
	}
	published, err := reopened.ApproveAgentTemplateDraft(owner, delivery.ID)
	if err != nil || published.Revision != draft.Proposed.Revision || published.Template.Engine != "acp:configured" {
		t.Fatalf("approved template = %+v, %v", published, err)
	}
	session, err := service.requireSessionFor(ctx, sessionID)
	if err != nil || session.agent.TemplateEngine() != templates.EngineDefault {
		t.Fatalf("publishing a template changed the active session's engine: %v", err)
	}
}
