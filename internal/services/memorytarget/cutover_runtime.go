package memorytarget

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

func (t Authority) Facts(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact) ([]workcontext.Fact, error) {
	facts := []workcontext.Fact{}
	err := t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			_, projected, _, err := t.ReplayJournal(ctx, tx, c, baseline)
			if err != nil {
				return err
			}
			facts = sortedCutoverFacts(projected)
			return nil
		})
	})
	return facts, err
}

func sortedCutoverFacts(projected map[string]workcontext.Fact) []workcontext.Fact {
	facts := make([]workcontext.Fact, 0, len(projected))
	for _, fact := range projected {
		facts = append(facts, fact)
	}
	slices.SortFunc(facts, func(a, b workcontext.Fact) int {
		if a.CreatedAt != b.CreatedAt {
			return strings.Compare(b.CreatedAt, a.CreatedAt)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return facts
}

func (t Authority) Change(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact,
	derive func(map[string]workcontext.Fact) ([]workcontext.Fact, error)) ([]workcontext.Fact, error) {
	var result []workcontext.Fact
	err := t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			journal, facts, targets, err := t.ReplayJournal(ctx, tx, c, baseline)
			if err != nil {
				return err
			}
			changes, err := derive(facts)
			if err != nil || len(changes) == 0 {
				return err
			}
			result, err = t.WriteFactBatch(ctx, ports, tx, journal, facts, targets, changes, uuid.NewString(), time.Now().UTC())
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (t Authority) WriteFactBatch(ctx context.Context, ports store.Ports, tx store.Store, journal []string,
	facts map[string]workcontext.Fact, targets map[string]Target, changes []workcontext.Fact, batchID string, at time.Time) ([]workcontext.Fact, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	result := make([]workcontext.Fact, 0, len(changes))
	for _, after := range changes {
		if after.ID == "" {
			return nil, workcontext.ErrInvalid
		}
		input := Change{ID: uuid.New(), IfVersion: after.Version - 1, After: after}
		data, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		receipt, err := t.ApplyFactChange(ctx, ports, tx, targets, facts[after.ID], input, digest(data), batchID, at)
		if err != nil {
			return nil, err
		}
		result = append(result, receipt.Fact)
		facts[after.ID] = receipt.Fact
		id := "godex-g04-change:" + input.ID.String()
		if receipt.Projection != 0 {
			targets[after.ID] = t.ProjectionFromReceipt(id, receipt)
		}
		journal = append(journal, id)
	}
	return result, t.WriteEpisode(ctx, tx, cutoverJournal, journal, at)
}
