package workcontext

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// factLifecycle is the single classification used by runtime fact operations.
// The database remains the source of truth; this type only prevents each
// subsystem from reinterpreting the persisted phase independently.
type factLifecycle struct {
	Operation string
	Phase     string
}

func (l factLifecycle) Legacy() bool { return l.Operation == "" || l.Phase == FactCutoverLegacy }
func (l factLifecycle) Frozen() bool { return l.Phase == FactCutoverFrozen }
func (l factLifecycle) Gmem() bool   { return l.Phase == FactCutoverGmem }

func (l factLifecycle) writable() error {
	if l.Frozen() {
		return fmt.Errorf("%w: desktop facts are frozen", ErrConflict)
	}
	if !l.Legacy() && !l.Gmem() {
		return fmt.Errorf("%w: unknown desktop fact lifecycle %q", ErrConflict, l.Phase)
	}
	return nil
}

func readFactLifecycle(ctx context.Context, db rowQueryer, tenant, owner, id string) (factLifecycle, error) {
	var state factLifecycle
	err := db.QueryRowContext(ctx, `SELECT id,phase FROM wc_fact_cutovers
		WHERE tenant_id=? AND owner_id=? AND context_id=? AND phase<>'legacy'`, tenant, owner, id).
		Scan(&state.Operation, &state.Phase)
	if errors.Is(err, sql.ErrNoRows) {
		return factLifecycle{}, nil
	}
	if err != nil {
		return factLifecycle{}, err
	}
	if state.Operation == "" {
		return factLifecycle{}, fmt.Errorf("%w: active fact lifecycle has no operation", ErrConflict)
	}
	if !state.Legacy() && !state.Frozen() && !state.Gmem() {
		return factLifecycle{}, fmt.Errorf("%w: unknown fact lifecycle %q", ErrConflict, state.Phase)
	}
	return state, nil
}
