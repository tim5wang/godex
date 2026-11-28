package workcontextmemory

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

// Issues exposes only open conflict groups whose source facts still match the
// versions recorded when Dream detected them.
func (s Store) Issues(ctx context.Context, scope workcontext.Scope, contextID string) ([]workcontext.MemoryIssue, error) {
	facts, err := s.work.Facts(ctx, scope, contextID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]workcontext.Fact, len(facts))
	for _, fact := range facts {
		byID[fact.ID] = fact
	}
	return s.issues(ctx, scope, contextID, func(id string) (workcontext.Fact, error) {
		fact, ok := byID[id]
		if !ok {
			return workcontext.Fact{}, workcontext.ErrNotFound
		}
		return fact, nil
	})
}

func (s Store) issues(ctx context.Context, scope workcontext.Scope, contextID string, load func(string) (workcontext.Fact, error)) ([]workcontext.MemoryIssue, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT id,evidence_json,created_at FROM wc_memory_issues
		WHERE tenant_id=? AND context_id=? AND status='open' ORDER BY created_at,id`, scope.TenantID, contextID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type evidence struct {
		Before   []workcontext.Fact `json:"before"`
		Versions map[string]int     `json:"versions"`
	}
	type savedIssue struct {
		id, raw, created string
	}
	var saved []savedIssue
	for rows.Next() {
		var item savedIssue
		if err := rows.Scan(&item.id, &item.raw, &item.created); err != nil {
			return nil, err
		}
		saved = append(saved, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var issues []workcontext.MemoryIssue
	for _, item := range saved {
		var proof evidence
		if err := json.Unmarshal([]byte(item.raw), &proof); err != nil {
			return nil, err
		}
		issue := workcontext.MemoryIssue{ID: item.id, CreatedAt: item.created, IssueIDs: []string{item.id}, Before: map[string]workcontext.Fact{}}
		valid := true
		for _, before := range proof.Before {
			fact, err := load(before.ID)
			if err != nil || fact.Version != proof.Versions[before.ID] || retired(fact) {
				valid = false
				break
			}
			issue.Facts = append(issue.Facts, fact)
			issue.Before[before.ID] = before
		}
		if valid && len(issue.Facts) >= 2 {
			issues = append(issues, issue)
		}
	}
	return coalesceIssues(issues), nil
}

func retired(fact workcontext.Fact) bool {
	return fact.Status == "archived" || fact.Status == "superseded" || fact.Status == "rejected"
}

func coalesceIssues(groups []workcontext.MemoryIssue) []workcontext.MemoryIssue {
	for i := 0; i < len(groups); i++ {
		for j := i + 1; j < len(groups); {
			overlap := false
			for _, fact := range groups[j].Facts {
				if _, ok := groups[i].Before[fact.ID]; ok {
					overlap = true
					break
				}
			}
			if !overlap {
				j++
				continue
			}
			for _, fact := range groups[j].Facts {
				if _, ok := groups[i].Before[fact.ID]; !ok {
					groups[i].Facts = append(groups[i].Facts, fact)
					groups[i].Before[fact.ID] = groups[j].Before[fact.ID]
				}
			}
			groups[i].IssueIDs = append(groups[i].IssueIDs, groups[j].IssueIDs...)
			groups = slicesDelete(groups, j)
			j = i + 1
		}
		sort.Slice(groups[i].Facts, func(a, b int) bool { return groups[i].Facts[a].ID < groups[i].Facts[b].ID })
	}
	return groups
}

func slicesDelete(items []workcontext.MemoryIssue, at int) []workcontext.MemoryIssue {
	return append(items[:at], items[at+1:]...)
}
