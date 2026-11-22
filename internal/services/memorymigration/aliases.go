//go:build gmem_probe

package memorymigration

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/retrieval"
)

type indexedAlias struct {
	Name          string `json:"name"`
	EntityID      string `json:"entity_id"`
	EntityVersion int    `json:"entity_version"`
}

func currentAliases(entities []workcontext.MemoryEntity, facts map[string]workcontext.Fact, at time.Time) map[string][]indexedAlias {
	// A name shared by more than one identity in a desktop cannot act as an
	// unqualified alias. Include canonical names in the collision check.
	owners := map[string]string{}
	ambiguous := map[string]bool{}
	claim := func(name, entity string) {
		key := retrieval.EntityNameKey(name)
		if prior, ok := owners[key]; ok && prior != entity {
			ambiguous[key] = true
		}
		owners[key] = entity
	}
	aliases := map[string][]indexedAlias{}
	for _, entity := range entities {
		if entity.Archived || !entity.Active || entity.ID == "" {
			continue
		}
		claim(entity.Name, entity.ID)
		proof := facts[entity.ProofFactID]
		if !entity.AliasesActive || entity.Version < 1 || !proof.Current(at) ||
			proof.Version != entity.ProofVersion || proof.Scope != entity.Applicability {
			continue
		}
		seen := make(map[string]bool)
		for _, alias := range entity.Aliases {
			name := strings.TrimSpace(alias)
			key := retrieval.EntityNameKey(name)
			if key == "" || utf8.RuneCountInString(name) > 180 || strings.ContainsAny(name, "\x00\n\r") || seen[key] {
				continue
			}
			seen[key] = true
			claim(name, entity.ID)
			aliases[proof.ID] = append(aliases[proof.ID], indexedAlias{
				Name: name, EntityID: entity.ID, EntityVersion: entity.Version,
			})
		}
	}
	for id, names := range aliases {
		names = slices.DeleteFunc(names, func(alias indexedAlias) bool {
			return ambiguous[retrieval.EntityNameKey(alias.Name)]
		})
		slices.SortFunc(names, func(a, b indexedAlias) int {
			if a.Name == b.Name {
				return strings.Compare(a.EntityID, b.EntityID)
			}
			return strings.Compare(a.Name, b.Name)
		})
		aliases[id] = names
	}
	return aliases
}
