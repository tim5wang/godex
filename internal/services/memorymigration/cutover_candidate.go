//go:build gmem_probe

package memorymigration

import (
	"context"
	"slices"
	"time"

	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

const cutoverCandidateLinks = "godex-g05-candidate-links"

func (t cutoverTrial) readCandidateLinks(ctx context.Context, tx store.Store) ([]workcontext.FactCandidateLink, error) {
	var links []workcontext.FactCandidateLink
	_, err := t.readJournalEpisode(ctx, tx, cutoverCandidateLinks, &links)
	return links, err
}

func (t cutoverTrial) LinkCandidate(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact, link workcontext.FactCandidateLink) (workcontext.Fact, error) {
	var result workcontext.Fact
	err := t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			_, facts, _, err := t.replayJournal(ctx, tx, c, baseline)
			if err != nil {
				return err
			}
			f, ok := facts[link.FactID]
			if !ok {
				return workcontext.ErrNotFound
			}
			at := time.Now().UTC()
			if (link.FactVersion != 0 && link.FactVersion != f.Version) || !f.Current(at) {
				return workcontext.ErrConflict
			}
			link.FactVersion = f.Version
			links, err := t.readCandidateLinks(ctx, tx)
			if err != nil {
				return err
			}
			f.MemoryCandidateID = link.Fingerprint
			result = f
			for _, previous := range slices.Backward(links) {
				if previous.FactID == link.FactID {
					if previous == link {
						return nil
					}
					break
				}
			}
			return t.writeJournalEpisode(ctx, tx, cutoverCandidateLinks, append(links, link), at)
		})
	})
	if err != nil {
		return workcontext.Fact{}, err
	}
	return result, nil
}
