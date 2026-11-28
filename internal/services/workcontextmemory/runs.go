package workcontextmemory

import (
	"context"
	"encoding/json"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

// DreamRuns returns the bounded audit trail for this owner's desktop. Run
// inputs remain private inside the store; only status and derived outcomes
// cross this read-model boundary.
func (s Store) DreamRuns(ctx context.Context, scope workcontext.Scope, contextID string) ([]map[string]any, error) {
	var owned int
	if err := s.work.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM wc_contexts WHERE tenant_id=? AND owner_id=? AND id=?`,
		scope.TenantID, scope.OwnerID, contextID).Scan(&owned); err != nil {
		return nil, err
	}
	if owned != 1 {
		return nil, workcontext.ErrNotFound
	}
	rows, err := s.work.DB().QueryContext(ctx, `SELECT id,status,through_seq,mode,result_json,error,created_at,completed_at
		FROM wc_memory_runs WHERE tenant_id=? AND context_id=?
		ORDER BY created_at DESC,rowid DESC LIMIT 20`, scope.TenantID, contextID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var run, status, mode, result, message, created, completed string
		var seq int64
		if err := rows.Scan(&run, &status, &seq, &mode, &result, &message, &created, &completed); err != nil {
			return nil, err
		}
		var decoded any
		_ = json.Unmarshal([]byte(result), &decoded)
		out = append(out, map[string]any{"id": run, "status": status, "through_seq": seq, "mode": mode,
			"result": decoded, "error": message, "created_at": created, "completed_at": completed})
	}
	return out, rows.Err()
}
