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
	// Authorize resolves the lead and returns the card membership check for
	// this call. A missing check denies access.
	Authorize func(context.Context, string) (func(string) bool, error)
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
// Reconcile, status and create require the whole board. List is filtered below.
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

// filterTaskboardList rewrites a list result in place down to the scoped cards,
// recomputing count so the number the agent reads matches the rows it can see.
func filterTaskboardList(result tools.ToolResult, allows func(string) bool) tools.ToolResult {
	raw, ok := result.Structured.(map[string]any)
	if !ok {
		return result
	}
	cards, ok := raw["cards"].([]compactCard)
	if !ok {
		return result
	}
	kept := make([]compactCard, 0, len(cards))
	for _, card := range cards {
		if allows(card.ID) {
			kept = append(kept, card)
		}
	}
	raw["cards"] = kept
	raw["count"] = len(kept)
	return result
}

// guardCard gates one action that names an existing card.
//
// Kept as a single call site in dispatchTaskboard rather than per action: writing
// the check inside each handler is how one handler ends up unscoped.
func guardCard(scope *CardScope, allows func(string) bool, action, cardID string) error {
	if scope == nil {
		return nil
	}
	if strings.TrimSpace(cardID) == "" {
		// No card named: let the handler produce its own "card_id required" error,
		// which is the more accurate complaint.
		return nil
	}
	if allows(cardID) {
		return nil
	}
	return scope.refuse(cardID, action)
}
