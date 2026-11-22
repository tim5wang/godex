package backend

import (
	"errors"
	"slices"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

func TestDesktopDraftDiscoveryConfirmationAndRestart(t *testing.T) {
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		caller := &stubCaller{responses: []protocol.Response{
			capabilityControlResponse("discover", "list", ""),
			capabilityControlResponse("choose", "select", proposeDesktopAction),
			{Content: []protocol.Block{protocol.ToolUseBlock("propose", proposeDesktopAction, map[string]any{
				"title": "Orders work", "goal": "Track delivery", "bind_session": true,
			})}},
			{Content: []protocol.Block{protocol.TextBlock("Desktop draft ready for review.")}},
		}}
		service := newTestService(cfg, caller)
		scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
		ctx := memory.WithOwner(t.Context(), memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID})
		locator := SessionLocator{Channel: "web", Key: "unbound-workdesk", Metadata: map[string]string{"template": templates.BuiltinWorkDesk}}
		opened, err := service.OpenSession(ctx, locator)
		if err != nil {
			t.Fatal(err)
		}
		turn := submitCapabilityTestTurn(t, ctx, service, opened.SessionID, "Prepare a working desktop to track orders.")
		snapshot := waitForBackendSnapshot(t, service, opened.SessionID, func(s Snapshot) bool { return !s.Running })
		record := turnRecordByID(snapshot.Turns, turn.TurnID)
		if record.Capabilities == nil || record.Capabilities.State != "released" || len(record.Capabilities.Receipts) != 1 {
			t.Fatalf("capability receipt = %+v", record.Capabilities)
		}
		delivery := record.Capabilities.Receipts[0].Delivery
		if delivery.Kind != deliveryDesktopDraft || delivery.ResourceID != opened.SessionID || delivery.ID == "" {
			t.Fatalf("unexpected draft delivery: %+v", delivery)
		}
		caller.mu.Lock()
		first, selected := taskSchemaNames(caller.requests[0]), taskSchemaNames(caller.requests[2])
		caller.mu.Unlock()
		if !slices.Equal(first, []string{taskCapabilitiesControl}) ||
			!slices.Equal(selected, []string{taskCapabilitiesControl, proposeDesktopAction}) {
			t.Fatalf("draft schema was not projected on demand: %v, %v", first, selected)
		}
		reopened := newTestService(cfg, &stubCaller{})
		principal := identity.NewPrincipal(scope.TenantID, scope.OwnerID, "", identity.KindUser)
		peer := principal
		peer.UserID = "peer"
		if _, err := reopened.ReadDesktopDraft(ctx, peer, delivery.ID); !errors.Is(err, workcontext.ErrNotFound) {
			t.Fatalf("cross-owner draft read error = %v", err)
		}
		watch := principal
		watch.Kind = identity.KindWatch
		if _, err := reopened.ConfirmDesktopDraft(ctx, watch, delivery.ID); !errors.Is(err, workcontext.ErrDesktopDraftDenied) {
			t.Fatalf("read-only confirmation error = %v", err)
		}
		draft, err := reopened.ReadDesktopDraft(ctx, principal, delivery.ID)
		if err != nil || draft.Result != nil || !draft.Input.BindSession {
			t.Fatalf("reopened draft = %+v, %v", draft, err)
		}
		receipt, err := reopened.ConfirmDesktopDraft(ctx, principal, delivery.ID)
		if err != nil || receipt.Link == nil || receipt.Link.SessionID != opened.SessionID || receipt.Context.Title != "Orders work" {
			t.Fatalf("confirmation = %+v, %v", receipt, err)
		}
	})
}
