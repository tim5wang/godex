package workcontext

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// FactAuthority is called under the source database's cutover fence. An
// implementation must commit the fact and its receipt together.
type FactAuthority interface {
	Facts(context.Context, FactCutover, []Fact) ([]Fact, error)
	Change(context.Context, FactCutover, []Fact, string, int, func(Fact) (Fact, error)) (Fact, error)
}

type scopedFactAuthority struct {
	tenant, owner, desktop, operation string
	target                            FactAuthority
}

func activeFactCutover(ctx context.Context, db rowQueryer, tenant, owner, id string) (operation, phase string, err error) {
	err = db.QueryRowContext(ctx, `SELECT id,phase FROM wc_fact_cutovers
		WHERE tenant_id=? AND owner_id=? AND context_id=? AND phase<>'legacy'`, tenant, owner, id).Scan(&operation, &phase)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return operation, phase, err
}

func (s *Store) targetFacts(ctx context.Context, scope Scope, id, operation string) ([]Fact, error) {
	var facts []Fact
	err := s.useTargetFacts(ctx, scope, id, operation, false, func(target FactAuthority, receipt FactCutover, baseline []Fact) error {
		var err error
		facts, err = target.Facts(ctx, receipt, baseline)
		return err
	})
	return facts, err
}

func (s *Store) useTargetFacts(ctx context.Context, scope Scope, id, operation string, editable bool, use func(FactAuthority, FactCutover, []Fact) error) error {
	tenant, owner := scopeArgs(scope)
	a := s.factAuthority
	if a == nil || a.tenant != tenant || a.owner != owner || a.desktop != id || a.operation != operation {
		return fmt.Errorf("%w: desktop fact cutover requires the configured authority", ErrConflict)
	}
	return s.useFactCutover(ctx, scope, id, operation, editable, func(c FactCutover, baseline []Fact) error {
		return use(a.target, c, baseline)
	})
}

func (s *Store) changeTargetFact(ctx context.Context, scope Scope, id, operation, factID string, version int, change func(Fact) (Fact, error)) (Fact, error) {
	var fact Fact
	err := s.useTargetFacts(ctx, scope, id, operation, true, func(target FactAuthority, c FactCutover, baseline []Fact) error {
		var err error
		fact, err = target.Change(ctx, c, baseline, factID, version, change)
		return err
	})
	return fact, err
}

func requireLegacyFacts(ctx context.Context, db rowQueryer, tenant, owner, id string) error {
	operation, _, err := activeFactCutover(ctx, db, tenant, owner, id)
	if err != nil {
		return err
	}
	if operation != "" {
		return fmt.Errorf("%w: operation requires the legacy fact authority", ErrConflict)
	}
	return nil
}

// RequireLegacyFactWrites checks admission for a workflow that spans the fact
// store and another backend. Legacy fact transactions also check the DB fence.
func (s *Store) RequireLegacyFactWrites(ctx context.Context, scope Scope, id string) error {
	tenant, owner := scopeArgs(scope)
	if _, err := s.getContext(ctx, tenant, owner, id); err != nil {
		return err
	}
	return requireLegacyFacts(ctx, s.db, tenant, owner, id)
}
