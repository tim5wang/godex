//go:build gmem_probe

package memorymigration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/retrieval"
)

const catalogEpisodeID = "godex-g03-catalog"

func snapshotCatalog(detail DesktopSnapshot, facts map[string]workcontext.Fact, aliases map[string][]indexedAlias, at time.Time) *retrieval.Catalog {
	var catalog retrieval.Catalog
	groups := map[string]string{}
	for id, f := range facts {
		if f.Current(at) {
			groups[id] = f.CatalogGroup()
		}
	}
	aliasNames := map[string][]string{}
	for _, list := range aliases {
		for _, alias := range list {
			aliasNames[alias.EntityID] = append(aliasNames[alias.EntityID], alias.Name)
		}
	}
	entityGroups := map[string]string{}
	for _, e := range detail.Entities {
		if e.ID == "" || e.Name == "" || e.Archived || !e.Active {
			continue
		}
		for _, proof := range e.Evidence {
			group, ok := groups[proof.FactID]
			f := facts[proof.FactID]
			if !ok || f.Version != proof.Version || f.Scope != e.Applicability ||
				f.Source != proof.Source || f.SourceRevision != proof.SourceRevision {
				continue
			}
			names := aliasNames[e.ID]
			sort.Strings(names)
			catalog.Entities = append(catalog.Entities, retrieval.CatalogEntity{
				ID: e.ID, Name: e.Name, Kind: e.Kind, Group: group, Aliases: names,
			})
			entityGroups[e.ID] = group
			break
		}
	}
	if len(catalog.Entities) == 0 {
		return nil
	}
	for _, r := range detail.EntityRelations {
		group := groups[r.FactID]
		if r.ID == "" || r.Version < 1 || r.FromID == r.ToID || r.Archived || !r.Active || r.Kind != "part_of" ||
			group == "" || facts[r.FactID].Version != r.FactVersion ||
			entityGroups[r.FromID] != group || entityGroups[r.ToID] != group {
			continue
		}
		catalog.Relations = append(catalog.Relations, retrieval.CatalogRelation{
			ID: r.ID, FromID: r.FromID, ToID: r.ToID, Kind: r.Kind, FactID: r.FactID, FactVersion: r.FactVersion,
		})
	}
	catalog.Groups = groups
	return &catalog
}

// ReadCatalog returns only the catalog validated for this partition and
// freeze point. Other as-of times have no relation projection.
func ReadCatalog(ctx context.Context, s store.Store, key string, scope store.Scope, at time.Time) (retrieval.Catalog, error) {
	var catalog retrieval.Catalog
	e, err := s.GetEpisode(ctx, catalogEpisodeID)
	if errors.Is(err, store.ErrNotFound) {
		return catalog, nil
	}
	if err != nil {
		return catalog, err
	}
	if e.Namespace != "godex:"+key || e.Scope != scope || e.Role != "catalog" || e.ContentHash != hash([]byte(e.Content)) {
		return catalog, fmt.Errorf("invalid frozen catalog for partition %s", key)
	}
	if e.At != at.Unix() {
		return catalog, nil
	}
	err = json.Unmarshal([]byte(e.Content), &catalog)
	return catalog, err
}
