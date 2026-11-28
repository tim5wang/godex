package workcontext

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	FactCutoverFrozen = "frozen"
	FactCutoverGmem   = "gmem"
	FactCutoverLegacy = "legacy"
)

func init() {
	const locked = `EXISTS (SELECT 1 FROM wc_fact_cutovers
		WHERE tenant_id=%[1]s.tenant_id AND context_id=%[1]s.context_id AND phase<>'legacy')`
	const deny = ` BEGIN SELECT RAISE(ABORT, 'work context: fact partition is frozen for migration'); END`
	migrations[17] = []string{
		`CREATE TABLE wc_fact_cutovers (
			id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, owner_id TEXT NOT NULL, context_id TEXT NOT NULL,
			phase TEXT NOT NULL CHECK(phase IN ('frozen','gmem','legacy')),
			frozen_at TEXT NOT NULL, source_hash TEXT NOT NULL DEFAULT '', mapping_hash TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE UNIQUE INDEX wc_fact_cutovers_active ON wc_fact_cutovers(tenant_id,context_id) WHERE phase<>'legacy'`,
		`CREATE TRIGGER wc_facts_cutover_insert BEFORE INSERT ON wc_facts WHEN ` + fmt.Sprintf(locked, "NEW") + deny,
		`CREATE TRIGGER wc_facts_cutover_update BEFORE UPDATE ON wc_facts WHEN ` + fmt.Sprintf(locked, "OLD") +
			` OR ` + fmt.Sprintf(locked, "NEW") + deny,
		`CREATE TRIGGER wc_facts_cutover_delete BEFORE DELETE ON wc_facts WHEN ` + fmt.Sprintf(locked, "OLD") + deny,
	}
	migrations[18] = []string{`ALTER TABLE wc_fact_cutovers ADD COLUMN dream_offset INTEGER NOT NULL DEFAULT 0`}
	migrations[20] = []string{
		`ALTER TABLE wc_facts ADD COLUMN source_session_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE wc_facts ADD COLUMN source_turn_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE wc_facts ADD COLUMN source_transcript TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE wc_facts ADD COLUMN last_referenced_at TEXT NOT NULL DEFAULT ''`,
		`CREATE INDEX wc_facts_source_session_turn ON wc_facts(tenant_id,context_id,source_session_id,source_turn_id)`,
		`CREATE TABLE wc_memory_representations(
			id TEXT PRIMARY KEY,tenant_id TEXT NOT NULL,owner_id TEXT NOT NULL,context_id TEXT NOT NULL,
			kind TEXT NOT NULL,title TEXT NOT NULL,content TEXT NOT NULL,
			source_ids_json TEXT NOT NULL DEFAULT '[]',links_json TEXT NOT NULL DEFAULT '[]',
			status TEXT NOT NULL DEFAULT 'candidate',version INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,updated_at TEXT NOT NULL,
			UNIQUE(tenant_id,context_id,kind,title))`,
		`CREATE INDEX wc_memory_representations_context ON wc_memory_representations(tenant_id,context_id,kind,updated_at DESC)`,
		`ALTER TABLE wc_memory_representations ADD COLUMN last_referenced_at TEXT NOT NULL DEFAULT ''`,
	}
	migrations[21] = []string{
		`ALTER TABLE wc_memory_representations ADD COLUMN trigger_text TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE wc_memory_representations ADD COLUMN failure_mode TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE wc_memory_representations ADD COLUMN validated_method TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE wc_memory_representations ADD COLUMN counterexample TEXT NOT NULL DEFAULT ''`,
	}
}

type FactCutover struct {
	ID          string    `json:"operation_id"`
	Phase       string    `json:"phase"`
	FrozenAt    time.Time `json:"frozen_at"`
	SourceHash  string    `json:"source_hash"`
	MappingHash string    `json:"mapping_hash,omitempty"`
	DreamOffset int       `json:"-"`
}

// FreezeFactCutover takes the database's write lock before reading the source
// watermark. Triggers fence every legacy fact writer, including Dream and
// other processes using an older binary.
func (s *Store) FreezeFactCutover(ctx context.Context, scope Scope, id, operation string) (FactCutover, error) {
	tenant, owner := scopeArgs(scope)
	if owner == "" || id == "" || operation == "" {
		return FactCutover{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return FactCutover{}, err
	}
	defer tx.Rollback()
	insert, err := tx.ExecContext(ctx, `INSERT INTO wc_fact_cutovers (id, tenant_id, owner_id, context_id, phase, frozen_at)
		SELECT ?, tenant_id, owner_id, id, 'frozen', ? FROM wc_contexts
		WHERE tenant_id=? AND owner_id=? AND id=? ON CONFLICT DO NOTHING`,
		operation, nowRFC3339(), tenant, owner, id)
	if err != nil {
		return FactCutover{}, err
	}
	fresh, err := insert.RowsAffected()
	if err != nil {
		return FactCutover{}, err
	}
	cutover, err := readFactCutover(ctx, tx, scope, id, operation)
	if errors.Is(err, ErrNotFound) {
		if _, authErr := requireEditableContextTx(ctx, tx, tenant, owner, id); authErr != nil {
			return FactCutover{}, authErr
		}
		return FactCutover{}, ErrConflict
	}
	if err != nil {
		return FactCutover{}, err
	}
	if fresh == 1 {
		facts, err := listFactsFrom(ctx, tx, tenant, id)
		if err != nil {
			return FactCutover{}, err
		}
		cutover.SourceHash, err = factSourceHash(facts)
		if err != nil {
			return FactCutover{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE wc_fact_cutovers SET source_hash=? WHERE id=?`, cutover.SourceHash, operation); err != nil {
			return FactCutover{}, err
		}
	}
	return cutover, tx.Commit()
}

func (s *Store) FactCutover(ctx context.Context, scope Scope, id, operation string) (FactCutover, error) {
	return readFactCutover(ctx, s.db, scope, id, operation)
}

func readFactCutover(ctx context.Context, db rowQueryer, scope Scope, id, operation string) (FactCutover, error) {
	tenant, owner := scopeArgs(scope)
	var c FactCutover
	var stamp string
	err := db.QueryRowContext(ctx, `SELECT m.id,m.phase,m.frozen_at,m.source_hash,m.mapping_hash,m.dream_offset
		FROM wc_fact_cutovers m JOIN wc_contexts c ON c.tenant_id=m.tenant_id AND c.id=m.context_id AND c.owner_id=m.owner_id
		WHERE m.tenant_id=? AND m.owner_id=? AND m.context_id=? AND m.id=?`, tenant, owner, id, operation).
		Scan(&c.ID, &c.Phase, &stamp, &c.SourceHash, &c.MappingHash, &c.DreamOffset)
	if err != nil {
		return FactCutover{}, notFound(err)
	}
	c.FrozenAt, err = time.Parse(stampLayout, stamp)
	return c, err
}

func (s *Store) FrozenFacts(ctx context.Context, scope Scope, id, operation string) ([]Fact, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c, err := readFactCutover(ctx, tx, scope, id, operation)
	if err != nil {
		return nil, err
	}
	if c.Phase == FactCutoverLegacy {
		return nil, ErrConflict
	}
	tenant, _ := scopeArgs(scope)
	facts, err := listFactsFrom(ctx, tx, tenant, id)
	if err != nil {
		return nil, err
	}
	digest, err := factSourceHash(facts)
	if err != nil {
		return nil, err
	}
	if digest != c.SourceHash {
		return nil, ErrConflict
	}
	return facts, tx.Commit()
}

func factSourceHash(facts []Fact) (string, error) {
	data, err := json.Marshal(facts)
	return fmt.Sprintf("%x", sha256.Sum256(data)), err
}

// CommitFactCutover publishes the verified target receipt. The caller first
// checks the imported projection against this operation's source hash.
func (s *Store) CommitFactCutover(ctx context.Context, scope Scope, id, operation, sourceHash, mappingHash string) (FactCutover, error) {
	if sourceHash == "" || mappingHash == "" {
		return FactCutover{}, ErrInvalid
	}
	return s.changeFactCutover(ctx, scope, id, operation, sourceHash, mappingHash, FactCutoverGmem)
}

// CancelFactCutover releases a preparation that has not granted gmem writes.
func (s *Store) CancelFactCutover(ctx context.Context, scope Scope, id, operation string) (FactCutover, error) {
	return s.changeFactCutover(ctx, scope, id, operation, "", "", FactCutoverLegacy)
}

func (s *Store) changeFactCutover(ctx context.Context, scope Scope, id, operation, source, mapping, phase string) (FactCutover, error) {
	tenant, owner := scopeArgs(scope)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return FactCutover{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE wc_fact_cutovers SET phase=?, mapping_hash=?
		WHERE tenant_id=? AND owner_id=? AND context_id=? AND id=? AND phase='frozen'
		AND (?='' OR source_hash=?) AND EXISTS(SELECT 1 FROM wc_contexts WHERE tenant_id=? AND owner_id=? AND id=?)`,
		phase, mapping, tenant, owner, id, operation, source, source, tenant, owner, id); err != nil {
		return FactCutover{}, err
	}
	c, err := readFactCutover(ctx, tx, scope, id, operation)
	if err != nil {
		return FactCutover{}, err
	}
	if c.Phase != phase || c.MappingHash != mapping || (source != "" && c.SourceHash != source) {
		return FactCutover{}, ErrConflict
	}
	return c, tx.Commit()
}

// UseFactCutover holds the source writer admission lock while the trial uses
// its gmem authority. Both target mutation and reverse projection pass through
// this fence, so a target writer cannot race a return to legacy authority.
func (s *Store) UseFactCutover(ctx context.Context, scope Scope, id, operation string, use func(FactCutover, []Fact) error) error {
	return s.useFactCutover(ctx, scope, id, operation, false, use)
}

func (s *Store) useFactCutover(ctx context.Context, scope Scope, id, operation string, editable bool, use func(FactCutover, []Fact) error) error {
	return s.withFactCutover(ctx, scope, id, operation, func(tx *sql.Tx, c FactCutover, facts []Fact) error {
		if editable {
			tenant, owner := scopeArgs(scope)
			if _, err := requireEditableContextTx(ctx, tx, tenant, owner, id); err != nil {
				return err
			}
		}
		return use(c, facts)
	})
}

type FactRollback struct {
	Facts           []Fact
	ObservationKeys map[string]string
	Extractions     map[string]ExtractionResult
	Verifications   []MemoryVerificationRecord
	Dreams          []CutoverDreamReceipt
	DreamChanges    []string
	CandidateLinks  []FactCandidateLink
}

func (s *Store) RollbackFactCutover(ctx context.Context, scope Scope, id, operation string, project func(FactCutover, []Fact) (FactRollback, error)) (FactCutover, error) {
	tenant, owner := scopeArgs(scope)
	var receipt FactCutover
	err := s.withFactCutover(ctx, scope, id, operation, func(tx *sql.Tx, c FactCutover, baseline []Fact) error {
		changes, err := project(c, baseline)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE wc_fact_cutovers SET phase='legacy' WHERE id=?`, operation); err != nil {
			return err
		}
		// Only replay source changes that Dream has not seen. Rebuilding the
		// SQLite facts must not re-enqueue processed evidence or derived edits.
		if _, err := tx.ExecContext(ctx, `INSERT INTO wc_memory_guard VALUES(?,?)`, tenant, id); err != nil {
			return err
		}
		prior := make(map[string]Fact, len(baseline))
		for _, f := range baseline {
			prior[f.ID] = f
		}
		for _, f := range changes.Facts {
			before := prior[f.ID]
			if f.ContextID != id || f.Version <= before.Version {
				return ErrConflict
			}
			if err := ValidateCutoverFact(f); err != nil {
				return err
			}
			if before.ID == "" {
				err = insertFactTx(ctx, tx, tenant, owner, f)
			} else {
				_, err = tx.ExecContext(ctx, `UPDATE wc_facts SET title=?,content=?,kind=?,status=?,scope=?,subject=?,
					predicate=?,source=?,source_excerpt=?,source_revision=?,source_session_id=?,source_turn_id=?,source_transcript=?,
					observed_at=?,verified_at=?,provenance=?,supersedes_id=?,memory_candidate_id=?,version=?,valid_until=?,frozen=?,last_referenced_at=?
					WHERE tenant_id=? AND context_id=? AND id=?`,
					f.Title, f.Content, f.Kind, f.Status, f.Scope, f.Subject, f.Predicate, f.Source, f.SourceExcerpt,
					f.SourceRevision, f.SourceSessionID, f.SourceTurnID, f.SourceTranscript,
					f.ObservedAt, f.VerifiedAt, f.Provenance, f.SupersedesID, f.MemoryCandidateID,
					f.Version, f.ValidUntil, f.Frozen, f.LastReferencedAt, tenant, id, f.ID)
			}
			if err != nil {
				return err
			}
			prior[f.ID] = f
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM wc_memory_guard WHERE tenant_id=? AND context_id=?`, tenant, id); err != nil {
			return err
		}
		if err := appendDreamChanges(ctx, tx, tenant, id, changes.DreamChanges); err != nil {
			return err
		}
		if err := restoreCaptureState(ctx, tx, tenant, owner, id, prior, changes); err != nil {
			return err
		}
		for _, record := range changes.Verifications {
			if err := persistVerificationRecord(ctx, tx, tenant, id, record); err != nil {
				return err
			}
		}
		if err := restoreDreamReceipts(ctx, tx, tenant, id, changes.Dreams); err != nil {
			return err
		}
		for _, link := range changes.CandidateLinks {
			if f, ok := prior[link.FactID]; !ok || link.FactVersion < 1 || f.Version < link.FactVersion || link.Fingerprint == "" {
				return ErrConflict
			}
			if err := persistFactCandidate(ctx, tx, tenant, id, link); err != nil {
				return err
			}
		}
		if err := recordEventTx(ctx, tx, tenant, id, "fact_cutover_rollback", "恢复 GoDex 事实存储", "store",
			"fact_cutover_rollback:"+operation, nowRFC3339()); err != nil {
			return err
		}
		c.Phase = FactCutoverLegacy
		receipt = c
		return nil
	})
	if errors.Is(err, ErrConflict) {
		// A committed rollback may have lost its response. Return its receipt.
		if c, readErr := s.FactCutover(ctx, scope, id, operation); readErr == nil && c.Phase == FactCutoverLegacy && c.MappingHash != "" {
			return c, nil
		}
	}
	return receipt, err
}

func (s *Store) withFactCutover(ctx context.Context, scope Scope, id, operation string, use func(*sql.Tx, FactCutover, []Fact) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	c, facts, err := lockedFactCutover(ctx, tx, scope, id, operation)
	if err != nil {
		return err
	}
	if err := use(tx, c, facts); err != nil {
		return err
	}
	return tx.Commit()
}

func lockedFactCutover(ctx context.Context, tx *sql.Tx, scope Scope, id, operation string) (FactCutover, []Fact, error) {
	tenant, owner := scopeArgs(scope)
	// Acquire the cross-process SQLite writer lock before checking the phase.
	if _, err := tx.ExecContext(ctx, `UPDATE wc_fact_cutovers SET phase=phase
		WHERE id=? AND tenant_id=? AND owner_id=? AND context_id=? AND phase='gmem'`, operation, tenant, owner, id); err != nil {
		return FactCutover{}, nil, err
	}
	c, err := readFactCutover(ctx, tx, scope, id, operation)
	if err != nil {
		return FactCutover{}, nil, err
	}
	if c.Phase != FactCutoverGmem {
		return FactCutover{}, nil, ErrConflict
	}
	facts, err := listFactsFrom(ctx, tx, tenant, id)
	if err != nil {
		return FactCutover{}, nil, err
	}
	digest, err := factSourceHash(facts)
	if err != nil {
		return FactCutover{}, nil, err
	}
	if digest != c.SourceHash {
		return FactCutover{}, nil, ErrConflict
	}
	return c, facts, nil
}

// ValidateCutoverFact accepts a projectable legacy fact with inspectable
// evidence for a confirmed status. Derived associations stay on the source.
func ValidateCutoverFact(f Fact) error {
	if f.ID == "" || f.ContextID == "" || f.Version < 1 || f.CreatedAt == "" || f.Recall != nil ||
		!validFactStatuses[f.Status] || f.Title == "" || f.Content == "" {
		return ErrInvalid
	}
	if err := validateScopeJSON(f.Scope); err != nil {
		return err
	}
	if _, err := normalizeProvenance(f.Provenance); err != nil {
		return err
	}
	if f.Status == "confirmed" && (f.ObservedAt == "" || f.VerifiedAt == "" || strings.HasPrefix(f.Source, "dream://")) {
		return ErrInvalid
	}
	return errors.Join(validateFactSource(f.Source, f.Status == "confirmed"), validateObservedAt(f.ObservedAt),
		validateObservedAt(f.VerifiedAt), validateObservedAt(f.ValidUntil), validateObservedAt(f.CreatedAt))
}
