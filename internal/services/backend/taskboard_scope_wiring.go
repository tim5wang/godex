package backend

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

// All work-desk sessions keep the scoped registration, even before they bind
// to a desktop. Activating or restoring the bundle must never widen it.
func (s *Service) scopeTaskboardForSession(a *agent.Agent, session *sessionState) {
	if strings.TrimSpace(session.locator.Metadata["template"]) != templates.BuiltinWorkDesk {
		return
	}
	resolveLead := func(ctx context.Context) (*workcontext.Store, workcontext.Scope, string, error) {
		store, err := s.WorkContexts()
		if err != nil {
			return nil, workcontext.Scope{}, "", err
		}
		scope, desktopID, err := desktopLeadBinding(ctx, store, session.id)
		if err != nil || scope.TenantID != session.memoryOwner.TenantID || scope.OwnerID != session.memoryOwner.UserID {
			return nil, workcontext.Scope{}, "", workcontext.ErrNotFound
		}
		return store, scope, desktopID, nil
	}
	a.SetTaskboardScope(&taskboard.CardScope{
		Desktop: "current work desktop",
		Authorize: func(ctx context.Context, action string) (func(string) bool, error) {
			store, scope, desktopID, err := resolveLead(ctx)
			if err != nil {
				return nil, err
			}
			var scopedAction string
			switch action {
			case "get", "list", "observe":
				scopedAction = readDesktopCard
			case "dispatch", "retry":
				scopedAction = startDesktopDelegation
			}
			if reason := session.legacyDesktopActionBlock(ctx, desktopID, scopedAction, action == "get" || action == "dispatch"); reason != "" {
				return nil, fmt.Errorf("taskboard: %s", reason)
			}
			if action == "list" {
				cards, err := store.DelegatedCardIDs(ctx, scope, desktopID)
				return func(cardID string) bool { return cards[cardID] }, err
			}
			return func(cardID string) bool {
				cardScope, cardDesktop, err := store.DelegationBinding(ctx, cardID)
				return err == nil && cardScope == scope && cardDesktop == desktopID
			}, nil
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, _, _, err := resolveLead(ctx); err != nil {
		a.DeactivateTaskboard()
	}
}
