package workcontextmemory

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/retrieval"
)

type ConceptVariant struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Applicability string `json:"applicability"`
	Active        bool   `json:"active"`
}

type Concept struct {
	Name            string                       `json:"name"`
	Variants        []ConceptVariant             `json:"variants"`
	Evidence        []workcontext.EntityEvidence `json:"evidence"`
	RecentFactCount int                          `json:"recent_fact_count,omitempty"`
}

type ConceptPage struct {
	Items      []Concept `json:"items"`
	Total      int       `json:"total"`
	NextCursor int       `json:"next_cursor"`
}

type Neighborhood struct {
	Focus     workcontext.MemoryEntity     `json:"focus"`
	Neighbors []workcontext.MemoryEntity   `json:"neighbors"`
	Relations []workcontext.EntityRelation `json:"relations"`
}

type EntityPage struct {
	Items      []workcontext.MemoryEntity `json:"items"`
	Total      int                        `json:"total"`
	NextCursor int                        `json:"next_cursor"`
}

type memoryGraphSnapshot struct {
	entities  []workcontext.MemoryEntity
	relations []workcontext.EntityRelation
	facts     map[string]workcontext.Fact
}

func (s Store) snapshot(ctx context.Context, scope workcontext.Scope, id string) (memoryGraphSnapshot, error) {
	var out memoryGraphSnapshot
	facts, err := s.work.Facts(ctx, scope, id)
	if err != nil {
		return out, err
	}
	out.entities, out.facts, err = s.work.MemoryEntityDirectory(ctx, scope, id, facts)
	if err != nil {
		return out, err
	}
	out.relations, err = s.work.ListEntityRelations(ctx, scope, id)
	return out, err
}

func (s Store) Entities(ctx context.Context, scope workcontext.Scope, id, query string, cursor, limit int) (EntityPage, error) {
	page := EntityPage{Items: []workcontext.MemoryEntity{}, NextCursor: -1}
	if cursor < 0 {
		return page, workcontext.ErrInvalid
	}
	if limit <= 0 {
		limit = 30
	}
	snapshot, err := s.snapshot(ctx, scope, id)
	if err != nil {
		return page, err
	}
	q := retrieval.EntityNameKey(query)
	filtered := []workcontext.MemoryEntity{}
	for _, entity := range snapshot.entities {
		if memoryEntityMatches(entity, q) {
			filtered = append(filtered, entity)
		}
	}
	page.Total = len(filtered)
	if cursor > page.Total {
		return page, workcontext.ErrInvalid
	}
	end := min(cursor+min(limit, 100), page.Total)
	page.Items = filtered[cursor:end]
	if end < page.Total {
		page.NextCursor = end
	}
	return page, nil
}

func (s Store) Concepts(ctx context.Context, scope workcontext.Scope, id, query string, cursor, limit int, recent bool) (ConceptPage, error) {
	page := ConceptPage{Items: []Concept{}, NextCursor: -1}
	if cursor < 0 {
		return page, workcontext.ErrInvalid
	}
	if limit <= 0 {
		limit = 30
	}
	bounded := min(limit, 100)
	snapshot, err := s.snapshot(ctx, scope, id)
	if err != nil {
		return page, err
	}
	groups := groupConcepts(snapshot.entities, retrieval.EntityNameKey(query))
	if recent && len(groups) != 0 {
		records, err := s.VerificationHistory(ctx, scope, id, "", "")
		if err != nil {
			return page, err
		}
		now := time.Now().UTC()
		since := now.AddDate(0, 0, -30)
		recentFacts := recentlyChangedFacts(snapshot.facts, records, since, now)
		for i := range groups {
			for _, proof := range groups[i].Evidence {
				if recentFacts[proof.FactID] {
					groups[i].RecentFactCount++
				}
			}
		}
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if recent && groups[i].RecentFactCount != groups[j].RecentFactCount {
			return groups[i].RecentFactCount > groups[j].RecentFactCount
		}
		return len(groups[i].Evidence) > len(groups[j].Evidence)
	})
	page.Total = len(groups)
	if cursor > page.Total {
		return page, workcontext.ErrInvalid
	}
	end := min(cursor+bounded, page.Total)
	page.Items = groups[cursor:end]
	if end < page.Total {
		page.NextCursor = end
	}
	return page, nil
}

func (s Store) Neighborhood(ctx context.Context, scope workcontext.Scope, id, focus string) (Neighborhood, error) {
	out := Neighborhood{Neighbors: []workcontext.MemoryEntity{}, Relations: []workcontext.EntityRelation{}}
	snapshot, err := s.snapshot(ctx, scope, id)
	if err != nil {
		return out, err
	}
	byID := make(map[string]workcontext.MemoryEntity, len(snapshot.entities))
	for _, entity := range snapshot.entities {
		byID[entity.ID] = entity
	}
	var exists bool
	out.Focus, exists = byID[focus]
	if !exists {
		return out, workcontext.ErrNotFound
	}
	byFact := make(map[string]workcontext.Fact, len(snapshot.facts))
	for _, fact := range snapshot.facts {
		byFact[fact.ID] = fact
	}
	active := map[string]bool{}
	for _, entity := range snapshot.entities {
		active[entity.ID] = entity.Active
	}
	now := time.Now()
	seen := map[string]bool{}
	for _, relation := range snapshot.relations {
		fact, ok := byFact[relation.FactID]
		if !relation.Active || !ok || fact.Version != relation.FactVersion || !fact.Current(now) ||
			!active[relation.FromID] || !active[relation.ToID] ||
			(relation.FromID != focus && relation.ToID != focus) {
			continue
		}
		other := relation.FromID
		if other == focus {
			other = relation.ToID
		}
		if !seen[other] {
			out.Neighbors = append(out.Neighbors, byID[other])
			seen[other] = true
		}
		out.Relations = append(out.Relations, relation)
		if len(out.Relations) == 12 {
			break
		}
	}
	return out, nil
}

func recentlyChangedFacts(facts map[string]workcontext.Fact, records []workcontext.MemoryVerificationRecord, since, now time.Time) map[string]bool {
	recent := make(map[string]bool)
	inWindow := func(stamp string) bool {
		at, err := time.Parse(time.RFC3339Nano, stamp)
		return err == nil && !at.Before(since) && !at.After(now)
	}
	for id, fact := range facts {
		if inWindow(fact.CreatedAt) {
			recent[id] = true
		}
	}
	for _, record := range records {
		if !inWindow(record.CreatedAt) {
			continue
		}
		for _, entry := range record.Entries {
			for _, change := range entry.Changes {
				if change.Before != nil && change.After.Content != change.Before.Content &&
					change.After.Version <= facts[change.After.ID].Version {
					recent[change.After.ID] = true
				}
			}
		}
	}
	return recent
}

func groupConcepts(entities []workcontext.MemoryEntity, query string) []Concept {
	matches := map[string]bool{}
	for _, entity := range entities {
		if memoryEntityMatches(entity, query) {
			matches[entity.Name] = true
		}
	}
	groups := []Concept{}
	positions := map[string]int{}
	seenProof := map[[2]string]bool{}
	for _, entity := range entities {
		if !matches[entity.Name] {
			continue
		}
		index, exists := positions[entity.Name]
		if !exists {
			index = len(groups)
			positions[entity.Name] = index
			groups = append(groups, Concept{Name: entity.Name, Evidence: []workcontext.EntityEvidence{}})
		}
		group := &groups[index]
		group.Variants = append(group.Variants, ConceptVariant{ID: entity.ID, Kind: entity.Kind, Applicability: entity.Applicability, Active: entity.Active})
		for _, proof := range entity.Evidence {
			key := [2]string{entity.Name, proof.FactID}
			if !proof.Current || seenProof[key] {
				continue
			}
			seenProof[key] = true
			group.Evidence = append(group.Evidence, proof)
		}
	}
	return groups
}

func memoryEntityMatches(entity workcontext.MemoryEntity, query string) bool {
	return query == "" || strings.Contains(retrieval.EntityNameKey(entity.Name+" "+strings.Join(entity.Aliases, " ")), query)
}
