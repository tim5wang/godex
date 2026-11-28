package workcontext

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

func insertFactTx(ctx context.Context, tx *sql.Tx, tenantID, ownerID string, item Fact) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO wc_facts(tenant_id, id, context_id, owner_id, title, content, kind, status, scope,
			subject, predicate, source, source_excerpt, source_revision, source_session_id, source_turn_id,
			source_transcript, observed_at, verified_at, provenance, supersedes_id, memory_candidate_id,
			version, created_at, valid_until, frozen)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		tenantID, item.ID, item.ContextID, ownerID, item.Title, item.Content, item.Kind, item.Status, item.Scope,
		item.Subject, item.Predicate, item.Source, item.SourceExcerpt, item.SourceRevision,
		item.SourceSessionID, item.SourceTurnID, item.SourceTranscript,
		item.ObservedAt, item.VerifiedAt, item.Provenance, item.SupersedesID, item.MemoryCandidateID,
		item.Version, item.CreatedAt, item.ValidUntil, item.Frozen)
	return err
}

// validatedPredecessorTx loads the fact a new candidate supersedes and rejects
// cross-owner/context references and scope/subject/predicate mismatches.
func validatedPredecessorTx(ctx context.Context, tx *sql.Tx, tenantID, contextID, predecessorID string, input FactInput) (Fact, error) {
	predecessor, err := getFactTx(ctx, tx, tenantID, contextID, predecessorID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Fact{}, err
	}
	return predecessor, validatePredecessor(predecessor, input)
}

func validatePredecessor(predecessor Fact, input FactInput) error {
	if predecessor.ID == "" {
		return fmt.Errorf("%w: supersedes target not found in this context", ErrInvalid)
	}
	if strings.TrimSpace(input.Scope) != strings.TrimSpace(predecessor.Scope) {
		return fmt.Errorf("%w: supersedes scope must match the predecessor", ErrInvalid)
	}
	if strings.TrimSpace(input.Subject) != strings.TrimSpace(predecessor.Subject) {
		return fmt.Errorf("%w: supersedes subject must match the predecessor", ErrInvalid)
	}
	if strings.TrimSpace(input.Predicate) != strings.TrimSpace(predecessor.Predicate) {
		return fmt.Errorf("%w: supersedes predicate must match the predecessor", ErrInvalid)
	}
	if predecessor.Frozen {
		return errFrozenFact
	}
	if predecessor.Status == "rejected" {
		return fmt.Errorf("%w: cannot supersede a rejected fact", ErrInvalid)
	}
	return nil
}

// supersedeFactTx marks a predecessor fact as superseded.
func supersedeFactTx(ctx context.Context, tx *sql.Tx, tenantID, contextID, predecessorID string) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE wc_facts SET status='superseded', version=version+1
		WHERE tenant_id=? AND context_id=? AND id=? AND status<>'rejected'`, tenantID, contextID, predecessorID)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return fmt.Errorf("%w: superseded fact %s not found", ErrNotFound, predecessorID)
	}
	return nil
}

// factColumns matches the order expected by scanFactRow.
const factColumns = `id, context_id, title, content, kind, status, scope, subject, predicate,
	source, source_excerpt, source_revision, source_session_id, source_turn_id, source_transcript, observed_at, verified_at,
	provenance, supersedes_id, memory_candidate_id, version, created_at, valid_until, frozen, last_referenced_at`

// getFactTx loads one fact scoped by tenant and context.
func getFactTx(ctx context.Context, tx *sql.Tx, tenantID, contextID, factID string) (Fact, error) {
	row := tx.QueryRowContext(ctx, `SELECT `+factColumns+`
		FROM wc_facts WHERE tenant_id=? AND context_id=? AND id=?`, tenantID, contextID, factID)
	item, err := scanFactRow(row)
	if err != nil {
		return Fact{}, notFound(err)
	}
	return item, nil
}

// listFacts returns all facts for one context, newest first.

func (s *Store) listFacts(ctx context.Context, scope Scope, contextID string) ([]Fact, error) {
	tenant, owner := scopeArgs(scope)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := getContextTx(ctx, tx, tenant, owner, contextID); err != nil {
		return nil, err
	}
	lifecycle, err := s.checkPhase(ctx, tx, scope, contextID, false)
	if err != nil {
		return nil, err
	}
	if lifecycle.Gmem() {
		if err := tx.Rollback(); err != nil {
			return nil, err
		}
		return s.targetFacts(ctx, scope, contextID, lifecycle.Operation)
	}
	return listFactsFrom(ctx, tx, tenant, contextID)
}

func listFactsFrom(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, tenantID, contextID string) ([]Fact, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+factColumns+`
		FROM wc_facts WHERE tenant_id=? AND context_id=?
		ORDER BY created_at DESC, id`, tenantID, contextID)
	if err != nil {
		return nil, err
	}
	return readFactRows(rows)
}

func readFactRows(rows *sql.Rows) ([]Fact, error) {
	defer rows.Close()
	out := []Fact{}
	for rows.Next() {
		item, err := scanFactRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
