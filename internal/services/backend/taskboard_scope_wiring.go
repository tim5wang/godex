package backend

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

// scopeTaskboardForSession decides what the board looks like for ONE work-desk
// session. Called at session load, after the template is applied.
//
// Three outcomes, and the middle one is the point:
//   - the LEAD gets the tool scoped to its own delegated cards;
//   - a work-desk session that is NOT the lead (a member, or a stream whose lead
//     is another conversation) gets the tool REMOVED. It has no delegation window,
//     and the ledger is global, so leaving the unscoped tool mounted would expose
//     every desktop's cards;
//   - anything else (a PJM, a plain session) is left exactly as it was — their
//     template already decided, and the PJM legitimately needs the whole board.
func (s *Service) scopeTaskboardForSession(a *agent.Agent, sessionID, templateID string) {
	if s == nil || a == nil {
		return
	}
	if strings.TrimSpace(templateID) != templates.BuiltinWorkDesk {
		return
	}
	if s.mountScopedTaskboard(a, sessionID) {
		return
	}
	// Not the lead (or not linked yet): the work-desk template names taskboard, so
	// it is mounted unscoped right now and must be taken back.
	a.DeactivateTaskboard()
}

// mountScopedTaskboard replaces a LEAD conversation's taskboard tool with one
// narrowed to the desktop it leads.
//
// Why the lead needs the tool at all: the lead is what the user talks to when
// work is delegated, so it has to be able to read the card it delegated, retry a
// dead run, annotate it, and check acceptance items. Without the tool the lead
// cannot close a delegation — it can only describe it.
//
// Why is it scoped: the taskboard ledger is ONE global file, and ListCards has no
// owner dimension (it filters only by project/status/urgency). An unscoped mount
// would therefore let a lead read and mutate every other desktop's cards. The
// scope is "only the cards this desktop delegated", deliberately not "same
// project" — projects are shared work areas, so project scoping still crosses
// desktops.
//
// A non-lead (worker) gets nothing here: workers are meant to work their own card,
// not to browse the board. A PJM keeps its unscoped registration because its
// template activates the bundle normally and this only ever re-mounts for leads.
func (s *Service) mountScopedTaskboard(a *agent.Agent, sessionID string) bool {
	if s == nil || a == nil || s.TaskboardLedger() == nil {
		return false
	}
	store, err := s.WorkContexts()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	scope, contextID, err := store.SessionBinding(ctx, sessionID)
	if err != nil || strings.TrimSpace(contextID) == "" {
		return false
	}
	role, err := store.SessionRole(ctx, scope, contextID, sessionID)
	if err != nil || role != "lead" {
		return false
	}
	desktop := contextID
	if detail, detailErr := store.Get(ctx, scope, contextID); detailErr == nil {
		if title := strings.TrimSpace(detail.Context.Title); title != "" {
			desktop = title
		}
	}
	// The window is read at call time, so a card delegated later in the same
	// conversation is usable immediately without re-mounting the tool.
	cardScope := &taskboard.CardScope{
		Desktop: desktop,
		CheckAction: func(ctx context.Context, action string) error {
			if !desktopLeadMatches(ctx, store, scope, contextID, sessionID) {
				return workcontext.ErrNotFound
			}
			var scopedAction string
			switch action {
			case "get", "list", "observe":
				scopedAction = readDesktopCard
			case "dispatch", "retry":
				scopedAction = startDesktopDelegation
			default:
				return nil
			}
			usage, _ := conversation.UsageContextFromContext(ctx)
			if session, err := s.requireSession(sessionID); err == nil && usage.SessionID == sessionID {
				if reason := session.desktopTaskActionBlock(usage.TurnID, scopedAction); reason != "" {
					return fmt.Errorf("taskboard: %s", reason)
				}
			}
			return nil
		},
		Delegated: func(cardID string) bool {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			ids, idErr := store.DelegatedCardIDs(ctx, scope, contextID)
			if idErr != nil {
				// Fail closed: a store error must not widen the window to the whole
				// board. The refusal the agent sees is actionable and the log says why.
				logger.Warnf("taskboard scope: delegated cards for %s: %v", contextID, idErr)
				return false
			}
			return ids[strings.TrimSpace(cardID)]
		},
	}
	a.SetTaskboardScope(cardScope)
	return true
}
