package workcontext

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type observeFact func(FactInput, string) (Fact, bool, error)

func (s *Store) factWriteAuthority(ctx context.Context, tx rowQueryer, scope Scope, id string) (FactAuthority, string, error) {
	tenant, owner := scopeArgs(scope)
	lifecycle, err := readFactPhase(ctx, tx, tenant, owner, id)
	if err != nil || lifecycle.Operation == "" {
		return nil, "", err
	}
	if err := lifecycle.writable(); err != nil {
		return nil, "", err
	}
	if target := s.authorityFor(scope, id, lifecycle.Operation); lifecycle.Gmem() && target != nil {
		return target, lifecycle.Operation, nil
	}
	return nil, "", fmt.Errorf("%w: desktop fact authority is unavailable", ErrConflict)
}

func captureInTx(ctx context.Context, tx *sql.Tx, scope Scope, id, operation string, target FactAuthority,
	jobID string, derive func(observeFact) (ExtractionResult, error)) (ExtractionResult, bool, error) {
	c, baseline, err := lockedFactCutover(ctx, tx, scope, id, operation)
	if err != nil {
		return ExtractionResult{}, false, err
	}
	if derive == nil {
		return target.Capture(ctx, c, baseline, jobID, nil)
	}
	tenant, _ := scopeArgs(scope)
	return target.Capture(ctx, c, baseline, jobID, func(facts map[string]Fact, keys map[string]string, at time.Time) ([]Fact, map[string]string, ExtractionResult, error) {
		additions := []Fact{}
		newFacts := map[string]Fact{}
		newKeys := map[string]string{}
		result, err := derive(func(input FactInput, status string) (Fact, bool, error) {
			key := observationKey(input)
			if factID, ok := newKeys[key]; ok {
				if f, created := newFacts[factID]; created {
					return f, false, nil
				}
				return facts[factID], false, nil
			}
			if factID, ok := keys[key]; ok {
				f, exists := facts[factID]
				if !exists {
					return Fact{}, false, ErrConflict
				}
				return f, false, nil
			}
			var factID string
			err := tx.QueryRowContext(ctx, `SELECT fact_id FROM wc_observation_keys WHERE tenant_id=? AND context_id=? AND fingerprint=?`,
				tenant, id, key).Scan(&factID)
			if err == nil {
				f, exists := facts[factID]
				if !exists {
					return Fact{}, false, ErrConflict
				}
				return f, false, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return Fact{}, false, err
			}
			f := matchingObservation(facts, input.Kind, key)
			added := f.ID == ""
			if added {
				if status == "confirmed" {
					for _, snapshot := range []map[string]Fact{facts, newFacts} {
						for _, existing := range snapshot {
							if verificationHold(existing, input) {
								status = "observed"
							}
						}
					}
				}
				f = newObservationFact(id, input, status, at.Format(time.RFC3339Nano))
				additions = append(additions, f)
				newFacts[f.ID] = f
			}
			newKeys[key] = f.ID
			return f, added, nil
		})
		return additions, newKeys, result, err
	})
}

func matchingObservation(facts map[string]Fact, kind, key string) Fact {
	var best Fact
	for _, f := range facts {
		if f.Kind != kind || observationKey(FactInput{Kind: f.Kind, Content: f.Content, Scope: f.Scope,
			Subject: f.Subject, Predicate: f.Predicate, ValidUntil: f.ValidUntil}) != key {
			continue
		}
		rank, bestRank := observationRank(f.Status), observationRank(best.Status)
		if best.ID == "" || rank < bestRank || rank == bestRank &&
			(f.CreatedAt > best.CreatedAt || f.CreatedAt == best.CreatedAt && f.ID < best.ID) {
			best = f
		}
	}
	return best
}

func observationRank(status string) int {
	switch status {
	case "confirmed":
		return 0
	case "observed":
		return 1
	case "candidate":
		return 2
	default:
		return 3
	}
}

func restoreCaptureState(ctx context.Context, tx *sql.Tx, tenant, owner, id string, facts map[string]Fact, projection FactRollback) error {
	for key, factID := range projection.ObservationKeys {
		if len(key) != 64 || facts[factID].ID == "" {
			return ErrConflict
		}
		row, err := tx.ExecContext(ctx, `INSERT INTO wc_observation_keys VALUES(?,?,?,?)
			ON CONFLICT(tenant_id,context_id,fingerprint) DO UPDATE SET fact_id=excluded.fact_id
			WHERE wc_observation_keys.fact_id=excluded.fact_id`, tenant, id, key, factID)
		if err := requireOneRow(row, err); err != nil {
			return err
		}
	}
	for jobID, result := range projection.Extractions {
		for _, factID := range result.FactIDs {
			if facts[factID].ID == "" {
				return ErrConflict
			}
		}
		if err := completeCapturedExtraction(ctx, tx, tenant, owner, id, jobID, result); err != nil {
			return err
		}
	}
	return nil
}

func completeCapturedExtraction(ctx context.Context, tx *sql.Tx, tenant, owner, id, jobID string, result ExtractionResult) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return requireOneRow(tx.ExecContext(ctx, `UPDATE wc_memory_extractions SET status='completed',result_json=?,last_error='',
		completed_at=CASE WHEN status='completed' THEN completed_at ELSE ? END,lease_until=''
		WHERE id=? AND tenant_id=? AND owner_id=? AND context_id=?`, string(raw), nowRFC3339(), jobID, tenant, owner, id))
}

func requireOneRow(row sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := row.RowsAffected()
	if err == nil && count != 1 {
		return ErrConflict
	}
	return err
}
