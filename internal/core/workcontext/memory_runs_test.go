package workcontext

import (
	"context"
	"encoding/json"
	"testing"
)

func memoryRuns(t *testing.T, ctx context.Context, store *Store, scope Scope, contextID string) ([]map[string]any, error) {
	t.Helper()
	if _, err := store.getContext(ctx, scope.TenantID, scope.OwnerID, contextID); err != nil {
		return nil, err
	}
	rows, err := store.db.QueryContext(ctx, `SELECT id,status,through_seq,mode,result_json,error,created_at,completed_at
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
