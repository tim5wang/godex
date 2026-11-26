package workcontext

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

type MemoryIssue struct {
	ID        string `json:"id"`
	Facts     []Fact `json:"facts"`
	CreatedAt string `json:"created_at"`
	issueIDs  []string
	before    map[string]Fact
}

type memoryIssueEvidence struct {
	Before   []Fact         `json:"before"`
	Versions map[string]int `json:"versions"`
}

type CutoverDreamIssue struct {
	ID       string          `json:"id"`
	Evidence json.RawMessage `json:"evidence"`
}

func planDreamIssues(groups [][]string, facts map[string]Fact, change func(string, string, string, string)) []CutoverDreamIssue {
	var issues []CutoverDreamIssue
	for _, group := range groups {
		ids := map[string]bool{}
		valid := true
		var scope string
		for _, id := range group {
			f := facts[id]
			if retiredDreamFact(f) || f.ID == "" || strings.TrimSpace(f.Scope) == "" {
				valid = false
				break
			}
			key := dreamScopeKey(f.Scope)
			if scope != "" && scope != key {
				valid = false
				break
			}
			scope = key
			ids[id] = true
		}
		if !valid || len(ids) < 2 {
			continue
		}
		evidence := memoryIssueEvidence{Versions: map[string]int{}}
		for _, id := range group {
			if !ids[id] {
				continue
			}
			delete(ids, id)
			f := facts[id]
			evidence.Before = append(evidence.Before, f)
			if !f.Frozen && (f.Status == "confirmed" || f.Status == "candidate" || f.Status == "observed") {
				change(id, "stale", "conflict", "")
			}
			evidence.Versions[id] = facts[id].Version
		}
		raw, _ := json.Marshal(evidence)
		issues = append(issues, CutoverDreamIssue{ID: newID(), Evidence: raw})
	}
	return issues
}

func persistDreamIssues(ctx context.Context, tx *sql.Tx, tenant string, in DreamInput, issues []CutoverDreamIssue, now time.Time) ([]string, error) {
	var ids []string
	for _, issue := range issues {
		if _, err := tx.ExecContext(ctx, `INSERT INTO wc_memory_issues(id,tenant_id,context_id,run_id,evidence_json,created_at) VALUES(?,?,?,?,?,?)`,
			issue.ID, tenant, in.ContextID, in.RunID, string(issue.Evidence), dreamTime(now)); err != nil {
			return nil, err
		}
		ids = append(ids, issue.ID)
	}
	return ids, nil
}

// MemoryIssues coalesces overlapping conflicts into one decision. Evidence
// changed by a person since detection is not silently acted on by an old issue.
func (s *Store) MemoryIssues(ctx context.Context, scope Scope, id string) ([]MemoryIssue, error) {
	tenant, owner := scopeArgs(scope)
	if _, err := s.getContext(ctx, tenant, owner, id); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	lifecycle, err := readFactLifecycle(ctx, tx, tenant, owner, id)
	if err != nil {
		return nil, err
	}
	if lifecycle.Gmem() {
		target := s.authorityFor(scope, id, lifecycle.Operation)
		if target == nil {
			return nil, ErrConflict
		}
		c, baseline, err := lockedFactCutover(ctx, tx, scope, id, lifecycle.Operation)
		if err != nil {
			return nil, err
		}
		facts, err := target.Facts(ctx, c, baseline)
		if err != nil {
			return nil, err
		}
		byID := make(map[string]Fact, len(facts))
		for _, f := range facts {
			byID[f.ID] = f
		}
		return memoryIssuesWithFacts(ctx, tx, tenant, id, func(key string) (Fact, error) { return factFromSnapshot(byID, key) })
	}
	return memoryIssuesTx(ctx, tx, tenant, id)
}

func memoryIssuesTx(ctx context.Context, tx *sql.Tx, tenant, id string) ([]MemoryIssue, error) {
	return memoryIssuesWithFacts(ctx, tx, tenant, id, func(key string) (Fact, error) {
		return getFactTx(ctx, tx, tenant, id, key)
	})
}

func memoryIssuesWithFacts(ctx context.Context, tx *sql.Tx, tenant, id string, load func(string) (Fact, error)) ([]MemoryIssue, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,evidence_json,created_at FROM wc_memory_issues WHERE tenant_id=? AND context_id=? AND status='open' ORDER BY created_at,id`, tenant, id)
	if err != nil {
		return nil, err
	}
	type row struct{ id, raw, created string }
	var saved []row
	for rows.Next() {
		var r row
		if err = rows.Scan(&r.id, &r.raw, &r.created); err != nil {
			rows.Close()
			return nil, err
		}
		saved = append(saved, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	groups := []MemoryIssue{}
	for _, r := range saved {
		var e memoryIssueEvidence
		if err = json.Unmarshal([]byte(r.raw), &e); err != nil {
			return nil, err
		}
		issue := MemoryIssue{ID: r.id, CreatedAt: r.created, issueIDs: []string{r.id}, before: map[string]Fact{}}
		valid := true
		for _, before := range e.Before {
			f, e2 := load(before.ID)
			if e2 != nil || f.Version != e.Versions[before.ID] || retiredDreamFact(f) {
				valid = false
				break
			}
			issue.Facts = append(issue.Facts, f)
			issue.before[f.ID] = before
		}
		if !valid || len(issue.Facts) < 2 {
			continue
		}
		groups = append(groups, issue)
	}
	return coalesceMemoryIssues(groups), nil
}

func coalesceMemoryIssues(groups []MemoryIssue) []MemoryIssue {
	for i := 0; i < len(groups); i++ {
		for j := i + 1; j < len(groups); {
			found := false
			for _, f := range groups[j].Facts {
				if _, ok := groups[i].before[f.ID]; ok {
					found = true
					break
				}
			}
			if !found {
				j++
				continue
			}
			for _, f := range groups[j].Facts {
				old, ok := groups[i].before[f.ID]
				if !ok {
					groups[i].Facts = append(groups[i].Facts, f)
				}
				if !ok || old.Status != "confirmed" {
					groups[i].before[f.ID] = groups[j].before[f.ID]
				}
			}
			groups[i].issueIDs = append(groups[i].issueIDs, groups[j].issueIDs...)
			groups = append(groups[:j], groups[j+1:]...)
			j = i + 1
		}
		sort.Slice(groups[i].Facts, func(a, b int) bool { return groups[i].Facts[a].ID < groups[i].Facts[b].ID })
	}
	return groups
}

type ResolveMemoryIssue struct {
	KeepID   string         `json:"keep_id"`
	Versions map[string]int `json:"versions"`
}

// Resolving a group is an explicit human decision. It never confirms an
// unverified observation; the selected observation can be verified separately.
func (s *Store) ResolveMemoryIssue(ctx context.Context, scope Scope, id, issueID string, input ResolveMemoryIssue) error {
	tenant, owner := scopeArgs(scope)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = requireEditableContextTx(ctx, tx, tenant, owner, id); err != nil {
		return err
	}
	cutover, err := s.syncDreamCutover(ctx, tx, scope, id)
	if err != nil {
		return err
	}
	if cutover != nil {
		if err := resolveIssueAtCutover(ctx, tx, tenant, id, issueID, input, cutover); err != nil {
			return err
		}
		return tx.Commit()
	}
	issues, err := memoryIssuesTx(ctx, tx, tenant, id)
	if err != nil {
		return err
	}
	resolution, err := planHumanResolution(issues, issueID, input, time.Now())
	if err != nil {
		return err
	}
	for _, mutation := range resolution.Mutations {
		if _, err := changeDreamStatus(ctx, tx, tenant, mutation.Before, mutation.AfterStatus, mutation.Reason, input.KeepID); err != nil {
			return err
		}
	}
	if err := persistHumanResolution(ctx, tx, tenant, id, resolution); err != nil {
		return err
	}
	return tx.Commit()
}

type CutoverIssueResolution struct {
	IssueID   string          `json:"issue_id"`
	IssueIDs  []string        `json:"issue_ids"`
	KeepID    string          `json:"keep_id"`
	Mutations []DreamMutation `json:"mutations"`
}

func planHumanResolution(issues []MemoryIssue, issueID string, input ResolveMemoryIssue, now time.Time) (CutoverIssueResolution, error) {
	resolution := CutoverIssueResolution{IssueID: issueID, KeepID: input.KeepID}
	for _, issue := range issues {
		if issue.ID != issueID {
			continue
		}
		if _, ok := issue.before[input.KeepID]; !ok {
			return resolution, ErrInvalid
		}
		resolution.IssueIDs = issue.issueIDs
		for _, f := range issue.Facts {
			if input.Versions[f.ID] != f.Version {
				return resolution, ErrConflict
			}
			if f.Frozen {
				if f.ID != input.KeepID {
					return resolution, errFrozenFact
				}
				continue
			}
			status := "archived"
			if f.ID == input.KeepID {
				status = "observed"
				if issue.before[f.ID].Current(now) {
					status = "confirmed"
				}
			}
			resolution.Mutations = append(resolution.Mutations, DreamMutation{
				Before: f, AfterVersion: f.Version + 1, AfterStatus: status, Reason: "human_resolution", CanonicalID: input.KeepID,
			})
		}
		return resolution, nil
	}
	return resolution, ErrConflict
}

func persistHumanResolution(ctx context.Context, tx *sql.Tx, tenant, id string, resolution CutoverIssueResolution) error {
	raw, err := json.Marshal(resolution.Mutations)
	if err != nil {
		return err
	}
	for _, key := range resolution.IssueIDs {
		if err := requireOneRow(tx.ExecContext(ctx, `UPDATE wc_memory_issues SET status='resolved',resolution_json=?
			WHERE tenant_id=? AND context_id=? AND id=? AND (status='open' OR (status='resolved' AND resolution_json=?))`,
			string(raw), tenant, id, key, string(raw))); err != nil {
			return err
		}
	}
	archived := 0
	for _, mutation := range resolution.Mutations {
		if mutation.AfterStatus == "archived" {
			archived++
		}
	}
	return recordEventTx(ctx, tx, tenant, id, "fact_reviewed",
		fmt.Sprintf("解决记忆冲突：保留 %s，归档 %d 条", resolution.KeepID, archived),
		"human", "memory_issue:"+resolution.IssueID, nowRFC3339())
}

func resolveIssueAtCutover(ctx context.Context, tx *sql.Tx, tenant, id, issueID string, input ResolveMemoryIssue, cutover *dreamCutover) error {
	raw, err := json.Marshal(input)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("resolve:%s:%x", issueID, sha256.Sum256(raw))
	receipt, _, err := cutover.target.ApplyDream(ctx, cutover.receipt, cutover.baseline, key, func(facts map[string]Fact) ([]Fact, CutoverDreamReceipt, error) {
		receipt := CutoverDreamReceipt{RunID: key, At: time.Now().UTC()}
		issues, err := memoryIssuesWithFacts(ctx, tx, tenant, id, func(key string) (Fact, error) {
			return factFromSnapshot(facts, key)
		})
		if err != nil {
			return nil, receipt, err
		}
		resolution, err := planHumanResolution(issues, issueID, input, receipt.At)
		receipt.Resolution = &resolution
		return dreamMutationFacts(resolution.Mutations), receipt, err
	})
	if err != nil {
		return err
	}
	if receipt.Resolution == nil {
		return ErrConflict
	}
	return persistHumanResolution(ctx, tx, tenant, id, *receipt.Resolution)
}
