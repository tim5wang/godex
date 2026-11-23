//go:build gmem_probe

package memorymigration

import (
	"context"
	"strings"

	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

const cutoverDreams = "godex-g05-dreams"

func (t cutoverTrial) readDreamReceipts(ctx context.Context, tx store.Store) ([]workcontext.CutoverDreamReceipt, error) {
	var receipts []workcontext.CutoverDreamReceipt
	_, err := t.readJournalEpisode(ctx, tx, cutoverDreams, &receipts)
	return receipts, err
}

func (t cutoverTrial) DreamFeed(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact, offset int) (workcontext.CutoverDreamFeed, error) {
	var feed workcontext.CutoverDreamFeed
	err := t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			journal, facts, _, err := t.replayJournal(ctx, tx, c, baseline)
			if err != nil {
				return err
			}
			feed.Facts, feed.Offset = sortedCutoverFacts(facts), len(journal)
			receipts, err := t.readDreamReceipts(ctx, tx)
			if err != nil {
				return err
			}
			if len(receipts) > 0 {
				feed.LastReceipt = &receipts[len(receipts)-1]
			}
			feed.ChangedIDs, err = t.pendingDreamChanges(ctx, tx, journal, offset)
			return err
		})
	})
	return feed, err
}

func (t cutoverTrial) pendingDreamChanges(ctx context.Context, tx store.Store, journal []string, offset int) ([]string, error) {
	if offset < 0 || offset > len(journal) {
		return nil, &coordinationIssue{Reason: "Dream cursor exceeds the fact journal"}
	}
	var ids []string
	for _, key := range journal[offset:] {
		var entry factChangeReceipt
		ok, err := t.readJournalEpisode(ctx, tx, key, &entry)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &coordinationIssue{Reason: "missing Dream source change"}
		}
		if !strings.HasPrefix(entry.BatchID, "dream:") {
			ids = append(ids, entry.Fact.ID)
		}
	}
	return ids, nil
}

func (t cutoverTrial) ApplyDream(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact,
	runID string, derive workcontext.CutoverDreamChanges) (result workcontext.CutoverDreamReceipt, found bool, err error) {
	err = t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			receipts, err := t.readDreamReceipts(ctx, tx)
			if err != nil {
				return err
			}
			for _, receipt := range receipts {
				if receipt.RunID == runID {
					result, found = receipt, true
					return nil
				}
			}
			if derive == nil {
				return nil
			}
			journal, facts, targets, err := t.replayJournal(ctx, tx, c, baseline)
			if err != nil {
				return err
			}
			changes, receipt, err := derive(facts)
			if err != nil {
				return err
			}
			if receipt.RunID != runID || receipt.At.IsZero() {
				return workcontext.ErrInvalid
			}
			prefix := "dream:"
			if receipt.Resolution != nil {
				prefix = "issue:"
			}
			if _, err := t.writeFactBatch(ctx, ports, tx, journal, facts, targets, changes, prefix+runID, receipt.At); err != nil {
				return err
			}
			result, found = receipt, true
			return t.writeJournalEpisode(ctx, tx, cutoverDreams, append(receipts, receipt), receipt.At)
		})
	})
	return result, found, err
}
