package workcontext

import (
	"context"
	"encoding/json"
	"slices"
)

func (s *Store) VerificationReceipts(ctx context.Context, scope Scope, id string, latest bool) ([]MemoryVerificationRecord, error) {
	tenant, owner := scopeArgs(scope)
	if _, err := s.getContext(ctx, tenant, owner, id); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	lifecycle, err := s.checkPhase(ctx, tx, scope, id, false)
	if err != nil {
		return nil, err
	}
	var pending []MemoryVerificationRecord
	if lifecycle.Gmem() {
		target := s.authorityFor(scope, id, lifecycle.Operation)
		if target == nil {
			return nil, ErrConflict
		}
		c, _, err := lockedFactCutover(ctx, tx, scope, id, lifecycle.Operation)
		if err != nil {
			return nil, err
		}
		pending, err = target.Verifications(ctx, c)
		if err != nil {
			return nil, err
		}
		slices.Reverse(pending)
	}
	out := append([]MemoryVerificationRecord{}, pending...)
	if latest && len(out) >= 50 {
		return out[:50], nil
	}
	q := `SELECT result_json FROM wc_memory_verifications WHERE tenant_id=? AND context_id=? ORDER BY rowid DESC`
	args := []any{tenant, id}
	if latest {
		args = append(args, 50-len(out))
		q += " LIMIT ?"
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		var v MemoryVerificationRecord
		if err = rows.Scan(&raw); err != nil || json.Unmarshal([]byte(raw), &v) != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
