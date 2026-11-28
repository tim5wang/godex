package workcontext

import (
	"context"
	"database/sql"
	"sort"
)

func loadDreamInput(ctx context.Context, tx *sql.Tx, tenant, owner, id string, in *DreamInput) error {
	var err error
	in.Facts, err = dreamFacts(ctx, tx, tenant, id, in.Changes)
	if err != nil {
		return err
	}
	in.Records, err = dreamRecords(ctx, tx, tenant, owner, id, in.Changes)
	return err
}

func boundDreamInput(ctx context.Context, tx *sql.Tx, tenant, owner, id string, in *DreamInput) error {
	return boundDreamInputWith(in, func() error { return loadDreamInput(ctx, tx, tenant, owner, id, in) },
		func(changed []Fact) ([]Fact, error) { return dreamRelatedFacts(ctx, tx, tenant, id, changed) })
}

func boundDreamInputWith(in *DreamInput, load func() error, related func([]Fact) ([]Fact, error)) error {
	if err := load(); err != nil {
		return err
	}
	for len(in.ModelInput()) > dreamInputBytes && len(in.Changes) > 1 {
		in.Changes = in.Changes[:len(in.Changes)-1]
		in.ThroughSeq = in.Changes[len(in.Changes)-1].Seq
		if err := load(); err != nil {
			return err
		}
	}
	all, err := related(in.Facts)
	if err != nil {
		return err
	}
	for _, fact := range all[len(in.Facts):] {
		in.Facts = append(in.Facts, fact)
		if len(in.ModelInput()) > dreamInputBytes {
			in.Facts = in.Facts[:len(in.Facts)-1]
		}
	}
	return nil
}

// dreamMergeSets unions overlapping proposals before any member is retired.
func dreamMergeSets(facts map[string]Fact, ids []string, proposals [][]string, conflicting map[string]bool) [][]string {
	parent := map[string]string{}
	for _, id := range ids {
		parent[id] = id
	}
	find := func(id string) string {
		for parent[id] != id {
			id = parent[id]
		}
		return id
	}
	join := func(a, b string, semantic bool) {
		if conflicting[a] || conflicting[b] || !canMergeDreamFacts(facts[a], facts[b], semantic) {
			return
		}
		if ra, rb := find(a), find(b); ra != rb {
			parent[rb] = ra
		}
	}
	for _, group := range proposals {
		for i, a := range group {
			for _, b := range group[i+1:] {
				join(a, b, true)
			}
		}
	}
	for i, a := range ids {
		for _, b := range ids[i+1:] {
			join(a, b, false)
		}
	}
	grouped := map[string][]string{}
	for _, id := range ids {
		root := find(id)
		grouped[root] = append(grouped[root], id)
	}
	var groups [][]string
	for _, members := range grouped {
		if len(members) < 2 {
			continue
		}
		sort.Slice(members, func(i, j int) bool {
			a, b := facts[members[i]], facts[members[j]]
			if (a.Status == "confirmed") != (b.Status == "confirmed") {
				return a.Status == "confirmed"
			}
			return members[i] < members[j]
		})
		groups = append(groups, members)
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i][0] < groups[j][0] })
	return groups
}
