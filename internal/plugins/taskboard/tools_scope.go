package taskboard

import (
	"context"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/tools"
)

// CardScope narrows the taskboard tool to ONE work desktop's delegated cards.
//
// Why a scope at all: the board is a single global ledger and Ledger.ListCards
// filters only by project/status/urgency — there is no owner dimension. That is
// right for a PJM, whose job is the whole board, and wrong for a lead
// conversation: an unscoped tool would let one desktop's main conversation read
// and mutate every other desktop's cards.
//
// The rule is "only what THIS desktop delegated", deliberately not "same
// project": projects are shared work areas, so project scoping still crosses
// desktops.
type CardScope struct {
	// Desktop names the stream in refusals, so the refusal is actionable rather
	// than looking like a storage bug.
	Desktop string
	// Delegated reports whether this desktop delegated cardID. A callback rather
	// than a snapshot: a card delegated later in the same conversation must become
	// visible immediately, without remounting the tool.
	Delegated   func(cardID string) bool
	CheckAction func(context.Context, string) error
}

// allows reports whether this desktop may act on cardID.
//
// A nil scope means "unscoped" and is handled by the caller; a scope with no
// Delegated callback fails CLOSED, because a missing window must never read as
// "everything".
func (s *CardScope) allows(cardID string) bool {
	if s == nil {
		return true
	}
	cardID = strings.TrimSpace(cardID)
	if cardID == "" {
		return false
	}
	if s.Delegated == nil {
		return false
	}
	return s.Delegated(cardID)
}

// refuse builds the out-of-scope error, naming the card and the desktop.
func (s *CardScope) refuse(cardID, action string) error {
	desktop := strings.TrimSpace(s.Desktop)
	if desktop == "" {
		desktop = "this desktop"
	}
	return fmt.Errorf("taskboard: card %s was not delegated from %s, so %s is refused; only the human and the PJM session can act on the whole board",
		strings.TrimSpace(cardID), desktop, action)
}

// scopeAllowsAction reports whether the action may run under this scope at all.
//
// Widened to every card by nature: reconcile sweeps all executions on the board
// and cannot be narrowed to one desktop's cards, so it is refused rather than
// silently answering a partial report. list/status/create name no existing card
// (list is filtered afterwards), so they pass the gate.
func (s *CardScope) scopeAllowsAction(action string) error {
	if s == nil {
		return nil
	}
	if action == actionReconcile {
		return fmt.Errorf("taskboard: reconcile sweeps the whole board and is not available from a work desktop (%s); use observe on one of its delegated cards", strings.TrimSpace(s.Desktop))
	}
	if action == actionStatus || action == actionCreate {
		return fmt.Errorf("taskboard: action %s requires the full board; use the current desktop's delegation tools", action)
	}
	return nil
}

// filterScopedCards keeps only the cards this desktop delegated.
//
// Shared by list (the browse surface) so what the agent reads matches what it may
// act on: an unfiltered list would advertise cards that every subsequent action
// then refuses.
func filterScopedCards(cards []compactCard, scope *CardScope) []compactCard {
	if scope == nil {
		return cards
	}
	kept := make([]compactCard, 0, len(cards))
	for _, card := range cards {
		if scope.allows(card.ID) {
			kept = append(kept, card)
		}
	}
	return kept
}

// filterTaskboardList rewrites a list result in place down to the scoped cards,
// recomputing count so the number the agent reads matches the rows it can see.
func filterTaskboardList(result tools.ToolResult, scope *CardScope) tools.ToolResult {
	raw, ok := result.Structured.(map[string]any)
	if !ok {
		return result
	}
	cards, ok := raw["cards"].([]compactCard)
	if !ok {
		return result
	}
	kept := filterScopedCards(cards, scope)
	raw["cards"] = kept
	raw["count"] = len(kept)
	return result
}

// guardCard gates one action that names an existing card.
//
// Kept as a single call site in dispatchTaskboard rather than per action: writing
// the check inside each handler is how one handler ends up unscoped.
func guardCard(scope *CardScope, action, cardID string) error {
	if scope == nil {
		return nil
	}
	if strings.TrimSpace(cardID) == "" {
		// No card named: let the handler produce its own "card_id required" error,
		// which is the more accurate complaint.
		return nil
	}
	if scope.allows(cardID) {
		return nil
	}
	return scope.refuse(cardID, action)
}
