package workcontext

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type CutoverDreamFeed struct {
	Facts       []Fact
	ChangedIDs  []string
	Offset      int
	LastReceipt *CutoverDreamReceipt
}

type CutoverDreamReceipt struct {
	RunID           string                       `json:"run_id"`
	Result          json.RawMessage              `json:"result"`
	Issues          []CutoverDreamIssue          `json:"issues,omitempty"`
	Representations []CutoverDreamRepresentation `json:"representations,omitempty"`
	At              time.Time                    `json:"at"`
	Reverts         string                       `json:"reverts,omitempty"`
	Resolution      *CutoverIssueResolution      `json:"resolution,omitempty"`
}

type CutoverDreamRepresentation struct {
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Content     string `json:"content"`
	Trigger     string `json:"trigger,omitempty"`
	FailureMode string `json:"failure_mode,omitempty"`
	Method      string `json:"validated_method,omitempty"`
	Counter     string `json:"counterexample,omitempty"`
	SourceJSON  string `json:"source_json"`
	LinksJSON   string `json:"links_json"`
}

// A nil callback only looks up the committed receipt.
type CutoverDreamChanges func(map[string]Fact) ([]Fact, CutoverDreamReceipt, error)

type dreamCutover struct {
	target          FactAuthority
	receipt         FactCutover
	baseline, facts []Fact
	last            *CutoverDreamReceipt
}

func (s *Store) syncDreamCutover(ctx context.Context, tx *sql.Tx, scope Scope, id string) (*dreamCutover, error) {
	target, operation, err := s.factWriteAuthority(ctx, tx, scope, id)
	if err != nil || target == nil {
		return nil, err
	}
	c, baseline, err := lockedFactCutover(ctx, tx, scope, id, operation)
	if err != nil {
		return nil, err
	}
	offset := c.DreamOffset
	feed, err := target.DreamFeed(ctx, c, baseline, offset)
	if err != nil {
		return nil, err
	}
	if feed.LastReceipt != nil {
		tenant, _ := scopeArgs(scope)
		if err := restoreDreamSideEffect(ctx, tx, tenant, id, *feed.LastReceipt); err != nil {
			return nil, err
		}
	}
	if feed.Offset != offset {
		tenant, _ := scopeArgs(scope)
		if err := appendDreamChanges(ctx, tx, tenant, id, feed.ChangedIDs); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE wc_fact_cutovers SET dream_offset=? WHERE id=?`, feed.Offset, operation); err != nil {
			return nil, err
		}
	}
	return &dreamCutover{target: target, receipt: c, baseline: baseline, facts: feed.Facts, last: feed.LastReceipt}, nil
}

func appendDreamChanges(ctx context.Context, tx *sql.Tx, tenant, id string, changed []string) error {
	if len(changed) == 0 {
		return nil
	}
	var seq int64
	if err := tx.QueryRowContext(ctx, `UPDATE wc_memory_state SET source_seq=source_seq+? WHERE tenant_id=? AND context_id=? RETURNING source_seq`,
		len(changed), tenant, id).Scan(&seq); err != nil {
		return err
	}
	base := seq - int64(len(changed)) + 1
	for i, factID := range changed {
		if _, err := tx.ExecContext(ctx, `INSERT INTO wc_memory_changes VALUES(?,?,?,'fact',?)`, tenant, id, base+int64(i), factID); err != nil {
			return err
		}
	}
	return nil
}

func boundCutoverDreamInput(ctx context.Context, tx *sql.Tx, tenant, owner string, in *DreamInput, available []Fact) error {
	byID := make(map[string]Fact, len(available))
	var related []Fact
	for _, f := range available {
		byID[f.ID] = f
		if !retiredDreamFact(f) && len(related) < 64 {
			related = append(related, f)
		}
	}
	return boundDreamInputWith(in, func() error {
		var err error
		in.Facts, err = dreamFactsWith(in.Changes, func(key string) (Fact, error) { return factFromSnapshot(byID, key) })
		if err != nil {
			return err
		}
		in.Records, err = dreamRecords(ctx, tx, tenant, owner, in.ContextID, in.Changes)
		return err
	}, func(changed []Fact) ([]Fact, error) { return appendRelatedDreamFacts(changed, related), nil })
}

func factFromSnapshot(facts map[string]Fact, key string) (Fact, error) {
	f, ok := facts[key]
	if !ok {
		return Fact{}, ErrNotFound
	}
	return f, nil
}

func planCutoverDream(in DreamInput, result DreamResult, state MemoryState, facts map[string]Fact, now time.Time) ([]Fact, CutoverDreamReceipt, error) {
	receipt := CutoverDreamReceipt{RunID: in.RunID, At: now}
	checked, skipped, err := validateDreamEvidence(in, result, func(key string) (Fact, error) {
		return factFromSnapshot(facts, key)
	})
	if err != nil {
		return nil, receipt, err
	}
	inputFacts := map[string]Fact{}
	for _, expected := range in.Facts {
		current, ok := facts[expected.ID]
		if !ok || current.Version != expected.Version {
			return nil, receipt, ErrConflict
		}
		inputFacts[current.ID] = current
	}
	mutations, issues := planDreamOrganization(inputFacts, checked, now)
	receipt.Issues = issues
	ids := make([]string, 0, len(issues))
	for _, issue := range issues {
		ids = append(ids, issue.ID)
	}
	receipt.Result, err = json.Marshal(dreamOutput(in, checked, skipped, state, mutations, ids))
	if err != nil {
		return nil, receipt, err
	}
	for _, rep := range checked.Representations {
		source, sourceErr := json.Marshal(rep.SourceFactIDs)
		links, linksErr := json.Marshal(rep.Links)
		if sourceErr != nil || linksErr != nil {
			return nil, receipt, fmt.Errorf("%w: encode Dream representation", ErrInvalid)
		}
		receipt.Representations = append(receipt.Representations, CutoverDreamRepresentation{
			Kind: rep.Kind, Title: rep.Title, Content: rep.Content,
			Trigger: rep.Trigger, FailureMode: rep.FailureMode, Method: rep.ValidatedMethod, Counter: rep.Counterexample,
			SourceJSON: string(source), LinksJSON: string(links),
		})
	}
	return dreamMutationFacts(mutations), receipt, nil
}

func dreamMutationFacts(mutations []DreamMutation) []Fact {
	changes := make([]Fact, 0, len(mutations))
	for _, mutation := range mutations {
		f := mutation.Before
		f.Version, f.Status = mutation.AfterVersion, mutation.AfterStatus
		changes = append(changes, f)
	}
	return changes
}

func recoverCutoverDream(ctx context.Context, tx *sql.Tx, tenant, id string, cutover *dreamCutover, state MemoryState) (bool, error) {
	receipt, found, err := cutover.target.ApplyDream(ctx, cutover.receipt, cutover.baseline, state.RunID, nil)
	if err != nil || !found {
		return found, err
	}
	return true, applyDreamReceipt(ctx, tx, tenant, id, state, receipt)
}

func finishCutoverDream(ctx context.Context, tx *sql.Tx, tenant string, in DreamInput, result DreamResult, state MemoryState,
	cutover *dreamCutover, runErr error, now time.Time) (error, error) {
	var derive CutoverDreamChanges
	if runErr == nil {
		derive = func(facts map[string]Fact) ([]Fact, CutoverDreamReceipt, error) {
			return planCutoverDream(in, result, state, facts, now)
		}
	}
	receipt, found, err := cutover.target.ApplyDream(ctx, cutover.receipt, cutover.baseline, in.RunID, derive)
	if err != nil {
		if errors.Is(err, ErrInvalid) || errors.Is(err, ErrConflict) {
			return err, nil
		}
		return nil, err
	}
	if found {
		return nil, applyDreamReceipt(ctx, tx, tenant, in.ContextID, state, receipt)
	}
	return runErr, nil
}

func applyDreamReceipt(ctx context.Context, tx *sql.Tx, tenant, id string, state MemoryState, receipt CutoverDreamReceipt) error {
	if state.RunID != receipt.RunID {
		return ErrConflict
	}
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT input_json FROM wc_memory_runs WHERE tenant_id=? AND context_id=? AND id=? AND status='running'`,
		tenant, id, receipt.RunID).Scan(&raw); err != nil {
		return err
	}
	var in DreamInput
	var output dreamAppliedResult
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return err
	}
	if err := json.Unmarshal(receipt.Result, &output); err != nil {
		return err
	}
	if err := persistReceiptRepresentations(ctx, tx, tenant, id, receipt, receipt.At); err != nil {
		return err
	}
	if _, err := persistDreamIssues(ctx, tx, tenant, in, receipt.Issues, receipt.At); err != nil {
		return err
	}
	return persistDreamCompletion(ctx, tx, tenant, in, output, state, receipt.At)
}

func persistReceiptRepresentations(ctx context.Context, tx *sql.Tx, tenant, id string, receipt CutoverDreamReceipt, now time.Time) error {
	for _, rep := range receipt.Representations {
		if rep.Kind == "" || rep.Title == "" {
			// Older receipts predate this side effect; their result still belongs
			// to the run but there is no validated page to materialize.
			continue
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
			"rep-"+newID(), rep.Kind, rep.Title, rep.Content, rep.SourceJSON, rep.LinksJSON,
			dreamTime(now), dreamTime(now), rep.Trigger, rep.FailureMode, rep.Method, rep.Counter, tenant, id); err != nil {
			return err
		}
	}
	return nil
}

func restoreDreamReceipts(ctx context.Context, tx *sql.Tx, tenant, id string, receipts []CutoverDreamReceipt) error {
	for _, receipt := range receipts {
		if receipt.Reverts != "" || receipt.Resolution != nil {
			if err := restoreDreamSideEffect(ctx, tx, tenant, id, receipt); err != nil {
				return err
			}
			continue
		}
		var status string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM wc_memory_runs WHERE tenant_id=? AND context_id=? AND id=?`,
			tenant, id, receipt.RunID).Scan(&status); err != nil {
			return err
		}
		switch status {
		case "completed", "reverted":
			continue
		case "running":
			state, err := scanMemoryState(tx.QueryRowContext(ctx, `SELECT `+memoryStateColumns+` FROM wc_memory_state WHERE tenant_id=? AND context_id=?`, tenant, id))
			if err != nil {
				return err
			}
			if err := applyDreamReceipt(ctx, tx, tenant, id, state, receipt); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: committed Dream receipt matches state %q", ErrConflict, status)
		}
	}
	return nil
}

func restoreDreamSideEffect(ctx context.Context, tx *sql.Tx, tenant, id string, receipt CutoverDreamReceipt) error {
	if receipt.Reverts != "" {
		return restoreDreamReversion(ctx, tx, tenant, id, receipt.Reverts)
	}
	if receipt.Resolution != nil {
		return persistHumanResolution(ctx, tx, tenant, id, *receipt.Resolution)
	}
	return nil
}

func restoreDreamReversion(ctx context.Context, tx *sql.Tx, tenant, id, runID string) error {
	var status, inputJSON, resultJSON string
	if err := tx.QueryRowContext(ctx, `SELECT status,input_json,result_json FROM wc_memory_runs WHERE id=? AND tenant_id=? AND context_id=?`,
		runID, tenant, id).Scan(&status, &inputJSON, &resultJSON); err != nil {
		return err
	}
	if status == "reverted" {
		return nil
	}
	if status != "completed" {
		return ErrConflict
	}
	var in DreamInput
	var output dreamAppliedResult
	if err := json.Unmarshal([]byte(inputJSON), &in); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(resultJSON), &output); err != nil {
		return err
	}
	return persistDreamReversion(ctx, tx, tenant, id, runID, in.PreviousSummary, output.IssueIDs)
}

func persistDreamReversion(ctx context.Context, tx *sql.Tx, tenant, id, runID, summary string, issueIDs []string) error {
	for _, key := range issueIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE wc_memory_issues SET status='reverted' WHERE tenant_id=? AND context_id=? AND id=?`, tenant, id, key); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE wc_memory_runs SET status='reverted' WHERE id=?`, runID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE wc_memory_state SET summary=?,status='reverted' WHERE tenant_id=? AND context_id=?`, summary, tenant, id)
	return err
}

func planDreamReversion(output dreamAppliedResult, load func(string) (Fact, error)) ([]Fact, error) {
	var changes []Fact
	for _, m := range output.Mutations {
		f, err := load(m.Before.ID)
		if err != nil {
			return nil, err
		}
		if f.Version != m.AfterVersion || f.Status != m.AfterStatus {
			return nil, ErrConflict
		}
		f.Status, f.Version = m.Before.Status, f.Version+1
		changes = append(changes, f)
	}
	for _, id := range output.GeneratedFactIDs {
		f, err := load(id)
		if err != nil {
			return nil, err
		}
		if f.Version != 1 || f.Status != "candidate" {
			return nil, ErrConflict
		}
		f.Status, f.Version = "rejected", 2
		changes = append(changes, f)
	}
	return changes, nil
}

func revertDreamAtCutover(ctx context.Context, cutover *dreamCutover, runID string, output dreamAppliedResult) error {
	key := "revert:" + runID
	_, _, err := cutover.target.ApplyDream(ctx, cutover.receipt, cutover.baseline, key, func(facts map[string]Fact) ([]Fact, CutoverDreamReceipt, error) {
		changes, err := planDreamReversion(output, func(id string) (Fact, error) {
			return factFromSnapshot(facts, id)
		})
		return changes, CutoverDreamReceipt{RunID: key, Reverts: runID, At: time.Now().UTC()}, err
	})
	return err
}

func revertLegacyDreamFacts(ctx context.Context, tx *sql.Tx, tenant, id string, output dreamAppliedResult) error {
	changes, err := planDreamReversion(output, func(key string) (Fact, error) {
		return getFactTx(ctx, tx, tenant, id, key)
	})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO wc_memory_guard VALUES(?,?)`, tenant, id); err != nil {
		return err
	}
	for _, f := range changes {
		f.Version--
		if _, err := changeDreamStatus(ctx, tx, tenant, f, f.Status, "revert", ""); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM wc_memory_guard WHERE tenant_id=? AND context_id=?`, tenant, id)
	return err
}
