package workcontextmemory

import (
	"context"
	"encoding/json"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

func EntityAuditHistory(ctx context.Context, work *workcontext.Store, scope workcontext.Scope, id string) ([]map[string]any, error) {
	var owned int
	if err := work.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM wc_contexts WHERE tenant_id=? AND owner_id=? AND id=?`,
		scope.TenantID, scope.OwnerID, id).Scan(&owned); err != nil {
		return nil, err
	}
	if owned != 1 {
		return nil, workcontext.ErrNotFound
	}
	rows, err := work.DB().QueryContext(ctx, `SELECT action,item_id,reason,before_json,after_json,created_at
		FROM wc_entity_audits WHERE tenant_id=? AND context_id=? ORDER BY rowid DESC LIMIT 50`, scope.TenantID, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var action, item, reason, before, after, created string
		if err := rows.Scan(&action, &item, &reason, &before, &after, &created); err != nil {
			return nil, err
		}
		var b, a any
		_ = json.Unmarshal([]byte(before), &b)
		_ = json.Unmarshal([]byte(after), &a)
		out = append(out, map[string]any{"action": action, "item_id": item, "reason": reason, "before": b, "after": a, "created_at": created})
	}
	return out, rows.Err()
}
