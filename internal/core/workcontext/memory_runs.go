package workcontext

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// RevertDream restores derived output only. Any new evidence or human-reviewed
// generated fact makes the rollback conflict instead of undoing somebody's work.
func (s *Store) RevertDream(ctx context.Context, scope Scope, id, runID string) (MemoryState, error) {
	tenant, owner := scopeArgs(scope)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MemoryState{}, err
	}
	defer tx.Rollback()
	if _, err = requireEditableContextTx(ctx, tx, tenant, owner, id); err != nil {
		return MemoryState{}, err
	}
	cutover, err := s.syncDreamCutover(ctx, tx, scope, id)
	if err != nil {
		return MemoryState{}, err
	}
	if cutover != nil && cutover.last != nil && cutover.last.Reverts == runID {
		if err := tx.Commit(); err != nil {
			return MemoryState{}, err
		}
		return s.MemoryState(ctx, scope, id)
	}
	state, err := scanMemoryState(tx.QueryRowContext(ctx, `SELECT `+memoryStateColumns+` FROM wc_memory_state WHERE tenant_id=? AND context_id=?`, tenant, id))
	if err != nil {
		return state, err
	}
	if state.RunID != "" || state.SourceSeq != state.ProcessedSeq || state.RescanCursor >= 0 {
		return state, ErrConflict
	}
	var latest, inputJSON, resultJSON string
	err = tx.QueryRowContext(ctx, `SELECT id,input_json,result_json FROM wc_memory_runs WHERE tenant_id=? AND context_id=? AND status='completed' ORDER BY created_at DESC,rowid DESC LIMIT 1`, tenant, id).Scan(&latest, &inputJSON, &resultJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return state, ErrNotFound
	}
	if err != nil {
		return state, err
	}
	if latest != runID {
		return state, ErrConflict
	}
	var input DreamInput
	var output dreamAppliedResult
	if err = json.Unmarshal([]byte(inputJSON), &input); err != nil {
		return state, err
	}
	if err = json.Unmarshal([]byte(resultJSON), &output); err != nil {
		return state, err
	}
	if cutover != nil {
		if err := revertDreamAtCutover(ctx, cutover, runID, output); err != nil {
			return state, err
		}
	} else {
		if err := revertLegacyDreamFacts(ctx, tx, tenant, id, output); err != nil {
			return state, err
		}
	}
	if err := persistDreamReversion(ctx, tx, tenant, id, runID, input.PreviousSummary, output.IssueIDs); err != nil {
		return state, err
	}
	if err = tx.Commit(); err != nil {
		return state, err
	}
	return s.MemoryState(ctx, scope, id)
}
