//go:build gmem_probe

package memorymigration

import (
	"context"
	"time"

	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

const cutoverVerifications = "godex-g05-verifications"

func (t cutoverTrial) readVerifications(ctx context.Context, tx store.Store) ([]workcontext.MemoryVerificationRecord, error) {
	var records []workcontext.MemoryVerificationRecord
	_, err := t.readJournalEpisode(ctx, tx, cutoverVerifications, &records)
	return records, err
}

func (t cutoverTrial) Verifications(ctx context.Context, c workcontext.FactCutover) ([]workcontext.MemoryVerificationRecord, error) {
	var records []workcontext.MemoryVerificationRecord
	err := t.useTarget(ctx, c, func(ports store.Ports) error {
		var err error
		records, err = t.readVerifications(ctx, ports.Store)
		return err
	})
	return records, err
}

func (t cutoverTrial) Verify(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact,
	derive func(map[string]workcontext.Fact, time.Time) (workcontext.MemoryVerificationRecord, error)) (workcontext.MemoryVerificationRecord, error) {
	var result workcontext.MemoryVerificationRecord
	err := t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			journal, facts, targets, err := t.replayJournal(ctx, tx, c, baseline)
			if err != nil {
				return err
			}
			records, err := t.readVerifications(ctx, tx)
			if err != nil {
				return err
			}
			at := time.Now().UTC()
			record, err := derive(facts, at)
			if err != nil {
				return err
			}
			var changes []workcontext.Fact
			for _, entry := range record.Entries {
				for _, change := range entry.Changes {
					changes = append(changes, change.After)
				}
			}
			written, err := t.writeFactBatch(ctx, ports, tx, journal, facts, targets, changes, record.ID, at)
			if err != nil {
				return err
			}
			reconcileVerificationFacts(&record, written)
			result = record
			return t.writeJournalEpisode(ctx, tx, cutoverVerifications, append(records, record), at)
		})
	})
	if err != nil {
		return workcontext.MemoryVerificationRecord{}, err
	}
	return result, nil
}

func reconcileVerificationFacts(record *workcontext.MemoryVerificationRecord, written []workcontext.Fact) {
	latest := map[string]workcontext.Fact{}
	i := 0
	for j := range record.Entries {
		for k := range record.Entries[j].Changes {
			change := &record.Entries[j].Changes[k]
			if before, ok := latest[change.After.ID]; ok {
				change.Before = &before
			}
			change.After = written[i]
			latest[change.After.ID] = written[i]
			i++
		}
	}
}
