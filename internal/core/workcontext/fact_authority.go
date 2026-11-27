package workcontext

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

type factPhase struct{ Operation, Phase string }

func (p factPhase) Gmem() bool   { return p.Operation != "" && p.Phase == FactCutoverGmem }
func (p factPhase) legacy() bool { return p.Operation == "" && p.Phase == "" }
func (p factPhase) frozen() bool { return p.Phase == FactCutoverFrozen }
func (p factPhase) writable() error {
	if p.frozen() {
		return fmt.Errorf("%w: desktop facts are frozen", ErrConflict)
	}
	if p.Operation != "" && p.Phase != FactCutoverGmem {
		return fmt.Errorf("%w: unknown desktop fact lifecycle %q", ErrConflict, p.Phase)
	}
	return nil
}

// Managed stores accept legacy rows and the bounded frozen migration snapshot.
func (s *Store) validatePhase(state factPhase) error {
	if s.managedFacts == nil || state.Gmem() || state.frozen() || state.legacy() {
		return nil
	}
	return fmt.Errorf("%w: invalid managed fact lifecycle %q", ErrConflict, state.Phase)
}

func readFactPhase(ctx context.Context, db rowQueryer, tenant, owner, id string) (state factPhase, err error) {
	err = db.QueryRowContext(ctx, `SELECT id,phase FROM wc_fact_cutovers
WHERE tenant_id=? AND owner_id=? AND context_id=? AND phase<>'legacy'`, tenant, owner, id).Scan(&state.Operation, &state.Phase)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	} else if err == nil && state.Operation == "" && state.Phase != "" {
		err = fmt.Errorf("%w: active fact lifecycle has no operation", ErrConflict)
	}
	return state, err
}

func (s *Store) checkPhase(ctx context.Context, db rowQueryer, scope Scope, id string, write bool) (factPhase, error) {
	tenant, owner := scopeArgs(scope)
	state, err := readFactPhase(ctx, db, tenant, owner, id)
	if err != nil {
		return state, err
	}
	if err := s.validatePhase(state); err != nil {
		return state, err
	}
	if write {
		err = state.writable()
	}
	return state, err
}

// FactAuthority is called under the source database's cutover fence. An
// implementation must commit all changes and their receipts together. The
// callback derives changes from the authoritative snapshot without mutating it.
// Change returns the committed facts in the order supplied by the callback.
type FactAuthority interface {
	Facts(context.Context, FactCutover, []Fact) ([]Fact, error)
	Change(context.Context, FactCutover, []Fact, func(map[string]Fact) ([]Fact, error)) ([]Fact, error)
	Capture(context.Context, FactCutover, []Fact, string, CaptureChanges) (ExtractionResult, bool, error)
	Verify(context.Context, FactCutover, []Fact, func(map[string]Fact, time.Time) (MemoryVerificationRecord, error)) (MemoryVerificationRecord, error)
	Verifications(context.Context, FactCutover) ([]MemoryVerificationRecord, error)
	DreamFeed(context.Context, FactCutover, []Fact, int) (CutoverDreamFeed, error)
	ApplyDream(context.Context, FactCutover, []Fact, string, CutoverDreamChanges) (CutoverDreamReceipt, bool, error)
	LinkCandidate(context.Context, FactCutover, []Fact, FactCandidateLink) (Fact, error)
}

// A nil CaptureChanges callback reads a previously committed extraction only.
type CaptureChanges func(facts map[string]Fact, keys map[string]string, at time.Time) (changes []Fact, newKeys map[string]string, result ExtractionResult, err error)

// ManagedFactAuthorities resolves committed partitions and provisions empty
// stores for newly created desktops before their metadata becomes visible.
type ManagedFactAuthorities struct {
	Resolve    func(Scope, string, string) FactAuthority
	Initialize func(context.Context, Scope, string, FactCutover) (string, error)
}

type factAuthorityTarget struct {
	scope              Scope
	desktop, operation string
}

func (s *Store) activeFactTargets(ctx context.Context, scope *Scope) ([]factAuthorityTarget, error) {
	if s.managedFacts == nil {
		return nil, nil
	}
	query := `SELECT m.tenant_id,m.owner_id,m.context_id,m.id FROM wc_fact_cutovers m
		JOIN wc_contexts c ON c.tenant_id=m.tenant_id AND c.owner_id=m.owner_id AND c.id=m.context_id
		WHERE m.phase='gmem'`
	var args []any
	if scope != nil {
		tenant, owner := scopeArgs(*scope)
		query += ` AND m.tenant_id=? AND m.owner_id=?`
		args = append(args, tenant, owner)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY m.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []factAuthorityTarget
	for rows.Next() {
		var target factAuthorityTarget
		if err := rows.Scan(&target.scope.TenantID, &target.scope.OwnerID, &target.desktop, &target.operation); err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, rows.Err()
}

func (s *Store) initializeManagedFacts(ctx context.Context, tx *sql.Tx, tenant, owner, desktop string) error {
	if s.managedFacts == nil || s.managedFacts.Initialize == nil {
		return nil
	}
	digest, err := factSourceHash([]Fact{})
	if err != nil {
		return err
	}
	c := FactCutover{ID: uuid.NewString(), Phase: FactCutoverFrozen, FrozenAt: time.Now().UTC(), SourceHash: digest}
	mapping, err := s.managedFacts.Initialize(ctx, Scope{TenantID: tenant, OwnerID: owner}, desktop, c)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO wc_fact_cutovers (id,tenant_id,owner_id,context_id,phase,frozen_at,source_hash,mapping_hash)
		VALUES (?,?,?,?,?,?,?,?)`, c.ID, tenant, owner, desktop, FactCutoverGmem, formatStamp(c.FrozenAt), c.SourceHash, mapping)
	return err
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
	a := s.authorityFor(scope, id, operation)
	if a == nil {
		return fmt.Errorf("%w: desktop fact cutover requires the configured authority", ErrConflict)
	}
	return s.useFactCutover(ctx, scope, id, operation, editable, func(c FactCutover, baseline []Fact) error {
		return use(a, c, baseline)
	})
}

func (s *Store) authorityFor(scope Scope, id, operation string) FactAuthority {
	if s.managedFacts == nil {
		return nil
	}
	return s.managedFacts.Resolve(scope, id, operation)
}

func (s *Store) changeTargetFacts(ctx context.Context, scope Scope, id, operation string, change func(map[string]Fact) ([]Fact, error)) ([]Fact, error) {
	var facts []Fact
	err := s.useTargetFacts(ctx, scope, id, operation, true, func(target FactAuthority, c FactCutover, baseline []Fact) error {
		var err error
		facts, err = target.Change(ctx, c, baseline, change)
		return err
	})
	return facts, err
}

// CheckFactWrites checks admission before a workflow writes to the personal
// inbox. The final fact-link update rechecks the authority and fact version.
func (s *Store) CheckFactWrites(ctx context.Context, scope Scope, id string) error {
	tenant, owner := scopeArgs(scope)
	if _, err := s.getContext(ctx, tenant, owner, id); err != nil {
		return err
	}
	_, _, err := s.factWriteAuthority(ctx, s.db, scope, id)
	return err
}
