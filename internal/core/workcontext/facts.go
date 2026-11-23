package workcontext

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/platform/retrieval"
)

// CreateFact records a new fact. Facts always start as candidates; confirmation
// happens through ReviewFact, which enforces the source + observation time
// requirement and only then supersedes the referenced predecessor.
func (s *Store) CreateFact(ctx context.Context, scope Scope, contextID string, input FactInput) (Fact, error) {
	tenantID, ownerID := scopeArgs(scope)
	contextID = strings.TrimSpace(contextID)
	if err := checkScopeWritable(scope); err != nil {
		return Fact{}, err
	}
	if err := requiredText("title", input.Title); err != nil {
		return Fact{}, err
	}
	if err := requiredText("content", input.Content); err != nil {
		return Fact{}, err
	}
	if err := validateScopeJSON(input.Scope); err != nil {
		return Fact{}, err
	}
	provenance, err := normalizeProvenance(input.Provenance)
	if err != nil {
		return Fact{}, err
	}
	if err := validateFactSource(input.Source, false); err != nil {
		return Fact{}, err
	}
	if err := validateObservedAt(input.ValidUntil); err != nil {
		return Fact{}, err
	}
	if err := validateObservedAt(input.ObservedAt); err != nil {
		return Fact{}, err
	}
	if strings.TrimSpace(input.Title) == "" {
		return Fact{}, fmt.Errorf("%w: title is required", ErrInvalid)
	}
	now := nowRFC3339()
	supersedesID := strings.TrimSpace(input.SupersedesID)
	item := Fact{
		ValidUntil:     input.ValidUntil,
		ID:             newID(),
		ContextID:      contextID,
		Title:          strings.TrimSpace(input.Title),
		Content:        strings.TrimSpace(input.Content),
		Kind:           input.Kind,
		Status:         "candidate",
		Scope:          strings.TrimSpace(input.Scope),
		Subject:        strings.TrimSpace(input.Subject),
		Predicate:      strings.TrimSpace(input.Predicate),
		Source:         strings.TrimSpace(input.Source),
		SourceExcerpt:  input.SourceExcerpt,
		SourceRevision: strings.TrimSpace(input.SourceRevision),
		ObservedAt:     strings.TrimSpace(input.ObservedAt),
		Provenance:     provenance,
		SupersedesID:   supersedesID,
		Version:        1,
		CreatedAt:      now,
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Fact{}, err
	}
	defer tx.Rollback()
	if _, err := requireEditableContextTx(ctx, tx, tenantID, ownerID, contextID); err != nil {
		return Fact{}, err
	}
	operation, phase, err := activeFactCutover(ctx, tx, tenantID, ownerID, contextID)
	if err != nil {
		return Fact{}, err
	}
	if phase == FactCutoverGmem {
		if err := tx.Rollback(); err != nil {
			return Fact{}, err
		}
		changes, err := s.changeTargetFacts(ctx, scope, contextID, operation, func(facts map[string]Fact) ([]Fact, error) {
			if supersedesID != "" {
				if err := validatePredecessor(facts[supersedesID], input); err != nil {
					return nil, err
				}
			}
			return []Fact{item}, nil
		})
		if err != nil {
			return Fact{}, err
		}
		return changes[0], nil
	}
	if phase == FactCutoverFrozen {
		return Fact{}, fmt.Errorf("%w: desktop facts are frozen", ErrConflict)
	}
	// Validate the predecessor before inserting without retiring it.
	if supersedesID != "" {
		if _, err := validatedPredecessorTx(ctx, tx, tenantID, contextID, supersedesID, input); err != nil {
			return Fact{}, err
		}
	}
	if err := insertFactTx(ctx, tx, tenantID, ownerID, item); err != nil {
		return Fact{}, err
	}
	indexFactTx(ctx, tx, tenantID, item)
	if err := recordEventTx(ctx, tx, tenantID, contextID, "fact_created",
		"新增事实："+item.Title, "store", "fact:"+item.ID, now); err != nil {
		return Fact{}, err
	}
	if err := tx.Commit(); err != nil {
		return Fact{}, err
	}
	return item, nil
}

// ReviewFact applies a review status transition guarded by optimistic
// concurrency. Confirming requires a stored source, a valid observation time,
// and a non-empty scope; only on confirmation is a referenced predecessor
// marked superseded, in the same transaction.
func (s *Store) ReviewFact(ctx context.Context, scope Scope, contextID, factID string, review FactReview) (Fact, error) {
	tenantID, ownerID := scopeArgs(scope)
	contextID = strings.TrimSpace(contextID)
	factID = strings.TrimSpace(factID)
	if err := checkScopeWritable(scope); err != nil {
		return Fact{}, err
	}
	status := strings.TrimSpace(review.Status)
	if !validFactStatuses[status] {
		return Fact{}, fmt.Errorf("%w: unknown fact status %q", ErrInvalid, status)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Fact{}, err
	}
	defer tx.Rollback()
	if _, err := requireEditableContextTx(ctx, tx, tenantID, ownerID, contextID); err != nil {
		return Fact{}, err
	}
	operation, phase, err := activeFactCutover(ctx, tx, tenantID, ownerID, contextID)
	if err != nil {
		return Fact{}, err
	}
	if phase == FactCutoverGmem {
		if err := tx.Rollback(); err != nil {
			return Fact{}, err
		}
		changes, err := s.changeTargetFacts(ctx, scope, contextID, operation, func(facts map[string]Fact) ([]Fact, error) {
			return reviewTargetFacts(facts, factID, review, status)
		})
		if err != nil {
			return Fact{}, err
		}
		return changes[0], nil
	}
	if phase == FactCutoverFrozen {
		return Fact{}, fmt.Errorf("%w: desktop facts are frozen", ErrConflict)
	}
	item, err := getFactTx(ctx, tx, tenantID, contextID, factID)
	if err != nil {
		return Fact{}, err
	}
	if item.Version != review.IfVersion {
		return Fact{}, ErrConflict
	}
	now := nowRFC3339()
	item, err = reviewedFact(item, review, status, now)
	if err != nil {
		return Fact{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE wc_facts SET status=?, verified_at=?, version=?,source=?,observed_at=?,source_revision=?,valid_until=? WHERE tenant_id=? AND id=? AND context_id=? AND version=?`,
		item.Status, item.VerifiedAt, item.Version, item.Source, item.ObservedAt, item.SourceRevision, item.ValidUntil, tenantID, factID, contextID, review.IfVersion); err != nil {
		return Fact{}, err
	}
	// Supersession is deferred to confirmation: the earlier confirmed fact is
	// only retired once this replacement is actually confirmed.
	if status == "confirmed" && strings.TrimSpace(item.SupersedesID) != "" {
		if _, err := validatedPredecessorTx(ctx, tx, tenantID, contextID, item.SupersedesID, FactInput{
			Scope: item.Scope, Subject: item.Subject, Predicate: item.Predicate,
		}); err != nil {
			return Fact{}, err
		}
		if err := supersedeFactTx(ctx, tx, tenantID, contextID, item.SupersedesID); err != nil {
			return Fact{}, err
		}
	}
	if status == "rejected" {
		_, _ = tx.ExecContext(ctx, `DELETE FROM wc_facts_fts WHERE tenant_id=? AND fact_id=?`, tenantID, factID)
	} else {
		indexFactTx(ctx, tx, tenantID, item)
	}
	if err := recordEventTx(ctx, tx, tenantID, contextID, "fact_reviewed",
		fmt.Sprintf("事实审阅：%s -> %s", item.Title, status), "store", fmt.Sprintf("fact_review:%s:%d", factID, item.Version), now); err != nil {
		return Fact{}, err
	}
	if err := tx.Commit(); err != nil {
		return Fact{}, err
	}
	return item, nil
}

func reviewTargetFacts(facts map[string]Fact, id string, review FactReview, status string) ([]Fact, error) {
	item, ok := facts[id]
	if !ok {
		return nil, ErrNotFound
	}
	if item.Version != review.IfVersion {
		return nil, ErrConflict
	}
	item, err := reviewedFact(item, review, status, nowRFC3339())
	if err != nil {
		return nil, err
	}
	if status != "confirmed" || item.SupersedesID == "" {
		return []Fact{item}, nil
	}
	predecessor := facts[item.SupersedesID]
	if err := validatePredecessor(predecessor, FactInput{Scope: item.Scope, Subject: item.Subject, Predicate: item.Predicate}); err != nil {
		return nil, err
	}
	predecessor.Status = "superseded"
	predecessor.Version++
	return []Fact{item, predecessor}, nil
}

func reviewedFact(item Fact, review FactReview, status, now string) (Fact, error) {
	if review.Source != nil {
		item.Source = strings.TrimSpace(*review.Source)
	}
	if review.ObservedAt != nil {
		item.ObservedAt = strings.TrimSpace(*review.ObservedAt)
	}
	if review.SourceRevision != nil {
		item.SourceRevision = strings.TrimSpace(*review.SourceRevision)
	}
	if review.ValidUntil != nil {
		item.ValidUntil = strings.TrimSpace(*review.ValidUntil)
	}
	if err := validateObservedAt(item.ValidUntil); err != nil {
		return Fact{}, err
	}

	if status == "confirmed" {
		if strings.HasPrefix(item.Source, "dream://") {
			return Fact{}, fmt.Errorf("%w: a Dream digest is not source evidence; supply the reviewed original source and observation time", ErrInvalid)
		}
		if err := validateScopeJSON(item.Scope); err != nil {
			return Fact{}, fmt.Errorf("%w: cannot confirm a fact without a valid scope", ErrInvalid)
		}
		if strings.TrimSpace(item.Source) == "" {
			return Fact{}, fmt.Errorf("%w: cannot confirm a fact without a source", ErrInvalid)
		}
		if err := validateFactSource(item.Source, true); err != nil {
			return Fact{}, fmt.Errorf("%w: confirmed fact source is invalid", ErrInvalid)
		}
		if strings.TrimSpace(item.ObservedAt) == "" {
			return Fact{}, fmt.Errorf("%w: cannot confirm a fact without an observed_at time", ErrInvalid)
		}
		if err := validateObservedAt(item.ObservedAt); err != nil {
			return Fact{}, err
		}
	}
	item.Status = status
	item.Version++
	if status == "confirmed" {
		item.VerifiedAt = now
	}
	return item, nil
}

// SetFactCandidate stores the durable memory candidate reference for a fact.
// The store never writes durable memory itself; the workflow inbox does.
func (s *Store) SetFactCandidate(ctx context.Context, scope Scope, contextID, factID, candidateID string) (Fact, error) {
	return s.SetFactCandidateVersion(ctx, scope, contextID, factID, candidateID, 0)
}

type FactCandidateLink struct {
	FactID      string `json:"fact_id"`
	FactVersion int    `json:"fact_version"`
	Fingerprint string `json:"fingerprint"`
}

func (s *Store) SetFactCandidateVersion(ctx context.Context, scope Scope, contextID, factID, candidateID string, version int) (Fact, error) {
	tenantID, ownerID := scopeArgs(scope)
	contextID = strings.TrimSpace(contextID)
	factID = strings.TrimSpace(factID)
	candidateID = strings.TrimSpace(candidateID)
	if err := checkScopeWritable(scope); err != nil {
		return Fact{}, err
	}
	if err := requiredText("candidate id", candidateID); err != nil {
		return Fact{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Fact{}, err
	}
	defer tx.Rollback()
	if _, err := requireEditableContextTx(ctx, tx, tenantID, ownerID, contextID); err != nil {
		return Fact{}, err
	}
	target, operation, err := s.factWriteAuthority(ctx, tx, scope, contextID)
	if err != nil {
		return Fact{}, err
	}
	if target != nil {
		c, baseline, err := lockedFactCutover(ctx, tx, scope, contextID, operation)
		if err != nil {
			return Fact{}, err
		}
		item, err := target.LinkCandidate(ctx, c, baseline, FactCandidateLink{FactID: factID, FactVersion: version, Fingerprint: candidateID})
		if err != nil {
			return Fact{}, err
		}
		return item, tx.Commit()
	}
	item, err := getFactTx(ctx, tx, tenantID, contextID, factID)
	if err != nil {
		return Fact{}, err
	}
	if version != 0 && (item.Version != version || !item.Current(time.Now())) {
		return Fact{}, ErrConflict
	}
	if err := persistFactCandidate(ctx, tx, tenantID, contextID, FactCandidateLink{FactID: factID, Fingerprint: candidateID}); err != nil {
		return Fact{}, err
	}
	item.MemoryCandidateID = candidateID
	if err := tx.Commit(); err != nil {
		return Fact{}, err
	}
	return item, nil
}

func persistFactCandidate(ctx context.Context, tx *sql.Tx, tenant, id string, link FactCandidateLink) error {
	if err := requireOneRow(tx.ExecContext(ctx, `UPDATE wc_facts SET memory_candidate_id=? WHERE tenant_id=? AND id=? AND context_id=?`,
		link.Fingerprint, tenant, link.FactID, id)); err != nil {
		return err
	}
	return recordEventTx(ctx, tx, tenant, id, "fact_candidate_proposed", "提交记忆候选", "store",
		fmt.Sprintf("fact_candidate:%s:%s", link.FactID, link.Fingerprint), nowRFC3339())
}

// Recall searches facts for a context. rangeScope selects the search space:
// current (this context), related/direct (contexts reachable in one hop), or
// all (every context owned by the caller). Results are ranked by term overlap.
func (s *Store) Recall(ctx context.Context, scope Scope, contextID, rangeScope, query string) ([]Fact, error) {
	return s.recall(ctx, scope, contextID, rangeScope, query, false, nil)
}

// RecallCurrent filters validity before ranking for automatic prompt injection.
func (s *Store) RecallCurrent(ctx context.Context, scope Scope, contextID, query string) ([]Fact, error) {
	return s.RecallCurrentObserved(ctx, scope, contextID, query, nil)
}

// RecallCurrentObserved also supplies the eligible input from the exact
// snapshot used for the result. The caller must treat it as read-only.
func (s *Store) RecallCurrentObserved(ctx context.Context, scope Scope, contextID, query string, observed *RecallObservation) ([]Fact, error) {
	return s.recall(ctx, scope, contextID, "current", query, true, observed)
}

func (s *Store) recall(ctx context.Context, scope Scope, contextID, rangeScope, query string, currentOnly bool, observed *RecallObservation) ([]Fact, error) {
	tenantID, ownerID := scopeArgs(scope)
	contextID = strings.TrimSpace(contextID)
	if _, err := s.getContext(ctx, tenantID, ownerID, contextID); err != nil {
		return nil, err
	}
	if currentOnly {
		return s.recallCurrentSnapshot(ctx, scope, contextID, query, nil, observed)
	}
	contextIDs, err := s.recallScopeContexts(ctx, tenantID, ownerID, contextID, rangeScope)
	if err != nil {
		return nil, err
	}
	if len(contextIDs) == 0 {
		return []Fact{}, nil
	}
	facts, err := s.factsForContexts(ctx, scope, contextIDs)
	if err != nil {
		return nil, err
	}
	eligible := facts[:0]
	for _, f := range facts {
		if !currentOnly || f.Current(time.Now()) {
			eligible = append(eligible, f)
		}
	}
	if strings.TrimSpace(query) == "" {
		return eligible, nil
	}
	catalog := retrieval.Catalog{Groups: map[string]string{}}
	for _, context := range contextIDs {
		part, e := s.MemoryEntityCatalog(ctx, scope, context)
		if e != nil {
			return nil, e
		}
		catalog.Entities = append(catalog.Entities, part.Entities...)
		catalog.Relations = append(catalog.Relations, part.Relations...)
		for key, value := range part.Groups {
			catalog.Groups[key] = value
		}
	}
	return rankFacts(query, eligible, catalog), nil
}

// --- helpers ---

// recallScopeContexts resolves the set of context ids a recall range covers.
func (s *Store) recallScopeContexts(ctx context.Context, tenantID, ownerID, contextID, rangeScope string) ([]string, error) {
	switch strings.TrimSpace(rangeScope) {
	case "", "current", "self":
		return []string{contextID}, nil
	case "all", "global":
		rows, err := s.db.QueryContext(ctx, `
			SELECT id FROM wc_contexts WHERE tenant_id=? AND owner_id=? AND status<>'archived'`,
			tenantID, ownerID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			out = append(out, id)
		}
		return out, rows.Err()
	case "related", "direct":
		rows, err := s.db.QueryContext(ctx, `
			SELECT CASE WHEN from_id = ? THEN to_id ELSE from_id END AS other
			FROM wc_relations
			WHERE tenant_id=? AND (from_id=? OR to_id=?)
			ORDER BY other`, contextID, tenantID, contextID, contextID)
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{contextID: true}
		out := []string{}
		for rows.Next() {
			var other string
			if err := rows.Scan(&other); err != nil {
				rows.Close()
				return nil, err
			}
			if seen[other] {
				continue
			}
			seen[other] = true
			out = append(out, other)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		// Keep the anchor context first so callers can prefer local facts.
		ordered := []string{contextID}
		for _, other := range out {
			if other != contextID {
				ordered = append(ordered, other)
			}
		}
		return ordered, nil
	default:
		return nil, fmt.Errorf("%w: unknown recall scope %q", ErrInvalid, rangeScope)
	}
}

// recallStatusFilterSQL excludes retired facts (superseded/rejected) from recall.
// Stale facts are kept but marked, per the governance rule that stale means
// "needs recheck", not false.
const recallStatusFilterSQL = `status NOT IN ('superseded','rejected','archived')`

// factsForContexts returns all facts in the given contexts when no query is
// provided, excluding retired (superseded/rejected) facts.
func (s *Store) factsForContexts(ctx context.Context, scope Scope, contextIDs []string) ([]Fact, error) {
	out := []Fact{}
	for _, cid := range contextIDs {
		items, err := s.listFacts(ctx, scope, cid)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if !retiredDreamFact(item) {
				out = append(out, item)
			}
		}
	}
	return out, nil
}

// insertFactTx inserts a fact row.
func insertFactTx(ctx context.Context, tx *sql.Tx, tenantID, ownerID string, item Fact) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO wc_facts(tenant_id, id, context_id, owner_id, title, content, kind, status, scope,
			subject, predicate, source, source_excerpt, source_revision, observed_at, verified_at,
			provenance, supersedes_id, memory_candidate_id, version, created_at, valid_until)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		tenantID, item.ID, item.ContextID, ownerID, item.Title, item.Content, item.Kind, item.Status, item.Scope,
		item.Subject, item.Predicate, item.Source, item.SourceExcerpt, item.SourceRevision, item.ObservedAt, item.VerifiedAt,
		item.Provenance, item.SupersedesID, item.MemoryCandidateID, item.Version, item.CreatedAt, item.ValidUntil)
	return err
}

// indexFactTx refreshes the FTS projection for one fact. It is a rebuildable
// projection, so a failure must not roll back the fact write and errors are
// intentionally swallowed (mirrors indexContextTx).
func indexFactTx(ctx context.Context, tx *sql.Tx, tenantID string, item Fact) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM wc_facts_fts WHERE tenant_id=? AND fact_id=?`, tenantID, item.ID); err != nil {
		return
	}
	text := indexingText(item.Title, item.Subject, item.Predicate, item.Content, item.Scope)
	if text == "" {
		return
	}
	_, _ = tx.ExecContext(ctx, `INSERT INTO wc_facts_fts(tenant_id, context_id, fact_id, text) VALUES(?, ?, ?, ?)`,
		tenantID, item.ContextID, item.ID, text)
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

// getFactTx loads one fact scoped by tenant and context.
func getFactTx(ctx context.Context, tx *sql.Tx, tenantID, contextID, factID string) (Fact, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT id, context_id, title, content, kind, status, scope, subject, predicate,
		       source, source_excerpt, source_revision, observed_at, verified_at,
		       provenance, supersedes_id, memory_candidate_id, version, created_at, valid_until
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
	operation, phase, err := activeFactCutover(ctx, tx, tenant, owner, contextID)
	if err != nil {
		return nil, err
	}
	if phase == FactCutoverGmem {
		if err := tx.Rollback(); err != nil {
			return nil, err
		}
		return s.targetFacts(ctx, scope, contextID, operation)
	}
	return listFactsFrom(ctx, tx, tenant, contextID)
}

func listFactsFrom(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, tenantID, contextID string) ([]Fact, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT id, context_id, title, content, kind, status, scope, subject, predicate,
		       source, source_excerpt, source_revision, observed_at, verified_at,
		       provenance, supersedes_id, memory_candidate_id, version, created_at, valid_until
		FROM wc_facts WHERE tenant_id=? AND context_id=?
		ORDER BY created_at DESC, id`, tenantID, contextID)
	if err != nil {
		return nil, err
	}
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

// scanFactRow scans the standard fact column set.
func scanFactRow(scanner interface{ Scan(...any) error }) (Fact, error) {
	var item Fact
	err := scanner.Scan(&item.ID, &item.ContextID, &item.Title, &item.Content, &item.Kind, &item.Status,
		&item.Scope, &item.Subject, &item.Predicate, &item.Source, &item.SourceExcerpt, &item.SourceRevision,
		&item.ObservedAt, &item.VerifiedAt, &item.Provenance, &item.SupersedesID, &item.MemoryCandidateID,
		&item.Version, &item.CreatedAt, &item.ValidUntil)
	if err != nil {
		return Fact{}, err
	}
	return item, nil
}

// Current distinguishes a past confirmed observation from a presently valid fact.
func (f Fact) Current(now time.Time) bool {
	if f.Status != "confirmed" {
		return false
	}
	if f.ValidUntil == "" {
		return true
	}
	until, err := time.Parse(time.RFC3339, f.ValidUntil)
	return err == nil && now.Before(until)
}

// ExpireFacts marks declared deadlines once. Reading/recalling does not move
// these deadlines or count as new source evidence.
func (s *Store) ExpireFacts(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE wc_facts SET status='stale',version=version+1
		WHERE status IN ('confirmed','candidate','observed') AND valid_until<>'' AND julianday(valid_until)<=julianday(?)
		AND NOT EXISTS(SELECT 1 FROM wc_fact_cutovers c WHERE c.tenant_id=wc_facts.tenant_id
			AND c.context_id=wc_facts.context_id AND c.phase<>'legacy')`, now.UTC().Format(time.RFC3339Nano))
	if err != nil || (s.factAuthority == nil && s.managedFacts == nil) {
		return err
	}
	targets, err := s.activeFactTargets(ctx, nil)
	if err != nil {
		return err
	}
	var failures []error
	for _, target := range targets {
		failures = append(failures, s.expireTargetFacts(ctx, target, now))
	}
	return errors.Join(failures...)
}

func (s *Store) expireTargetFacts(ctx context.Context, target factAuthorityTarget, now time.Time) error {
	_, err := s.changeTargetFacts(ctx, target.scope, target.desktop, target.operation, func(facts map[string]Fact) ([]Fact, error) {
		var changes []Fact
		for _, f := range facts {
			if f.Status != "confirmed" && f.Status != "observed" && f.Status != "candidate" {
				continue
			}
			if deadline, err := time.Parse(time.RFC3339Nano, f.ValidUntil); err == nil && !now.Before(deadline) {
				f.Status, f.Version = "stale", f.Version+1
				changes = append(changes, f)
			}
		}
		slices.SortFunc(changes, func(a, b Fact) int { return strings.Compare(a.ID, b.ID) })
		return changes, nil
	})
	if errors.Is(err, ErrArchived) {
		return nil
	}
	return err
}

func rankFacts(query string, facts []Fact, catalog retrieval.Catalog, diagnostics ...*retrieval.Diagnostics) []Fact {
	docs := make([]retrieval.Document, 0, len(facts))
	byID := make(map[string]Fact, len(facts))
	for _, f := range facts {
		docs = append(docs, f.RecallDocument())
		byID[f.ID] = f
	}
	var trace *retrieval.Diagnostics
	if len(diagnostics) > 0 {
		trace = diagnostics[0]
	}
	matches := retrieval.RankWithDiagnostics(query, docs, 0, catalog, trace)
	out := make([]Fact, 0, len(matches))
	for _, match := range matches {
		f := byID[match.ID]
		signals := match.Signals
		f.Recall = &signals
		out = append(out, f)
	}
	return out
}

// RecallDocument exposes the ranking fields of a scoped desktop fact.
func (f Fact) RecallDocument() retrieval.Document {
	return retrieval.Document{ID: f.ID, Title: f.Title, Text: f.Content, Entities: []string{f.Subject, f.Predicate}, Kind: f.Kind, Group: f.CatalogGroup() + "\x00" + f.Subject + "\x00" + f.Predicate, Source: f.Source, Version: f.Version}
}

// CatalogGroup identifies this fact's applicability within its desktop.
func (f Fact) CatalogGroup() string {
	return entityGroup(f.ContextID, f.Scope)
}
