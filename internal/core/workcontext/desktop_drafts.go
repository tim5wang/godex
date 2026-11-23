package workcontext

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var ErrDesktopDraftDenied = errors.New("work context: desktop draft operation denied")

type DesktopDraftInput struct {
	ContextInput
	BindSession bool `json:"bind_session"`
}

type DesktopDraft struct {
	ID        string               `json:"id"`
	SessionID string               `json:"session_id"`
	TurnID    string               `json:"turn_id"`
	CreatedAt string               `json:"created_at"`
	Input     DesktopDraftInput    `json:"input"`
	Result    *DesktopDraftReceipt `json:"result,omitempty"`
}

type DesktopDraftReceipt struct {
	Context Context      `json:"context"`
	Link    *SessionLink `json:"link,omitempty"`
}

// ProposeDesktop stores one immutable proposal for an unbound session turn.
// Repeating the same proposal after an uncertain result returns its original ID.
func (s *Store) ProposeDesktop(ctx context.Context, scope Scope, nodeID, sessionID, turnID string, input DesktopDraftInput) (DesktopDraft, error) {
	if err := checkScopeWritable(scope); err != nil {
		return DesktopDraft{}, err
	}
	input.Title = strings.TrimSpace(input.Title)
	if input.Title == "" || len(input.Title) > 640 || len(input.Background) > 16<<10 || len(input.Goal) > 16<<10 {
		return DesktopDraft{}, fmt.Errorf("%w: invalid desktop draft title, background or goal", ErrInvalid)
	}
	if nodeID == "" || sessionID == "" || turnID == "" {
		return DesktopDraft{}, fmt.Errorf("%w: desktop drafts require a node, session and turn", ErrInvalid)
	}
	data, err := json.Marshal(input)
	if err != nil {
		return DesktopDraft{}, err
	}
	tenantID, ownerID := scopeArgs(scope)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DesktopDraft{}, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO wc_desktop_drafts(id,tenant_id,owner_id,node_id,session_id,turn_id,input_json,created_at)
		VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(tenant_id,owner_id,node_id,session_id,turn_id) DO NOTHING`,
		newID(), tenantID, ownerID, nodeID, sessionID, turnID, string(data), nowRFC3339())
	if err != nil {
		return DesktopDraft{}, err
	}
	if err := requireUnboundSession(ctx, tx, sessionID); err != nil {
		return DesktopDraft{}, err
	}
	draft, err := readDesktopDraft(tx.QueryRowContext(ctx, `
		SELECT id, session_id, turn_id, created_at, input_json, result_json FROM wc_desktop_drafts
		WHERE tenant_id=? AND owner_id=? AND node_id=? AND session_id=? AND turn_id=?`,
		tenantID, ownerID, nodeID, sessionID, turnID))
	if err != nil {
		return DesktopDraft{}, err
	}
	if draft.Input != input {
		return DesktopDraft{}, fmt.Errorf("%w: this turn already prepared a different desktop", ErrConflict)
	}
	return draft, tx.Commit()
}

func (s *Store) GetDesktopDraft(ctx context.Context, scope Scope, nodeID, id string) (DesktopDraft, error) {
	tenantID, ownerID := scopeArgs(scope)
	return readDesktopDraft(queryDesktopDraft(ctx, s.db, tenantID, ownerID, nodeID, id))
}

func queryDesktopDraft(ctx context.Context, db rowQueryer, tenantID, ownerID, nodeID, id string) *sql.Row {
	return db.QueryRowContext(ctx, `
		SELECT id, session_id, turn_id, created_at, input_json, result_json FROM wc_desktop_drafts
		WHERE tenant_id=? AND owner_id=? AND node_id=? AND id=?`, tenantID, ownerID, nodeID, id)
}

func readDesktopDraft(row *sql.Row) (DesktopDraft, error) {
	var draft DesktopDraft
	var input, result string
	if err := row.Scan(&draft.ID, &draft.SessionID, &draft.TurnID, &draft.CreatedAt, &input, &result); err != nil {
		return DesktopDraft{}, notFound(err)
	}
	if err := json.Unmarshal([]byte(input), &draft.Input); err != nil {
		return DesktopDraft{}, err
	}
	if result != "" {
		if err := json.Unmarshal([]byte(result), &draft.Result); err != nil {
			return DesktopDraft{}, err
		}
	}
	return draft, nil
}

// CommitDesktopDraft creates the desktop, optional primary link and replay
// receipt together. The draft ID is the key for an idempotent confirmation.
func (s *Store) CommitDesktopDraft(ctx context.Context, scope Scope, nodeID, id string) (DesktopDraftReceipt, error) {
	if err := checkScopeWritable(scope); err != nil {
		return DesktopDraftReceipt{}, err
	}
	tenantID, ownerID := scopeArgs(scope)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DesktopDraftReceipt{}, err
	}
	defer tx.Rollback()
	// Reserve the writer before reading the receipt or primary binding.
	if _, err := tx.ExecContext(ctx, `
		UPDATE wc_desktop_drafts SET result_json=result_json WHERE tenant_id=? AND owner_id=? AND node_id=? AND id=?`,
		tenantID, ownerID, nodeID, id); err != nil {
		return DesktopDraftReceipt{}, err
	}
	draft, err := readDesktopDraft(queryDesktopDraft(ctx, tx, tenantID, ownerID, nodeID, id))
	if err != nil {
		return DesktopDraftReceipt{}, err
	}
	if draft.Result != nil {
		return *draft.Result, nil
	}
	receipt, err := s.createDraftDesktopTx(ctx, tx, tenantID, ownerID, draft)
	if err != nil {
		return DesktopDraftReceipt{}, err
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return DesktopDraftReceipt{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE wc_desktop_drafts SET result_json=? WHERE id=?`, string(raw), draft.ID); err != nil {
		return DesktopDraftReceipt{}, err
	}
	return receipt, tx.Commit()
}

func (s *Store) createDraftDesktopTx(ctx context.Context, tx *sql.Tx, tenantID, ownerID string, draft DesktopDraft) (DesktopDraftReceipt, error) {
	if draft.Input.BindSession {
		if err := requireUnboundSession(ctx, tx, draft.SessionID); err != nil {
			return DesktopDraftReceipt{}, err
		}
	}
	now := nowRFC3339()
	desktop, err := s.createContextTx(ctx, tx, tenantID, ownerID, draft.Input.ContextInput, now)
	if err != nil {
		return DesktopDraftReceipt{}, err
	}
	receipt := DesktopDraftReceipt{Context: desktop}
	if draft.Input.BindSession {
		link := SessionLink{ID: newID(), SessionID: draft.SessionID, Topic: draft.Input.Title, Role: "lead", CreatedAt: now}
		if err := insertSessionLinkTx(ctx, tx, tenantID, ownerID, desktop.ID, link); err != nil {
			return DesktopDraftReceipt{}, err
		}
		receipt.Link = &link
	}
	return receipt, nil
}

func requireUnboundSession(ctx context.Context, tx *sql.Tx, sessionID string) error {
	var bound bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM wc_context_sessions WHERE session_id=?) OR
		       EXISTS(SELECT 1 FROM wc_session_bindings WHERE session_id=?)`, sessionID, sessionID).Scan(&bound); err != nil {
		return err
	}
	if bound {
		return fmt.Errorf("%w: the originating session already has a desktop", ErrConflict)
	}
	return nil
}
