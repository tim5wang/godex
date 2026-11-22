//go:build gmem_probe

package memorymigration

import (
	"reflect"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

func TestAliasesRequireCurrentScopedUniqueEvidence(t *testing.T) {
	at := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	facts := map[string]workcontext.Fact{
		"current": {ID: "current", Version: 3, Status: "confirmed", Scope: "desk"},
		"second":  {ID: "second", Version: 1, Status: "confirmed", Scope: "desk"},
		"expired": {ID: "expired", Version: 1, Status: "confirmed", Scope: "desk", ValidUntil: at.Format(time.RFC3339)},
		"pending": {ID: "pending", Version: 1, Status: "candidate", Scope: "desk"},
	}
	entity := func(id, proofID string, version int, names ...string) workcontext.MemoryEntity {
		return workcontext.MemoryEntity{
			ID: id, Name: id, Version: 4, Active: true, AliasesActive: true,
			Applicability: "desk", ProofFactID: proofID, ProofVersion: version, Aliases: names,
		}
	}
	entities := []workcontext.MemoryEntity{
		entity("one", "current", 3, "unique", "collision", "second_name", "Unique"),
		entity("second_name", "second", 1, "COLLISION"),
		entity("stale", "current", 2, "stale_alias"),
		entity("retired", "expired", 1, "expired_alias"),
		entity("candidate", "pending", 1, "pending_alias"),
		entity("wrong_scope", "second", 1, "scope_alias"),
	}
	entities[len(entities)-1].Applicability = "elsewhere"
	got := currentAliases(entities, facts, at)
	expect := []indexedAlias{{Name: "unique", EntityID: "one", EntityVersion: 4}}
	if !reflect.DeepEqual(got["current"], expect) {
		t.Fatalf("current aliases = %+v; want %+v", got["current"], expect)
	}
	for id, aliases := range got {
		if id != "current" && len(aliases) != 0 {
			t.Fatalf("unexpected aliases for %s: %+v", id, aliases)
		}
	}
}
