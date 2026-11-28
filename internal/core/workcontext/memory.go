package workcontext

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/platform/retrieval"
	"github.com/tim5wang/godex/internal/platform/textutil"
)

const dreamBatchSize = 16
const dreamLease = 2 * time.Minute
const dreamInputBytes = 12000
const dreamUsageWindow = 7 * 24 * time.Hour

// MemoryState separates source changes from derived maintenance and read receipts.
type MemoryState struct {
	TimeoutSeconds  int    `json:"timeout_seconds"`
	SourceSeq       int64  `json:"source_seq"`
	ProcessedSeq    int64  `json:"processed_seq"`
	Summary         string `json:"summary"`
	Enabled         bool   `json:"enabled"`
	IntervalSeconds int    `json:"interval_seconds"`
	NextRunAt       string `json:"next_run_at"`
	RunID           string `json:"run_id"`
	LeaseUntil      string `json:"lease_until"`
	Status          string `json:"status"`
	LastError       string `json:"last_error,omitempty"`
	FailureCount    int    `json:"failure_count"`
	RescanCursor    int64  `json:"rescan_cursor"`
	RescanThrough   int64  `json:"rescan_through"`
}

type MemoryChange struct {
	Seq      int64  `json:"seq"`
	Kind     string `json:"kind"`
	EntityID string `json:"entity_id"`
}

type DreamInput struct {
	CutoverOperation string                    `json:"cutover_operation,omitempty"`
	TimeoutSeconds   int                       `json:"timeout_seconds,omitempty"`
	Metrics          *DreamMetrics             `json:"-"`
	RunID            string                    `json:"run_id"`
	ContextID        string                    `json:"context_id"`
	ThroughSeq       int64                     `json:"through_seq"`
	Context          Context                   `json:"context"`
	PreviousSummary  string                    `json:"previous_summary"`
	Changes          []MemoryChange            `json:"changes"`
	Facts            []Fact                    `json:"facts"`
	Records          []DreamRecord             `json:"records,omitempty"`
	Transcripts      []DreamTranscriptEvidence `json:"transcripts,omitempty"`
	Mode             string                    `json:"mode"`
}

// DreamRecord contains one changed plan/link's bounded current state. A missing
// value denotes deletion. It supplies digest context, never evidence for facts.
type DreamRecord struct {
	Kind     string `json:"kind"`
	EntityID string `json:"entity_id"`
	Value    string `json:"value,omitempty"`
}

type DreamRepresentation struct {
	Kind            string   `json:"kind"`
	Title           string   `json:"title"`
	Content         string   `json:"content"`
	Trigger         string   `json:"trigger,omitempty"`
	FailureMode     string   `json:"failure_mode,omitempty"`
	ValidatedMethod string   `json:"validated_method,omitempty"`
	Counterexample  string   `json:"counterexample,omitempty"`
	SourceFactIDs   []string `json:"source_fact_ids"`
	Links           []string `json:"links,omitempty"`
}

// DreamTranscriptEvidence is a bounded, read-only excerpt from a session
// transcript whose source fact belongs to this desktop. It can support a note
// review in Dream, but is never emitted as a new fact or instruction.
type DreamTranscriptEvidence struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
	Ref       string `json:"transcript_ref"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
	Digest    string `json:"digest"`
}

type DreamCandidate struct {
	Title         string   `json:"title"`
	Content       string   `json:"content"`
	SourceFactIDs []string `json:"source_fact_ids"`
}

type DreamEvidenceReview struct {
	FactVersion int    `json:"fact_version,omitempty"`
	FactID      string `json:"fact_id"`
	Verdict     string `json:"verdict"`
	Quote       string `json:"quote,omitempty"`
	Reason      string `json:"reason"`
}

type DreamResult struct {
	EvidenceReviews []DreamEvidenceReview `json:"evidence_reviews,omitempty"`
	Summary         string                `json:"summary"`
	Duplicates      [][]string            `json:"duplicates,omitempty"`
	Conflicts       [][]string            `json:"conflicts,omitempty"`
	Candidates      []DreamCandidate      `json:"candidates,omitempty"`
	Representations []DreamRepresentation `json:"representations,omitempty"`
}

// Skipped proposals remain auditable, but are never inserted as work knowledge.
// This metadata is host-owned, outside the model's DreamResult schema.
type DreamSkippedCandidate struct {
	DreamCandidate
	Reason string `json:"reason"`
}

type dreamScopeGroup struct {
	ID            string   `json:"id"`
	Scope         string   `json:"scope"`
	SourceFactIDs []string `json:"source_fact_ids"`
}

// Normalize JSON formatting without coercing large numeric IDs. Plain-text
// scopes are compared conservatively; related wording does not grant more scope.
func dreamScopeKey(scope string) string {
	scope = strings.TrimSpace(scope)
	decoder := json.NewDecoder(strings.NewReader(scope))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) == nil && decoder.Decode(new(any)) == io.EOF {
		if raw, err := json.Marshal(value); err == nil {
			return "json:" + string(raw)
		}
	}
	return "text:" + scope
}

type DreamTarget struct {
	Scope     Scope
	ContextID string
}

func dreamTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

func scanMemoryState(row interface{ Scan(...any) error }) (MemoryState, error) {
	var v MemoryState
	err := row.Scan(&v.SourceSeq, &v.ProcessedSeq, &v.Summary, &v.Enabled, &v.IntervalSeconds, &v.NextRunAt, &v.RunID, &v.LeaseUntil, &v.Status, &v.LastError, &v.FailureCount, &v.RescanCursor, &v.RescanThrough, &v.TimeoutSeconds)
	return v, err
}

const memoryStateColumns = `source_seq,processed_seq,summary,enabled,interval_seconds,next_run_at,run_id,lease_until,status,last_error,failure_count,rescan_cursor,rescan_through,timeout_seconds`

func (s *Store) MemoryState(ctx context.Context, scope Scope, id string) (MemoryState, error) {
	tenant, owner := scopeArgs(scope)
	if _, err := s.getContext(ctx, tenant, owner, id); err != nil {
		return MemoryState{}, err
	}
	return scanMemoryState(s.db.QueryRowContext(ctx, `SELECT `+memoryStateColumns+` FROM wc_memory_state WHERE tenant_id=? AND context_id=?`, tenant, id))
}

func (s *Store) MemoryRevision(ctx context.Context, scope Scope) string {
	tenant, owner := scopeArgs(scope)
	var count, total, versions int64
	if s.db.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(m.source_seq),0),COALESCE(SUM((SELECT SUM(f.version) FROM wc_facts f WHERE f.tenant_id=c.tenant_id AND f.context_id=c.id)),0) FROM wc_memory_state m JOIN wc_contexts c ON c.tenant_id=m.tenant_id AND c.id=m.context_id WHERE c.tenant_id=? AND c.owner_id=?`, tenant, owner).Scan(&count, &total, &versions) != nil {
		return "unavailable"
	}
	var metadata int64
	if s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT SUM(e.version) FROM wc_memory_entities e JOIN wc_contexts c ON c.tenant_id=e.tenant_id AND c.id=e.context_id WHERE c.tenant_id=? AND c.owner_id=?),0)+COALESCE((SELECT SUM(r.version) FROM wc_entity_relations r JOIN wc_contexts c ON c.tenant_id=r.tenant_id AND c.id=r.context_id WHERE c.tenant_id=? AND c.owner_id=?),0)`, tenant, owner, tenant, owner).Scan(&metadata) != nil {
		return "unavailable"
	}
	var operations string
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(GROUP_CONCAT(id, ','),'') FROM
		(SELECT id FROM wc_fact_cutovers WHERE tenant_id=? AND owner_id=? AND phase='gmem' ORDER BY id)`,
		tenant, owner).Scan(&operations); err != nil {
		return "unavailable"
	}
	base := fmt.Sprintf("%d:%d:%d:%d:%s", count, total, versions, metadata, operations)
	if operations == "" {
		return base
	}
	targets, err := s.activeFactTargets(ctx, &scope)
	if err != nil {
		return base + ":unavailable"
	}
	for _, a := range targets {
		facts, err := s.targetFacts(ctx, scope, a.desktop, a.operation)
		if err != nil {
			return base + ":unavailable"
		}
		digest, err := factSourceHash(facts)
		if err != nil {
			return "unavailable"
		}
		base += ":" + digest
	}
	return base
}

func (s *Store) Fact(ctx context.Context, scope Scope, contextID, factID string) (Fact, error) {
	tenant, owner := scopeArgs(scope)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Fact{}, err
	}
	defer tx.Rollback()
	if _, err := getContextTx(ctx, tx, tenant, owner, contextID); err != nil {
		return Fact{}, err
	}
	lifecycle, err := s.checkPhase(ctx, tx, scope, contextID, false)
	if err != nil {
		return Fact{}, err
	}
	if lifecycle.Gmem() {
		if err := tx.Rollback(); err != nil {
			return Fact{}, err
		}
		facts, err := s.targetFacts(ctx, scope, contextID, lifecycle.Operation)
		if err != nil {
			return Fact{}, err
		}
		for _, fact := range facts {
			if fact.ID == factID {
				return fact, nil
			}
		}
		return Fact{}, ErrNotFound
	}
	return getFactTx(ctx, tx, tenant, contextID, factID)
}

// Facts loads only the owner's evidence, including retired history, without
// hydrating resources, events, sessions and task projections on each write.
func (s *Store) Facts(ctx context.Context, scope Scope, contextID string) ([]Fact, error) {
	return s.listFacts(ctx, scope, contextID)
}

// ConfigureDream changes scheduling, not source memory. It never dirties itself.
func (s *Store) ConfigureDream(ctx context.Context, scope Scope, id string, enabled bool, interval int, now time.Time) (MemoryState, error) {
	return s.ConfigureDreamWithTimeout(ctx, scope, id, enabled, interval, 0, now)
}

func (s *Store) ConfigureDreamWithTimeout(ctx context.Context, scope Scope, id string, enabled bool, interval, timeout int, now time.Time) (MemoryState, error) {
	if timeout != 0 && (timeout < 30 || timeout > 600) {
		return MemoryState{}, fmt.Errorf("%w: timeout_seconds must be 30..600", ErrInvalid)
	}
	if interval < 60 || interval > 30*24*3600 {
		return MemoryState{}, fmt.Errorf("%w: interval_seconds must be 60..2592000", ErrInvalid)
	}
	tenant, owner := scopeArgs(scope)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MemoryState{}, err
	}
	defer tx.Rollback()
	if _, err = requireEditableContextTx(ctx, tx, tenant, owner, id); err != nil {
		return MemoryState{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE wc_memory_state SET enabled=?,interval_seconds=?,next_run_at=? WHERE tenant_id=? AND context_id=?`, enabled, interval, dreamTime(now.Add(time.Duration(interval)*time.Second)), tenant, id)
	if err != nil {
		return MemoryState{}, err
	}
	if timeout != 0 {
		if _, err = tx.ExecContext(ctx, `UPDATE wc_memory_state SET timeout_seconds=? WHERE tenant_id=? AND context_id=?`, timeout, tenant, id); err != nil {
			return MemoryState{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return MemoryState{}, err
	}
	return s.MemoryState(ctx, scope, id)
}

// DueDreams is host-only. Unchanged desktops are filtered in SQL before any
// job, conversation or model call is created. Expired leases can be recovered.
func (s *Store) DueDreams(ctx context.Context, now time.Time) ([]DreamTarget, error) {
	managed := s.managedFacts != nil
	rows, err := s.db.QueryContext(ctx, `SELECT c.tenant_id,c.owner_id,c.id FROM wc_memory_state m JOIN wc_contexts c ON c.tenant_id=m.tenant_id AND c.id=m.context_id
 LEFT JOIN wc_fact_cutovers f ON f.tenant_id=c.tenant_id AND f.context_id=c.id AND f.phase<>'legacy'
 WHERE c.status='active' AND m.enabled=1 AND (m.source_seq>m.processed_seq OR m.rescan_cursor>=0 OR (f.id IS NOT NULL AND ?))
 AND m.next_run_at<=? AND (m.run_id='' OR m.lease_until<=?) AND (f.id IS NULL OR ? AND f.phase='gmem')
 ORDER BY m.next_run_at,c.id LIMIT 2`, managed, dreamTime(now), dreamTime(now), managed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DreamTarget
	for rows.Next() {
		var v DreamTarget
		if err = rows.Scan(&v.Scope.TenantID, &v.Scope.OwnerID, &v.ContextID); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// BeginDream takes an immutable, bounded source snapshot and one per-desktop
// lease. Manual full mode bypasses the dirty check; automatic work never does.
func (s *Store) BeginDream(ctx context.Context, scope Scope, id string, force, automatic bool, now time.Time) (*DreamInput, MemoryState, error) {
	tenant, owner := scopeArgs(scope)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, MemoryState{}, err
	}
	defer tx.Rollback()
	c, err := requireEditableContextTx(ctx, tx, tenant, owner, id)
	if err != nil {
		return nil, MemoryState{}, err
	}
	cutover, err := s.syncDreamCutover(ctx, tx, scope, id)
	if err != nil {
		return nil, MemoryState{}, err
	}
	state, err := scanMemoryState(tx.QueryRowContext(ctx, `SELECT `+memoryStateColumns+` FROM wc_memory_state WHERE tenant_id=? AND context_id=?`, tenant, id))
	if err != nil {
		return nil, state, err
	}
	if state.RunID != "" && state.LeaseUntil > dreamTime(now) {
		return nil, state, tx.Commit()
	}
	if (!force || automatic) && state.SourceSeq <= state.ProcessedSeq && state.RescanCursor < 0 {
		if cutover != nil && automatic && state.NextRunAt <= dreamTime(now) {
			if _, err := tx.ExecContext(ctx, `UPDATE wc_memory_state SET next_run_at=? WHERE tenant_id=? AND context_id=?`,
				dreamTime(now.Add(time.Duration(state.IntervalSeconds)*time.Second)), tenant, id); err != nil {
				return nil, state, err
			}
			return nil, state, tx.Commit()
		}
		return nil, state, tx.Commit()
	}
	if automatic && (!state.Enabled || state.NextRunAt > dreamTime(now)) {
		return nil, state, tx.Commit()
	}
	if cutover != nil && state.RunID != "" {
		recovered, err := recoverCutoverDream(ctx, tx, tenant, id, cutover, state)
		if err != nil {
			return nil, state, err
		}
		if recovered {
			if err := tx.Commit(); err != nil {
				return nil, state, err
			}
			state, err := s.MemoryState(ctx, scope, id)
			return nil, state, err
		}
	}
	if state.RunID != "" {
		if _, err = tx.ExecContext(ctx, `UPDATE wc_memory_runs SET status='failed',error='lease expired; recovered by a new run',completed_at=? WHERE id=? AND status='running'`, dreamTime(now), state.RunID); err != nil {
			return nil, state, err
		}
	}
	input := DreamInput{RunID: newID(), ContextID: id, Context: c, PreviousSummary: state.Summary, Mode: "manual", TimeoutSeconds: state.TimeoutSeconds}
	if automatic {
		input.Mode = "automatic"
	}
	from, to := state.ProcessedSeq, state.SourceSeq
	if force && !automatic {
		state.RescanCursor = 0
		state.RescanThrough = state.SourceSeq
		if _, err = tx.ExecContext(ctx, `UPDATE wc_memory_state SET rescan_cursor=0,rescan_through=? WHERE tenant_id=? AND context_id=?`, state.SourceSeq, tenant, id); err != nil {
			return nil, state, err
		}
	}
	if state.RescanCursor >= 0 {
		from, to = state.RescanCursor, state.RescanThrough
		input.Mode = "full"
	}
	input.Changes, err = dreamChanges(ctx, tx, tenant, id, from, to)
	if err != nil {
		return nil, state, err
	}
	input.ThroughSeq = to
	if len(input.Changes) > 0 {
		input.ThroughSeq = input.Changes[len(input.Changes)-1].Seq
	}
	if cutover == nil {
		err = boundDreamInput(ctx, tx, tenant, owner, id, &input)
	} else {
		input.CutoverOperation = cutover.receipt.ID
		err = boundCutoverDreamInput(ctx, tx, tenant, owner, &input, cutover.facts)
	}
	if err != nil {
		return nil, state, err
	}

	raw, err := json.Marshal(input)
	if err != nil {
		return nil, state, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO wc_memory_runs(id,tenant_id,context_id,through_seq,status,mode,input_json,created_at) VALUES(?,?,?,?,'running',?,?,?)`, input.RunID, tenant, id, input.ThroughSeq, input.Mode, string(raw), dreamTime(now))
	if err != nil {
		return nil, state, err
	}
	lease := max(dreamLease, time.Duration(input.TimeoutSeconds)*time.Second+30*time.Second)
	_, err = tx.ExecContext(ctx, `UPDATE wc_memory_state SET run_id=?,lease_until=?,status='running',last_error='' WHERE tenant_id=? AND context_id=?`, input.RunID, dreamTime(now.Add(lease)), tenant, id)
	if err != nil {
		return nil, state, err
	}
	if err = tx.Commit(); err != nil {
		return nil, state, err
	}
	state.RunID = input.RunID
	state.Status = "running"
	state.LeaseUntil = dreamTime(now.Add(lease))
	return &input, state, nil
}

func dreamRecords(ctx context.Context, tx *sql.Tx, tenant, owner, id string, changes []MemoryChange) ([]DreamRecord, error) {
	seen := map[string]bool{}
	var records []DreamRecord
	for _, c := range changes {
		key := c.Kind + ":" + c.EntityID
		if c.Kind == "context" || c.Kind == "fact" || seen[key] {
			continue
		}
		seen[key] = true
		var value any
		var err error
		switch c.Kind {
		case "todo":
			value, err = getTodoTx(ctx, tx, tenant, id, c.EntityID)
		case "delegation":
			value, err = getDelegationTx(ctx, tx, tenant, id, c.EntityID)
		case "resource":
			var r Resource
			err = tx.QueryRowContext(ctx, `SELECT r.id,r.title,r.kind,r.locator,r.node_id,cr.purpose FROM wc_resources r JOIN wc_context_resources cr ON cr.tenant_id=r.tenant_id AND cr.resource_id=r.id WHERE r.tenant_id=? AND r.owner_id=? AND cr.context_id=? AND r.id=?`, tenant, owner, id, c.EntityID).Scan(&r.ID, &r.Title, &r.Kind, &r.Locator, &r.NodeID, &r.Purpose)
			value = r
		case "session":
			var link SessionLink
			err = tx.QueryRowContext(ctx, `SELECT id,session_id,topic,created_at FROM wc_context_sessions WHERE tenant_id=? AND context_id=? AND id=?`, tenant, id, c.EntityID).Scan(&link.ID, &link.SessionID, &link.Topic, &link.CreatedAt)
			value = link
		case "relation":
			var kind, from, to, condition string
			err = tx.QueryRowContext(ctx, `SELECT kind,from_id,to_id,condition FROM wc_relations WHERE tenant_id=? AND context_id=? AND id=?`, tenant, id, c.EntityID).Scan(&kind, &from, &to, &condition)
			value = map[string]string{"kind": kind, "from_id": from, "to_id": to, "condition": condition}
		default:
			continue
		}
		r := DreamRecord{Kind: c.Kind, EntityID: c.EntityID}
		if err == nil {
			raw, e := json.Marshal(value)
			if e != nil {
				return nil, e
			}
			r.Value = textutil.TruncateRunes(string(raw), 600)
		} else if !errors.Is(err, ErrNotFound) && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		records = append(records, r)
	}
	return records, nil
}

func dreamChanges(ctx context.Context, tx *sql.Tx, tenant, id string, from, to int64) ([]MemoryChange, error) {
	// Repeated edits of one entity contribute its latest snapshot once. Ordering
	// by the last sequence keeps the watermark safe for every unprocessed entity.
	rows, err := tx.QueryContext(ctx, `SELECT MAX(seq) AS last_seq,kind,entity_id FROM wc_memory_changes WHERE tenant_id=? AND context_id=? AND seq>? AND seq<=? GROUP BY kind,entity_id ORDER BY last_seq LIMIT ?`, tenant, id, from, to, dreamBatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MemoryChange
	for rows.Next() {
		var v MemoryChange
		if err = rows.Scan(&v.Seq, &v.Kind, &v.EntityID); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func dreamFacts(ctx context.Context, tx *sql.Tx, tenant, id string, changes []MemoryChange) ([]Fact, error) {
	return dreamFactsWith(changes, func(key string) (Fact, error) { return getFactTx(ctx, tx, tenant, id, key) })
}

func dreamFactsWith(changes []MemoryChange, load func(string) (Fact, error)) ([]Fact, error) {
	seen := map[string]bool{}
	var out []Fact
	for _, c := range changes {
		if c.Kind != "fact" || seen[c.EntityID] {
			continue
		}
		seen[c.EntityID] = true
		fact, err := load(c.EntityID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, fact)
	}
	return out, nil
}

// Compare an increment with a bounded relevant part of the desktop's existing
// knowledge. This is not a claim of exhaustive semantic conflict detection.
func dreamRelatedFacts(ctx context.Context, tx *sql.Tx, tenant, id string, changed []Fact) ([]Fact, error) {
	if len(changed) == 0 {
		return changed, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+factColumns+`
		FROM wc_facts WHERE tenant_id=? AND context_id=? AND status NOT IN ('rejected','superseded','archived')
		ORDER BY created_at DESC,id LIMIT 64`, tenant, id)
	if err != nil {
		return nil, err
	}
	available, err := readFactRows(rows)
	if err != nil {
		return nil, err
	}
	return appendRelatedDreamFacts(changed, available), nil
}

func appendRelatedDreamFacts(changed, available []Fact) []Fact {
	if len(changed) == 0 {
		return changed
	}
	seen := map[string]bool{}
	var query strings.Builder
	for _, f := range changed {
		seen[f.ID] = true
		query.WriteString(f.Title + " " + textutil.TruncateRunes(f.Content, 160) + " ")
	}
	terms := retrieval.Terms(query.String())
	type rankedFact struct {
		fact  Fact
		score int
	}
	var ranked []rankedFact
	for _, f := range available {
		if seen[f.ID] {
			continue
		}
		score := 0
		text := strings.ToLower(f.Title + " " + f.Content)
		for _, term := range terms {
			if strings.Contains(text, term) {
				score++
			}
		}
		for _, source := range changed {
			if source.Subject != "" && source.Subject == f.Subject && source.Predicate == f.Predicate {
				score += 20
			}
		}
		if score > 0 {
			ranked = append(ranked, rankedFact{f, score})
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
	for i := 0; i < min(4, len(ranked)); i++ {
		changed = append(changed, ranked[i].fact)
	}
	return changed
}

// ModelInput does not contain tool schemas or the full conversation history.
func (in DreamInput) ModelInput() string { return dreamModelInput(in) }

// FinishDream applies derived output under CAS. It never rewrites confirmed
// evidence or advances past the snapshot's processed source watermark.
func (s *Store) FinishDream(ctx context.Context, scope Scope, in DreamInput, result DreamResult, runErr error, now time.Time) error {
	tenant, owner := scopeArgs(scope)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = requireEditableContextTx(ctx, tx, tenant, owner, in.ContextID); err != nil {
		return err
	}
	cutover, err := s.syncDreamCutover(ctx, tx, scope, in.ContextID)
	if err != nil {
		return err
	}
	state, err := scanMemoryState(tx.QueryRowContext(ctx, `SELECT `+memoryStateColumns+` FROM wc_memory_state WHERE tenant_id=? AND context_id=?`, tenant, in.ContextID))
	if err != nil {
		return err
	}
	if state.RunID != in.RunID {
		return ErrConflict
	}
	if cutover == nil && in.CutoverOperation != "" ||
		cutover != nil && in.CutoverOperation != cutover.receipt.ID {
		runErr = fmt.Errorf("%w: Dream's input belongs to a previous fact authority", ErrConflict)
	} else if cutover != nil {
		runErr, err = finishCutoverDream(ctx, tx, tenant, in, result, state, cutover, runErr, now)
		if err != nil {
			return err
		}
		if runErr == nil {
			return tx.Commit()
		}
	}
	var skipped []DreamSkippedCandidate
	if runErr == nil {
		result, skipped, runErr = validateDreamEvidence(in, result, func(key string) (Fact, error) { return getFactTx(ctx, tx, tenant, in.ContextID, key) })
	}
	if runErr != nil {
		err = failDream(ctx, tx, tenant, in, state, runErr, now)
	} else {
		err = applyDream(ctx, tx, tenant, in, result, skipped, state, now)
	}
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return runErr
}

func applyDream(ctx context.Context, tx *sql.Tx, tenant string, in DreamInput, result DreamResult, skipped []DreamSkippedCandidate, state MemoryState, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO wc_memory_guard VALUES(?,?)`, tenant, in.ContextID); err != nil {
		return err
	}
	if err := persistDreamRepresentations(ctx, tx, tenant, in.ContextID, result.Representations, now); err != nil {
		return err
	}
	mutations, issues, err := organizeDreamFacts(ctx, tx, tenant, in, result, now)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM wc_memory_guard WHERE tenant_id=? AND context_id=?`, tenant, in.ContextID); err != nil {
		return err
	}
	output := dreamOutput(in, result, skipped, state, mutations, issues)
	return persistDreamCompletion(ctx, tx, tenant, in, output, state, now)
}

func persistDreamRepresentations(ctx context.Context, tx *sql.Tx, tenant, id string, items []DreamRepresentation, now time.Time) error {
	for _, item := range items {
		source, err := json.Marshal(item.SourceFactIDs)
		if err != nil {
			return err
		}
		links, err := json.Marshal(item.Links)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO wc_memory_representations
			(id,tenant_id,owner_id,context_id,kind,title,content,source_ids_json,links_json,status,version,created_at,updated_at,
			 trigger_text,failure_mode,validated_method,counterexample)
			SELECT ?,c.tenant_id,c.owner_id,c.id,?,?,?,?,?,'candidate',1,?,?,?,?,?,? FROM wc_contexts c
			WHERE c.tenant_id=? AND c.id=?
			ON CONFLICT(tenant_id,context_id,kind,title) DO UPDATE SET
				content=excluded.content,source_ids_json=excluded.source_ids_json,links_json=excluded.links_json,
				trigger_text=excluded.trigger_text,failure_mode=excluded.failure_mode,
				validated_method=excluded.validated_method,counterexample=excluded.counterexample,
				version=wc_memory_representations.version+1,updated_at=excluded.updated_at`,
			"rep-"+newID(), item.Kind, item.Title, item.Content, string(source), string(links),
			dreamTime(now), dreamTime(now), item.Trigger, item.FailureMode, item.ValidatedMethod, item.Counterexample, tenant, id); err != nil {
			return err
		}
	}
	return nil
}

func dreamOutput(in DreamInput, result DreamResult, skipped []DreamSkippedCandidate, state MemoryState, mutations []DreamMutation, issues []string) dreamAppliedResult {
	references := result.Candidates
	result.Candidates = nil
	if strings.TrimSpace(result.Summary) == "" {
		result.Summary = state.Summary
	}
	return dreamAppliedResult{DreamResult: result, GeneratedFactIDs: []string{}, References: references, SkippedCandidates: skipped,
		Mutations: mutations, IssueIDs: issues, Metrics: in.Metrics}
}

func persistDreamCompletion(ctx context.Context, tx *sql.Tx, tenant string, in DreamInput, result dreamAppliedResult, state MemoryState, now time.Time) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE wc_memory_runs SET status='completed',result_json=?,completed_at=? WHERE id=?`, string(raw), dreamTime(now), in.RunID); err != nil {
		return err
	}
	next := now.Add(dreamCadence(ctx, tx, tenant, in.ContextID, state.IntervalSeconds, now))
	cursor := state.RescanCursor
	if in.Mode == "full" {
		cursor = in.ThroughSeq
		if cursor >= state.RescanThrough {
			cursor = -1
		}
	}
	if state.SourceSeq > in.ThroughSeq || cursor >= 0 {
		next = now.Add(time.Minute)
	}
	_, err = tx.ExecContext(ctx, `UPDATE wc_memory_state SET processed_seq=MAX(processed_seq,?),summary=?,run_id='',lease_until='',status='completed',last_error='',failure_count=0,next_run_at=?,rescan_cursor=? WHERE tenant_id=? AND context_id=?`, in.ThroughSeq, result.Summary, dreamTime(next), cursor, tenant, in.ContextID)
	return err
}

// dreamCadence lengthens maintenance for an inactive desktop and shortens it
// when recent recalls concentrate on a small working set. It changes only the
// future check time, never the source watermark or fact validity.
func dreamCadence(ctx context.Context, tx *sql.Tx, tenant, id string, interval int, now time.Time) time.Duration {
	base := time.Duration(interval) * time.Second
	since := dreamTime(now.Add(-dreamUsageWindow))
	var used, total int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(CASE WHEN last_referenced_at>=? THEN 1 ELSE 0 END),0)
		FROM wc_facts WHERE tenant_id=? AND context_id=? AND status IN ('confirmed','observed') AND (valid_until='' OR valid_until>?)`,
		since, tenant, id, dreamTime(now)).Scan(&total, &used); err != nil || total == 0 {
		return base
	}
	if used == 0 {
		return min(2*base, 30*24*time.Hour)
	}
	if used*4 >= total {
		return max(base/2, time.Minute)
	}
	return base
}

func failDream(ctx context.Context, tx *sql.Tx, tenant string, in DreamInput, state MemoryState, runErr error, now time.Time) error {
	metrics, _ := json.Marshal(dreamAppliedResult{Metrics: in.Metrics})
	message := textutil.TruncateRunes(runErr.Error(), 600)
	backoff := 5 * time.Minute * time.Duration(1<<min(state.FailureCount, 6))
	if _, err := tx.ExecContext(ctx, `UPDATE wc_memory_runs SET status='failed',error=?,completed_at=?,result_json=? WHERE id=?`, message, dreamTime(now), string(metrics), in.RunID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE wc_memory_state SET run_id='',lease_until='',status='failed',last_error=?,failure_count=failure_count+1,next_run_at=? WHERE tenant_id=? AND context_id=?`, message, dreamTime(now.Add(backoff)), tenant, in.ContextID)
	return err
}
