package memorytarget

import (
	"context"
	"strings"

	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

const cutoverDreams = "godex-g05-dreams"

func (t Authority) ReadDreamReceipts(ctx context.Context, tx store.Store) ([]workcontext.CutoverDreamReceipt, error) {
	var receipts []workcontext.CutoverDreamReceipt
	_, err := t.ReadEpisode(ctx, tx, cutoverDreams, &receipts)
	return receipts, err
}

func (t Authority) DreamFeed(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact, offset int) (workcontext.CutoverDreamFeed, error) {
	var feed workcontext.CutoverDreamFeed
	err := t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			journal, facts, _, err := t.ReplayJournal(ctx, tx, c, baseline)
			if err != nil {
				return err
			}
			feed.Facts, feed.Offset = sortedCutoverFacts(facts), len(journal)
			receipts, err := t.ReadDreamReceipts(ctx, tx)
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

func (t Authority) pendingDreamChanges(ctx context.Context, tx store.Store, journal []string, offset int) ([]string, error) {
	if offset < 0 || offset > len(journal) {
		return nil, &CoordinationIssue{Reason: "Dream cursor exceeds the fact journal"}
	}
	var ids []string
	for _, key := range journal[offset:] {
		var entry Receipt
		ok, err := t.ReadEpisode(ctx, tx, key, &entry)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &CoordinationIssue{Reason: "missing Dream source change"}
		}
		if !strings.HasPrefix(entry.BatchID, "dream:") {
			ids = append(ids, entry.Fact.ID)
		}
	}
	return ids, nil
}

func (t Authority) ApplyDream(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact,
	runID string, derive workcontext.CutoverDreamChanges) (result workcontext.CutoverDreamReceipt, found bool, err error) {
	err = t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			receipts, err := t.ReadDreamReceipts(ctx, tx)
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
			journal, facts, targets, err := t.ReplayJournal(ctx, tx, c, baseline)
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
			if _, err := t.WriteFactBatch(ctx, ports, tx, journal, facts, targets, changes, prefix+runID, receipt.At); err != nil {
				return err
			}
			result, found = receipt, true
			return t.WriteEpisode(ctx, tx, cutoverDreams, append(receipts, receipt), receipt.At)
		})
	})
	return result, found, err
}
