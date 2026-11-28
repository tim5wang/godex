package workcontext

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/platform/textutil"
)

const dreamRepresentationLinksMax = 8

type DreamMetrics struct {
	Model          string `json:"model"`
	InputBytes     int    `json:"input_bytes"`
	ModelMS        int64  `json:"model_ms"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

// Mutations preserve every original field; automatic organization only changes
// status/version. Retired evidence remains available in the archive and audit.
type DreamMutation struct {
	Before       Fact   `json:"before"`
	AfterVersion int    `json:"after_version"`
	AfterStatus  string `json:"after_status"`
	Reason       string `json:"reason"`
	CanonicalID  string `json:"canonical_id,omitempty"`
}

type dreamAppliedResult struct {
	DreamResult
	GeneratedFactIDs  []string                `json:"generated_fact_ids"`
	References        []DreamCandidate        `json:"references,omitempty"`
	SkippedCandidates []DreamSkippedCandidate `json:"skipped_candidates,omitempty"`
	Mutations         []DreamMutation         `json:"mutations,omitempty"`
	IssueIDs          []string                `json:"issue_ids,omitempty"`
	Metrics           *DreamMetrics           `json:"metrics,omitempty"`
}

func dreamModelInput(in DreamInput) string {
	type modelFact struct {
		ID         string `json:"id"`
		Title      string `json:"title"`
		Content    string `json:"content"`
		Kind       string `json:"kind"`
		Status     string `json:"status"`
		Source     string `json:"source"`
		Evidence   string `json:"source_excerpt,omitempty"`
		ObservedAt string `json:"observed_at,omitempty"`
		ValidUntil string `json:"valid_until,omitempty"`
		Truncated  bool   `json:"truncated,omitempty"`
		SessionID  string `json:"source_session_id,omitempty"`
		TurnID     string `json:"source_turn_id,omitempty"`
		Transcript string `json:"source_transcript,omitempty"`
	}
	facts := make([]modelFact, 0, len(in.Facts))
	var modelSources []Fact
	for _, f := range in.Facts {
		if retiredDreamFact(f) {
			continue
		}
		modelSources = append(modelSources, f)
		facts = append(facts, modelFact{
			ID: f.ID, Title: textutil.TruncateRunes(f.Title, 120),
			Content: textutil.TruncateRunes(f.Content, 600), Kind: f.Kind,
			Status: f.Status, Source: textutil.TruncateRunes(f.Source, 120),
			Evidence: dreamReviewExcerpt(f), ObservedAt: f.ObservedAt,
			ValidUntil: f.ValidUntil,
			Truncated:  len([]rune(f.Content)) > 600 || len([]rune(f.Title)) > 120,
			SessionID:  f.SourceSessionID, TurnID: f.SourceTurnID,
			Transcript: f.SourceTranscript,
		})
	}
	groups := dreamScopeGroups(modelSources)
	for i := range groups {
		groups[i].Scope = textutil.TruncateRunes(groups[i].Scope, 160)
	}
	records := append([]DreamRecord(nil), in.Records...)
	for i := range records {
		records[i].Value = textutil.TruncateRunes(records[i].Value, 400)
	}
	transcripts := append([]DreamTranscriptEvidence(nil), in.Transcripts...)
	for i := range transcripts {
		transcripts[i].Text = textutil.TruncateRunes(transcripts[i].Text, 1600)
	}
	raw, _ := json.Marshal(struct {
		Title           string                    `json:"title"`
		Goal            string                    `json:"goal"`
		Checkpoint      string                    `json:"checkpoint"`
		PreviousSummary string                    `json:"previous_summary"`
		Facts           []modelFact               `json:"facts"`
		Groups          []dreamScopeGroup         `json:"scope_groups"`
		Records         []DreamRecord             `json:"records,omitempty"`
		Transcripts     []DreamTranscriptEvidence `json:"transcripts,omitempty"`
	}{textutil.TruncateRunes(in.Context.Title, 120), textutil.TruncateRunes(in.Context.Goal, 160), textutil.TruncateRunes(in.Context.Checkpoint.Summary, 300), textutil.TruncateRunes(in.PreviousSummary, 400), facts, groups, records, transcripts})
	return string(raw)
}

func validateDreamRepresentations(in DreamInput, result DreamResult) ([]DreamRepresentation, error) {
	if len(result.Representations) == 0 {
		return nil, nil
	}
	known := make(map[string]bool, len(in.Facts))
	for _, f := range in.Facts {
		known[f.ID] = true
	}
	out := make([]DreamRepresentation, 0, len(result.Representations))
	for _, representation := range result.Representations {
		representation.Kind = strings.ToLower(strings.TrimSpace(representation.Kind))
		if representation.Kind != "topic" && representation.Kind != "index" && representation.Kind != "learning" {
			return nil, fmt.Errorf("invalid Dream representation kind %q", representation.Kind)
		}
		representation.Title = strings.TrimSpace(representation.Title)
		representation.Content = strings.TrimSpace(representation.Content)
		representation.Trigger = strings.TrimSpace(representation.Trigger)
		representation.FailureMode = strings.TrimSpace(representation.FailureMode)
		representation.ValidatedMethod = strings.TrimSpace(representation.ValidatedMethod)
		representation.Counterexample = strings.TrimSpace(representation.Counterexample)
		if representation.Title == "" || len([]rune(representation.Title)) > 120 ||
			representation.Content == "" || len([]rune(representation.Content)) > 1600 ||
			len(representation.SourceFactIDs) == 0 || len(representation.SourceFactIDs) > 8 ||
			len(representation.Links) > dreamRepresentationLinksMax {
			return nil, fmt.Errorf("invalid Dream representation bounds")
		}
		learningFields := representation.Trigger != "" || representation.FailureMode != "" ||
			representation.ValidatedMethod != "" || representation.Counterexample != ""
		if representation.Kind == "learning" && (representation.Trigger == "" || representation.ValidatedMethod == "") {
			return nil, fmt.Errorf("learning representation requires trigger and validated_method")
		}
		if representation.Kind != "learning" && learningFields ||
			len([]rune(representation.Trigger)) > 500 || len([]rune(representation.FailureMode)) > 800 ||
			len([]rune(representation.ValidatedMethod)) > 1200 || len([]rune(representation.Counterexample)) > 800 {
			return nil, fmt.Errorf("invalid Dream learning fields")
		}
		for _, id := range representation.SourceFactIDs {
			if !known[id] {
				return nil, fmt.Errorf("Dream representation cites unknown fact %q", id)
			}
		}
		for _, link := range representation.Links {
			if strings.TrimSpace(link) == "" || len([]rune(link)) > 180 {
				return nil, fmt.Errorf("invalid Dream representation link")
			}
		}
		out = append(out, representation)
	}
	return out, nil
}

// Shadow reviews have a bounded excerpt and cannot mutate a fact. The same
// excerpt is used for rendering and validation so a model cannot cite hidden text.
func retiredDreamFact(f Fact) bool {
	return f.Status == "archived" || f.Status == "superseded" || f.Status == "rejected"
}

func changeDreamStatus(ctx context.Context, tx *sql.Tx, tenant string, f Fact, status, reason, canonical string) (DreamMutation, error) {
	m := DreamMutation{Before: f, AfterVersion: f.Version + 1, AfterStatus: status, Reason: reason, CanonicalID: canonical}
	r, err := tx.ExecContext(ctx, `UPDATE wc_facts SET status=?,version=version+1 WHERE tenant_id=? AND context_id=? AND id=? AND version=?`, status, tenant, f.ContextID, f.ID, f.Version)
	if err != nil {
		return m, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return m, err
	}
	if n != 1 {
		return m, ErrConflict
	}
	return m, nil
}

func sameDreamApplicability(a, b Fact) bool {
	return strings.TrimSpace(a.Scope) != "" && dreamScopeKey(a.Scope) == dreamScopeKey(b.Scope) && a.Kind == b.Kind && a.Subject == b.Subject && a.Predicate == b.Predicate && a.ObservedAt == b.ObservedAt && a.ValidUntil == b.ValidUntil && a.SourceRevision == b.SourceRevision
}

// Never merge incomplete model projections, competing confirmations, or facts
// already proposed for personal promotion. Canonical content is not rewritten.
func canMergeDreamFacts(a, b Fact, semantic bool) bool {
	if a.Frozen || b.Frozen || retiredDreamFact(a) || retiredDreamFact(b) || !sameDreamApplicability(a, b) || a.Status == "stale" || b.Status == "stale" || a.Status == "verification_blocked" || b.Status == "verification_blocked" || a.MemoryCandidateID != "" || b.MemoryCandidateID != "" {
		return false
	}
	if !semantic {
		return strings.TrimSpace(a.Content) == strings.TrimSpace(b.Content)
	}
	return len([]rune(a.Content)) <= 600 && len([]rune(b.Content)) <= 600 && len([]rune(a.Title)) <= 120 && len([]rune(b.Title)) <= 120
}

func organizeDreamFacts(ctx context.Context, tx *sql.Tx, tenant string, in DreamInput, result DreamResult, now time.Time) ([]DreamMutation, []string, error) {
	facts, err := loadDreamOrganizationFacts(ctx, tx, tenant, in)
	if err != nil {
		return nil, nil, err
	}
	mutations, issues := planDreamOrganization(facts, result, now)
	for _, m := range mutations {
		if _, err := changeDreamStatus(ctx, tx, tenant, m.Before, m.AfterStatus, m.Reason, m.CanonicalID); err != nil {
			return nil, nil, err
		}
	}
	ids, err := persistDreamIssues(ctx, tx, tenant, in, issues, now)
	return mutations, ids, err
}

func planDreamOrganization(facts map[string]Fact, result DreamResult, now time.Time) ([]DreamMutation, []CutoverDreamIssue) {
	conflicting := map[string]bool{}
	for _, group := range result.Conflicts {
		for _, id := range group {
			conflicting[id] = true
		}
	}
	var mutations []DreamMutation
	change := func(id, status, reason, canonical string) {
		f := facts[id]
		mutations = append(mutations, DreamMutation{Before: f, AfterVersion: f.Version + 1,
			AfterStatus: status, Reason: reason, CanonicalID: canonical})
		f.Status = status
		f.Version++
		facts[id] = f
	}
	ids := make([]string, 0, len(facts))
	for id := range facts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		f := facts[id]
		if f.Frozen || retiredDreamFact(f) || f.MemoryCandidateID != "" {
			continue
		}
		reason := ""
		if f.Status == "candidate" && strings.HasPrefix(f.Source, "dream://") {
			reason = "derived_reference"
		}
		if f.ValidUntil != "" {
			if deadline, e := time.Parse(time.RFC3339Nano, f.ValidUntil); e == nil && !now.Before(deadline) {
				reason = "expired"
			}
		}
		if reason != "" {
			change(id, "archived", reason, "")
		}
	}
	for _, members := range dreamMergeSets(facts, ids, result.Duplicates, conflicting) {
		canonical := facts[members[0]]
		for _, id := range members[1:] {
			change(id, "archived", "duplicate", canonical.ID)
		}
	}
	issues := planDreamIssues(result.Conflicts, facts, change)
	// Ordinary observations remain explicitly unverified, without requiring a
	// separate approval task for every captured sentence.
	for _, id := range ids {
		if !facts[id].Frozen && facts[id].Status == "candidate" {
			change(id, "observed", "observation", "")
		}
	}
	return mutations, issues
}

func loadDreamOrganizationFacts(ctx context.Context, tx *sql.Tx, tenant string, in DreamInput) (map[string]Fact, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM wc_facts WHERE tenant_id=? AND context_id=? AND status='candidate' AND source LIKE 'dream://%' AND memory_candidate_id='' ORDER BY id LIMIT 64`, tenant, in.ContextID)
	if err != nil {
		return nil, err
	}
	var legacyIDs []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		legacyIDs = append(legacyIDs, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	facts := map[string]Fact{}
	for _, f := range in.Facts {
		current, e := getFactTx(ctx, tx, tenant, in.ContextID, f.ID)
		if e != nil {
			return nil, e
		}
		if current.Version != f.Version {
			return nil, ErrConflict
		}
		facts[f.ID] = f
	}
	for _, id := range legacyIDs {
		f, err := getFactTx(ctx, tx, tenant, in.ContextID, id)
		if err != nil {
			return nil, err
		}
		facts[id] = f
	}
	return facts, nil
}
