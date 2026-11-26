package workcontext

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/platform/textutil"
)

// Evidence is supplied by the host's tool-event recorder. Model
// arguments only name tool call IDs; they cannot construct these receipts.
type VerificationEvidence struct {
	Successful   bool           `json:"successful"`
	Error        string         `json:"error,omitempty"`
	ToolCallID   string         `json:"tool_call_id"`
	ToolName     string         `json:"tool_name"`
	Input        map[string]any `json:"input"`
	OutputSHA256 string         `json:"output_sha256"`
	Excerpt      string         `json:"excerpt"`
	ObservedAt   string         `json:"observed_at"`
}

type VerificationOperation struct {
	humanEdit   *HumanFactEdit
	Action      string                 `json:"action"`
	FactID      string                 `json:"fact_id,omitempty"`
	IfVersion   int                    `json:"if_version,omitempty"`
	FactIDs     []string               `json:"fact_ids,omitempty"`
	Versions    map[string]int         `json:"versions,omitempty"`
	KeepID      string                 `json:"keep_id,omitempty"`
	IssueID     string                 `json:"issue_id,omitempty"`
	Reason      string                 `json:"reason"`
	BlockKind   string                 `json:"block_kind,omitempty"`
	Replacement *FactInput             `json:"replacement,omitempty"`
	Evidence    []VerificationEvidence `json:"evidence,omitempty"`
}

type VerificationChange struct {
	Before *Fact `json:"before,omitempty"`
	After  Fact  `json:"after"`
}

type VerificationEntry struct {
	Action           string                 `json:"action"`
	Reason           string                 `json:"reason"`
	BlockKind        string                 `json:"block_kind,omitempty"`
	Evidence         []VerificationEvidence `json:"evidence,omitempty"`
	Changes          []VerificationChange   `json:"changes"`
	ResolvedIssueIDs []string               `json:"resolved_issue_ids,omitempty"`
}

type MemoryVerificationRecord struct {
	ActorID   string              `json:"actor_id,omitempty"`
	ID        string              `json:"id"`
	SessionID string              `json:"session_id"`
	TurnID    string              `json:"turn_id"`
	CreatedAt string              `json:"created_at"`
	Entries   []VerificationEntry `json:"entries"`
}

// ApplyMemoryVerification is one atomic batch. Authorization is host-owned in
// the session tool adapter; all identities here are supplied by that adapter.
func (s *Store) ApplyMemoryVerification(ctx context.Context, scope Scope, id, sessionID, turnID string, ops []VerificationOperation) (MemoryVerificationRecord, error) {
	return s.applyMemoryVerification(ctx, scope, id, MemoryVerificationRecord{SessionID: sessionID, TurnID: turnID}, ops)
}

func (s *Store) applyMemoryVerification(ctx context.Context, scope Scope, id string, record MemoryVerificationRecord, ops []VerificationOperation) (MemoryVerificationRecord, error) {
	if err := checkScopeWritable(scope); err != nil {
		return record, err
	}
	if len(ops) == 0 || len(ops) > 16 || (record.ActorID == "" && (record.SessionID == "" || record.TurnID == "")) {
		return record, fmt.Errorf("%w: verification requires a task and 1..16 operations", ErrInvalid)
	}
	tenant, owner := scopeArgs(scope)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return record, err
	}
	defer tx.Rollback()
	if _, err = requireEditableContextTx(ctx, tx, tenant, owner, id); err != nil {
		return record, err
	}
	target, operation, err := s.factWriteAuthority(ctx, tx, scope, id)
	if err != nil {
		return record, err
	}
	record.ID = newID()
	if target != nil {
		record, err = verifyAtCutover(ctx, tx, scope, id, operation, target, record, ops)
	} else {
		record, err = applyLegacyVerification(ctx, tx, tenant, owner, id, record, ops)
	}
	if err != nil {
		return record, err
	}
	return record, tx.Commit()
}

func verifyAtCutover(ctx context.Context, tx *sql.Tx, scope Scope, id, operation string, target FactAuthority,
	record MemoryVerificationRecord, ops []VerificationOperation) (MemoryVerificationRecord, error) {
	c, facts, err := lockedFactCutover(ctx, tx, scope, id, operation)
	if err != nil {
		return record, err
	}
	tenant, _ := scopeArgs(scope)
	return target.Verify(ctx, c, facts, func(snapshot map[string]Fact, at time.Time) (MemoryVerificationRecord, error) {
		staged := maps.Clone(snapshot)
		load := func(key string) (Fact, error) {
			f, ok := staged[key]
			if !ok {
				return Fact{}, ErrNotFound
			}
			return f, nil
		}
		issues := func() ([]MemoryIssue, error) { return memoryIssuesWithFacts(ctx, tx, tenant, id, load) }
		err := planVerification(&record, id, ops, at, load, issues, func(entry VerificationEntry) error {
			if err := guardFrozenVerification(entry, maps.Values(staged)); err != nil {
				return err
			}
			for _, change := range entry.Changes {
				staged[change.After.ID] = change.After
			}
			return nil
		})
		return record, err
	})
}

func applyLegacyVerification(ctx context.Context, tx *sql.Tx, tenant, owner, id string, record MemoryVerificationRecord, ops []VerificationOperation) (MemoryVerificationRecord, error) {
	load := func(key string) (Fact, error) { return getFactTx(ctx, tx, tenant, id, key) }
	issues := func() ([]MemoryIssue, error) { return memoryIssuesTx(ctx, tx, tenant, id) }
	if err := planVerification(&record, id, ops, time.Now().UTC(), load, issues, func(entry VerificationEntry) error {
		if entry.Action != "human_edit" {
			facts, err := listFactsFrom(ctx, tx, tenant, id)
			if err != nil {
				return err
			}
			if err := guardFrozenVerification(entry, slices.Values(facts)); err != nil {
				return err
			}
		}
		for _, change := range entry.Changes {
			f := change.After
			if change.Before == nil {
				if err := insertFactTx(ctx, tx, tenant, owner, f); err != nil {
					return err
				}
			} else if err := writeVerifiedFact(ctx, tx, tenant, *change.Before, f); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return record, err
	}
	return record, persistVerificationRecord(ctx, tx, tenant, id, record)
}

func planVerification(record *MemoryVerificationRecord, id string, ops []VerificationOperation, now time.Time,
	load func(string) (Fact, error), issues func() ([]MemoryIssue, error), stage func(VerificationEntry) error) error {
	record.CreatedAt = dreamTime(now)
	for _, op := range ops {
		if strings.TrimSpace(op.Reason) == "" || len([]rune(op.Reason)) > 1200 {
			return fmt.Errorf("%w: a bounded verification reason is required", ErrInvalid)
		}
		entry, err := planVerificationOperation(id, record.ID, op, now, load, issues)
		if err != nil {
			return err
		}
		if err := stage(entry); err != nil {
			return err
		}
		record.Entries = append(record.Entries, entry)
	}
	return nil
}

func planVerificationOperation(id, auditID string, op VerificationOperation, now time.Time,
	load func(string) (Fact, error), issues func() ([]MemoryIssue, error)) (VerificationEntry, error) {
	entry := VerificationEntry{Action: op.Action, Reason: op.Reason, BlockKind: op.BlockKind, Evidence: op.Evidence}
	if op.Action == "resolve_conflict" {
		open, err := issues()
		if err != nil {
			return entry, err
		}
		for _, issue := range open {
			if issue.ID == op.IssueID {
				entry.ResolvedIssueIDs = issue.issueIDs
				op.FactIDs = nil
				for _, f := range issue.Facts {
					op.FactIDs = append(op.FactIDs, f.ID)
				}
				break
			}
		}
		if len(entry.ResolvedIssueIDs) == 0 {
			return entry, ErrConflict
		}
	}
	var err error
	switch op.Action {
	case "human_edit":
		entry.Changes, err = planHumanFactEdit(load, auditID, op, now)
	case "confirm", "archive", "block", "replace":
		entry.Changes, err = verifyOneFact(load, id, auditID, op, now)
	case "merge", "resolve_conflict":
		entry.Changes, err = verifyFactGroup(load, auditID, op, now)
	default:
		err = fmt.Errorf("%w: unsupported verification action", ErrInvalid)
	}
	return entry, err
}

func persistVerificationRecord(ctx context.Context, tx *sql.Tx, tenant, id string, record MemoryVerificationRecord) error {
	for _, entry := range record.Entries {
		if len(entry.ResolvedIssueIDs) == 0 {
			continue
		}
		raw, err := json.Marshal(entry.Changes)
		if err != nil {
			return err
		}
		for _, key := range entry.ResolvedIssueIDs {
			if err := requireOneRow(tx.ExecContext(ctx, `UPDATE wc_memory_issues SET status='resolved',resolution_json=? WHERE tenant_id=? AND context_id=? AND id=?`,
				string(raw), tenant, id, key)); err != nil {
				return err
			}
		}
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO wc_memory_verifications VALUES(?,?,?,?,?,?,?)`, record.ID, tenant, id, record.SessionID, record.TurnID, record.CreatedAt, string(raw)); err != nil {
		return err
	}
	if record.ActorID != "" {
		return recordEventTx(ctx, tx, tenant, id, "fact_reviewed", "人工修改事实", record.ActorID, "memory_verification:"+record.ID, record.CreatedAt)
	}
	return recordEventTx(ctx, tx, tenant, id, "fact_reviewed", fmt.Sprintf("Agent 深度核实：%d 项处理", len(record.Entries)),
		"session://"+record.SessionID, "memory_verification:"+record.ID, record.CreatedAt)
}

func requireVerificationEvidence(evidence []VerificationEvidence) error {
	if len(evidence) == 0 || len(evidence) > 8 {
		return fmt.Errorf("%w: successful objective tool evidence is required", ErrInvalid)
	}
	for _, e := range evidence {
		if !e.Successful || e.ToolCallID == "" || e.ToolName == "" || len(e.OutputSHA256) != 64 || e.Excerpt == "" || e.ObservedAt == "" || validateObservedAt(e.ObservedAt) != nil {
			return fmt.Errorf("%w: invalid host evidence receipt", ErrInvalid)
		}
	}
	return nil
}

func confirmedWithEvidence(f Fact, auditID string, op VerificationOperation, now time.Time) (Fact, error) {
	if err := requireVerificationEvidence(op.Evidence); err != nil {
		return f, err
	}
	if err := validateScopeJSON(f.Scope); err != nil {
		return f, err
	}
	if f.ValidUntil != "" {
		deadline, e := time.Parse(time.RFC3339Nano, f.ValidUntil)
		if e != nil || !now.Before(deadline) {
			return f, fmt.Errorf("%w: expired evidence must be archived or replaced", ErrInvalid)
		}
	}
	f.Status = "confirmed"
	f.Provenance = "system_query"
	f.ObservedAt = dreamTime(now)
	f.VerifiedAt = dreamTime(now)
	f.Source = "verification://" + auditID + "/" + f.ID
	raw, _ := json.Marshal(op.Evidence)
	sum := sha256.Sum256(raw)
	f.SourceRevision = hex.EncodeToString(sum[:])
	f.SourceExcerpt = textutil.TruncateRunes(op.Reason+"\n"+op.Evidence[0].ToolName+" "+op.Evidence[0].Excerpt, 1800)
	return f, nil
}

func verifiedChange(before, after Fact) VerificationChange {
	after.Version = before.Version + 1
	return VerificationChange{Before: &before, After: after}
}

func writeVerifiedFact(ctx context.Context, tx *sql.Tx, tenant string, before, after Fact) error {
	r, err := tx.ExecContext(ctx, `UPDATE wc_facts SET title=?,content=?,status=?,source=?,source_excerpt=?,source_revision=?,observed_at=?,verified_at=?,provenance=?,version=?,frozen=? WHERE tenant_id=? AND context_id=? AND id=? AND version=?`, after.Title, after.Content, after.Status, after.Source, after.SourceExcerpt, after.SourceRevision, after.ObservedAt, after.VerifiedAt, after.Provenance, after.Version, after.Frozen, tenant, before.ContextID, before.ID, before.Version)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}

func verifyOneFact(load func(string) (Fact, error), id, auditID string, op VerificationOperation, now time.Time) ([]VerificationChange, error) {
	f, err := load(op.FactID)
	if err != nil {
		return nil, err
	}
	if op.IfVersion <= 0 || f.Version != op.IfVersion {
		return nil, ErrConflict
	}
	if f.Frozen {
		return nil, errFrozenFact
	}
	after := f
	if op.Action == "confirm" || op.Action == "replace" {
		if err := requireVerificationPredecessor(load, f, nil); err != nil {
			return nil, err
		}
	}
	switch op.Action {
	case "confirm":
		if retiredDreamFact(f) {
			return nil, fmt.Errorf("%w: retired facts cannot be silently revived", ErrInvalid)
		}
		after, err = confirmedWithEvidence(f, auditID, op, now)
	case "archive":
		expired := false
		if f.ValidUntil != "" {
			t, e := time.Parse(time.RFC3339Nano, f.ValidUntil)
			expired = e == nil && !now.Before(t)
		}
		if !expired && !retiredDreamFact(f) {
			err = requireVerificationEvidence(op.Evidence)
		}
		after.Status = "archived"
	case "block":
		if retiredDreamFact(f) {
			return nil, fmt.Errorf("%w: retired fact does not require verification", ErrInvalid)
		}
		if op.BlockKind != "decision" && op.BlockKind != "missing_evidence" && op.BlockKind != "access" {
			return nil, fmt.Errorf("%w: block_kind must explain the blocker", ErrInvalid)
		}
		if (op.BlockKind != "decision" || (f.Kind != "preference" && f.Kind != "decision")) && len(op.Evidence) == 0 {
			return nil, fmt.Errorf("%w: attempt objective checks before recording a blocker", ErrInvalid)
		}
		if op.BlockKind == "access" {
			failed := false
			for _, e := range op.Evidence {
				failed = failed || !e.Successful
			}
			if !failed {
				return nil, fmt.Errorf("%w: access blocker needs a failed tool receipt", ErrInvalid)
			}
		}
		after.Status = "verification_blocked"
		after.SourceExcerpt = textutil.TruncateRunes("核实受阻 ["+op.BlockKind+"]: "+op.Reason+"\n"+f.SourceExcerpt, 1800)
	case "replace":
		return replaceVerifiedFact(id, auditID, f, op, now)
	}
	if err != nil {
		return nil, err
	}
	return []VerificationChange{verifiedChange(f, after)}, nil
}

func replaceVerifiedFact(id, auditID string, old Fact, op VerificationOperation, now time.Time) ([]VerificationChange, error) {
	if op.Replacement == nil || strings.TrimSpace(op.Replacement.Title) == "" || strings.TrimSpace(op.Replacement.Content) == "" || len([]rune(op.Replacement.Title)) > 200 || len([]rune(op.Replacement.Content)) > 4000 {
		return nil, fmt.Errorf("%w: a bounded replacement title and content is required", ErrInvalid)
	}
	if retiredDreamFact(old) {
		return nil, fmt.Errorf("%w: retired fact cannot be replaced again", ErrInvalid)
	}
	if op.Replacement.Scope != "" && dreamScopeKey(op.Replacement.Scope) != dreamScopeKey(old.Scope) {
		return nil, fmt.Errorf("%w: replacement cannot widen applicability", ErrInvalid)
	}
	f := Fact{ID: newID(), ContextID: id, Title: op.Replacement.Title, Content: op.Replacement.Content, Kind: old.Kind, Scope: old.Scope, Subject: old.Subject, Predicate: old.Predicate, SupersedesID: old.ID, Version: 1, CreatedAt: dreamTime(now), ValidUntil: op.Replacement.ValidUntil}
	if err := validateObservedAt(f.ValidUntil); err != nil {
		return nil, err
	}
	f, err := confirmedWithEvidence(f, auditID, op, now)
	if err != nil {
		return nil, err
	}
	after := old
	after.Status = "superseded"
	return []VerificationChange{verifiedChange(old, after), {After: f}}, nil
}

func verifyFactGroup(load func(string) (Fact, error), auditID string, op VerificationOperation, now time.Time) ([]VerificationChange, error) {
	ids := op.FactIDs
	if len(ids) < 2 || len(ids) > 32 {
		return nil, fmt.Errorf("%w: a bounded fact group is required", ErrInvalid)
	}
	var facts []Fact
	seen := map[string]bool{}
	var keep Fact
	for _, key := range ids {
		if seen[key] {
			return nil, ErrInvalid
		}
		seen[key] = true
		f, err := load(key)
		if err != nil {
			return nil, err
		}
		if op.Versions[key] <= 0 || f.Version != op.Versions[key] {
			return nil, ErrConflict
		}
		if f.Frozen {
			return nil, errFrozenFact
		}
		if retiredDreamFact(f) {
			return nil, ErrConflict
		}
		facts = append(facts, f)
		if f.ID == op.KeepID {
			keep = f
		}
	}
	if keep.ID == "" {
		return nil, ErrInvalid
	}
	for _, f := range facts {
		if dreamScopeKey(f.Scope) != dreamScopeKey(keep.Scope) || f.Kind != keep.Kind || f.Subject != keep.Subject || f.Predicate != keep.Predicate {
			return nil, fmt.Errorf("%w: group cannot widen applicability or change its subject", ErrInvalid)
		}
	}
	if err := requireVerificationPredecessor(load, keep, seen); err != nil {
		return nil, err
	}
	verified, err := confirmedWithEvidence(keep, auditID, op, now)
	if err != nil {
		return nil, err
	}
	var changes []VerificationChange
	for _, f := range facts {
		after := f
		after.Status = "archived"
		if f.ID == keep.ID {
			after = verified
		}
		changes = append(changes, verifiedChange(f, after))
	}
	return changes, nil
}

func (s *Store) MemoryVerificationHistory(ctx context.Context, scope Scope, id, sessionID, turnID string) ([]MemoryVerificationRecord, error) {
	return s.memoryVerificationHistory(ctx, scope, id, sessionID, turnID, "")
}

func (s *Store) memoryVerificationHistory(ctx context.Context, scope Scope, id, sessionID, turnID, since string) ([]MemoryVerificationRecord, error) {
	tenant, owner := scopeArgs(scope)
	if _, err := s.getContext(ctx, tenant, owner, id); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var pending []MemoryVerificationRecord
	lifecycle, err := readFactLifecycle(ctx, tx, tenant, owner, id)
	if err != nil {
		return nil, err
	}
	if lifecycle.Gmem() {
		target := s.authorityFor(scope, id, lifecycle.Operation)
		if target == nil {
			return nil, ErrConflict
		}
		c, _, err := lockedFactCutover(ctx, tx, scope, id, lifecycle.Operation)
		if err != nil {
			return nil, err
		}
		pending, err = target.Verifications(ctx, c)
		if err != nil {
			return nil, err
		}
		slices.Reverse(pending)
	}
	out := []MemoryVerificationRecord{}
	filtered := sessionID != "" && turnID != ""
	limited := !filtered && since == ""
	for _, record := range pending {
		if record.CreatedAt >= since && (!filtered || record.SessionID == sessionID && record.TurnID == turnID) {
			out = append(out, record)
		}
	}
	if limited && len(out) >= 50 {
		return out[:50], nil
	}
	q := `SELECT result_json FROM wc_memory_verifications WHERE tenant_id=? AND context_id=?`
	args := []any{tenant, id}
	if filtered {
		q += ` AND session_id=? AND turn_id=?`
		args = append(args, sessionID, turnID)
	}
	if since != "" {
		q += ` AND created_at>=?`
		args = append(args, since)
	}
	q += ` ORDER BY rowid DESC`
	if limited {
		q += ` LIMIT ?`
		args = append(args, 50-len(out))
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		var v MemoryVerificationRecord
		if err = json.Unmarshal([]byte(raw), &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// A pending superseding proposal must not silently leave its predecessor live,
// or mutate a predecessor whose version was never checked by this operation.
func requireVerificationPredecessor(load func(string) (Fact, error), f Fact, included map[string]bool) error {
	if f.SupersedesID == "" {
		return nil
	}
	predecessor, err := load(f.SupersedesID)
	if err != nil {
		return err
	}
	if !retiredDreamFact(predecessor) && !included[predecessor.ID] {
		return fmt.Errorf("%w: pending supersedes proposal requires merge including the predecessor and both versions before confirmation/replacement", ErrInvalid)
	}
	return nil
}

// A different fact ID cannot bypass the owner's choice for an exact claim or
// for a claim with the same explicit identity and applicability.
func guardFrozenVerification(entry VerificationEntry, facts iter.Seq[Fact]) error {
	if entry.Action == "human_edit" {
		return nil
	}
	for fact := range facts {
		if !fact.Frozen {
			continue
		}
		for _, change := range entry.Changes {
			next := change.After
			if next.ID == fact.ID || next.Status != "confirmed" ||
				next.Kind != fact.Kind || dreamScopeKey(next.Scope) != dreamScopeKey(fact.Scope) {
				continue
			}
			exact := strings.EqualFold(strings.Join(strings.Fields(next.Content), " "), strings.Join(strings.Fields(fact.Content), " "))
			sameIdentity := next.Subject != "" && next.Predicate != "" && next.Subject == fact.Subject && next.Predicate == fact.Predicate
			if exact || sameIdentity {
				return errFrozenFact
			}
		}
	}
	return nil
}
