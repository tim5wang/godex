package workcontext

import (
	"fmt"

	"github.com/tim5wang/godex/internal/platform/textutil"
)

func dreamScopeGroups(facts []Fact) []dreamScopeGroup {
	var groups []dreamScopeGroup
	indices := map[string]int{}
	for _, fact := range facts {
		key := dreamScopeKey(fact.Scope)
		index, exists := indices[key]
		if !exists {
			index = len(groups)
			indices[key] = index
			groups = append(groups, dreamScopeGroup{ID: fmt.Sprintf("scope-%d", index+1), Scope: textutil.TruncateRunes(fact.Scope, 400)})
		}
		groups[index].SourceFactIDs = append(groups[index].SourceFactIDs, fact.ID)
	}
	return groups
}
