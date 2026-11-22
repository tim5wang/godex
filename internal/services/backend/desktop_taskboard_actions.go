package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/toolruntime"
)

const (
	readDesktopCard          = "desktop_card_read"
	previewDesktopDelegation = "desktop_delegation_preview"
	startDesktopDelegation   = "desktop_delegation_start"
)

func isDesktopTaskboardAction(name string) bool {
	switch name {
	case readDesktopCard, previewDesktopDelegation, startDesktopDelegation:
		return true
	default:
		return false
	}
}

func desktopLeadMatches(ctx context.Context, store *workcontext.Store, scope workcontext.Scope, desktopID, sessionID string) bool {
	currentScope, currentDesktop, err := desktopLeadBinding(ctx, store, sessionID)
	return err == nil && currentScope == scope && currentDesktop == desktopID
}

func desktopLeadBinding(ctx context.Context, store *workcontext.Store, sessionID string) (workcontext.Scope, string, error) {
	scope, desktopID, err := store.SessionBinding(ctx, sessionID)
	if err != nil {
		return workcontext.Scope{}, "", err
	}
	role, err := store.SessionRole(ctx, scope, desktopID, sessionID)
	if err != nil || role != "lead" {
		return workcontext.Scope{}, "", workcontext.ErrNotFound
	}
	return scope, desktopID, nil
}

type desktopTaskboardArgs struct {
	CardID     string `json:"card_id"`
	PreviewRef string `json:"preview_ref"`
}

func (s *Service) desktopTaskboardActions(session *sessionState, store *workcontext.Store, scope workcontext.Scope, desktopID, turnID string) []toolruntime.Tool {
	ledger := s.TaskboardLedger()
	if ledger == nil {
		return nil
	}
	executor := NewTaskboardExecutor(s, ledger)
	owner := memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID}
	readCard := func(ctx context.Context, id string) (taskboard.Card, error) {
		if caller, ok := memory.OwnerFromContext(ctx); ok && caller != owner {
			return taskboard.Card{}, workcontext.ErrNotFound
		}
		cardScope, cardDesktop, err := store.DelegationBinding(ctx, strings.TrimSpace(id))
		if err != nil {
			return taskboard.Card{}, err
		}
		if cardScope != scope || cardDesktop != desktopID || !desktopLeadMatches(ctx, store, scope, desktopID, session.id) {
			return taskboard.Card{}, workcontext.ErrNotFound
		}
		card, err := ledger.GetCard(strings.TrimSpace(id))
		if err != nil {
			return taskboard.Card{}, err
		}
		if card.Deleted || card.CreatedBy != workActor(scope) {
			return taskboard.Card{}, workcontext.ErrNotFound
		}
		return card, nil
	}
	build := func(name, description string, apply func(context.Context, taskboard.Card, desktopTaskboardArgs) (toolruntime.ToolResult, error)) toolruntime.Tool {
		fields := map[string]any{"card_id": map[string]string{"type": "string"}}
		required := []string{"card_id"}
		if name == startDesktopDelegation {
			fields["preview_ref"] = map[string]string{"type": "string"}
			required = append(required, "preview_ref")
		}
		return toolruntime.NewTypedTool(toolruntime.NewToolSpec(name, description,
			map[string]any{"type": "object", "properties": fields, "required": required}, nil),
			func(ctx context.Context, args desktopTaskboardArgs) (toolruntime.ToolResult, error) {
				card, err := readCard(ctx, args.CardID)
				if err != nil {
					return toolruntime.ToolResult{}, err
				}
				ownerCtx := memory.WithOwner(ctx, owner)
				return apply(ownerCtx, card, args)
			})
	}
	return []toolruntime.Tool{
		build(readDesktopCard, "Read one task card already delegated by this desktop.", func(_ context.Context, card taskboard.Card, _ desktopTaskboardArgs) (toolruntime.ToolResult, error) {
			return toolruntime.ToolResult{Structured: card}, nil
		}),
		build(previewDesktopDelegation, "Preview how an existing desktop card would be dispatched. Returns its revision, workspace, template and a preview reference.", func(ctx context.Context, card taskboard.Card, _ desktopTaskboardArgs) (toolruntime.ToolResult, error) {
			plan, err := executor.prepareDesktopDispatch(ctx, card)
			if err != nil {
				return toolruntime.ToolResult{}, err
			}
			ref := desktopDispatchPreviewRef(session.id, turnID, plan)
			return toolruntime.ToolResult{
				Structured: map[string]any{"preview_ref": ref, "dispatch": plan},
				Metadata:   map[string]any{toolruntime.TaskCapabilityReceiptRef: ref},
			}, nil
		}),
		build(startDesktopDelegation, "Start a previously previewed card after the user authorizes execution. Accepts a preview reference from this turn. The card remains subject to human acceptance.", func(ctx context.Context, card taskboard.Card, args desktopTaskboardArgs) (toolruntime.ToolResult, error) {
			return executor.startDesktopDispatch(ctx, session, turnID, card, args.PreviewRef)
		}),
	}
}

func (e *TaskboardExecutor) prepareDesktopDispatch(ctx context.Context, card taskboard.Card) (taskboardDispatchPlan, error) {
	if card.Blocked || card.Status == taskboard.StatusDone || card.Status == taskboard.StatusInReview || card.HasRunningExecution() {
		return taskboardDispatchPlan{}, taskboard.ErrInvalidTransition
	}
	plan, err := e.prepareDispatch(ctx, card)
	if err == nil && plan.desktopArchived {
		return taskboardDispatchPlan{}, workcontext.ErrArchived
	}
	if errors.Is(err, taskboard.ErrPathConflict) {
		err = taskboard.ErrPathConflict
	}
	return plan, err
}

func desktopDispatchPreviewRef(sessionID, turnID string, plan taskboardDispatchPlan) string {
	raw, _ := json.Marshal([]any{sessionID, turnID, plan})
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func (e *TaskboardExecutor) startDesktopDispatch(ctx context.Context, session *sessionState, turnID string, card taskboard.Card, ref string) (toolruntime.ToolResult, error) {
	record, err := session.getTurnRecord(turnID)
	if err != nil || ref == "" || record.Capabilities == nil || !slices.ContainsFunc(record.Capabilities.Receipts, func(receipt toolruntime.TaskCapabilityReceipt) bool {
		return receipt.Action == previewDesktopDelegation && receipt.Status == "completed" && receipt.Ref == ref
	}) {
		return toolruntime.ToolResult{}, fmt.Errorf("%w: a completed dispatch preview from this turn is required", workcontext.ErrInvalid)
	}
	executionID := "exec-" + card.ID + "-" + ref
	if execution, found := findExecution(card, executionID); found {
		return desktopDispatchResult(card.ID, execution), nil
	}
	plan, err := e.prepareDesktopDispatch(ctx, card)
	if err != nil {
		return toolruntime.ToolResult{}, err
	}
	if ref != desktopDispatchPreviewRef(session.id, turnID, plan) {
		return toolruntime.ToolResult{}, fmt.Errorf("%w: the dispatch changed since preview", taskboard.ErrVersionConflict)
	}
	execution, err := e.executeDispatchPlan(ctx, card, plan, executionID, true)
	if err != nil {
		return toolruntime.ToolResult{}, err
	}
	return desktopDispatchResult(card.ID, execution), nil
}

func desktopDispatchResult(cardID string, execution taskboard.Execution) toolruntime.ToolResult {
	result := map[string]string{"card_id": cardID, "execution_id": execution.ID, "session_id": execution.SessionID, "status": execution.Status}
	if execution.Host != nil && execution.Host.TurnID != "" {
		result["turn_id"] = execution.Host.TurnID
	}
	if execution.DeliveryID != "" {
		result["delivery_id"] = execution.DeliveryID
	}
	if execution.RetryOf != "" {
		result["retry_of"] = execution.RetryOf
	}
	return toolruntime.ToolResult{
		Structured: result,
		Metadata: map[string]any{toolruntime.TaskCapabilityReceiptDelivery: protocol.DeliveryRef{
			Kind: "taskboard_execution", ResourceID: cardID, ID: execution.ID,
		}},
	}
}
