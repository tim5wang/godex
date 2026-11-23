//go:build gmem_probe

package memorymigration

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

// OpenDesktopFactTrial configures one existing cutover for normal server use.
// The source database is still the authority for the current phase.
func OpenDesktopFactTrial(path, config string) (*workcontext.Store, error) {
	var pilot struct {
		TenantID  string `json:"tenant_id"`
		OwnerID   string `json:"owner_id"`
		DesktopID string `json:"desktop_id"`
		Operation string `json:"operation_id"`
		TrialDir  string `json:"trial_dir"`
	}
	dec := json.NewDecoder(strings.NewReader(config))
	dec.DisallowUnknownFields()
	if dec.Decode(&pilot) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid gmem desktop fact trial configuration")
	}
	id, err := uuid.Parse(pilot.Operation)
	if err != nil || id == uuid.Nil || !validPartitionID(pilot.OwnerID) || !validPartitionID(pilot.DesktopID) ||
		pilot.TenantID != strings.TrimSpace(pilot.TenantID) || !filepath.IsAbs(pilot.TrialDir) {
		return nil, errors.New("gmem desktop fact trial requires an exact scope, operation UUID and absolute trial directory")
	}
	directory := filepath.Join(pilot.TrialDir, id.String())
	for _, path := range []string{pilot.TrialDir, directory} {
		if err := checkPrivateDir(path); err != nil {
			return nil, err
		}
	}
	trial := cutoverTrial{
		scope:   workcontext.Scope{TenantID: pilot.TenantID, OwnerID: pilot.OwnerID},
		desktop: pilot.DesktopID, operation: id.String(), directory: directory,
	}
	return workcontext.OpenWithFactAuthority(path, trial.scope, trial.desktop, trial.operation, trial)
}

func (t cutoverTrial) Facts(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact) ([]workcontext.Fact, error) {
	facts := []workcontext.Fact{}
	err := t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			_, projected, _, err := t.replayJournal(ctx, tx, c, baseline)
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

func (t cutoverTrial) export(ctx context.Context, out io.Writer) error {
	snapshot := DesktopSnapshot{Context: workcontext.Context{ID: t.desktop}}
	err := t.store.UseFactCutover(ctx, t.scope, t.desktop, t.operation, func(c workcontext.FactCutover, baseline []workcontext.Fact) error {
		var err error
		snapshot.Facts, err = t.Facts(ctx, c, baseline)
		return err
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(snapshot)
}

func (t cutoverTrial) Change(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact,
	derive func(map[string]workcontext.Fact) ([]workcontext.Fact, error)) ([]workcontext.Fact, error) {
	var result []workcontext.Fact
	err := t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			journal, facts, targets, err := t.replayJournal(ctx, tx, c, baseline)
			if err != nil {
				return err
			}
			changes, err := derive(facts)
			if err != nil || len(changes) == 0 {
				return err
			}
			result, err = t.writeFactBatch(ctx, ports, tx, journal, facts, targets, changes, uuid.NewString(), time.Now().UTC())
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (t cutoverTrial) writeFactBatch(ctx context.Context, ports store.Ports, tx store.Store, journal []string,
	facts map[string]workcontext.Fact, targets map[string]targetFact, changes []workcontext.Fact, batchID string, at time.Time) ([]workcontext.Fact, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	result := make([]workcontext.Fact, 0, len(changes))
	for _, after := range changes {
		if after.ID == "" {
			return nil, workcontext.ErrInvalid
		}
		input := factChange{ID: uuid.New(), IfVersion: after.Version - 1, After: after}
		data, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		receipt, err := t.applyFactChange(ctx, ports, tx, targets, facts[after.ID], input, hash(data), batchID, at)
		if err != nil {
			return nil, err
		}
		result = append(result, receipt.Fact)
		facts[after.ID] = receipt.Fact
		id := "godex-g04-change:" + input.ID.String()
		if receipt.Projection != 0 {
			targets[after.ID] = t.projectionFromReceipt(id, receipt)
		}
		journal = append(journal, id)
	}
	return result, t.writeJournalEpisode(ctx, tx, cutoverJournal, journal, at)
}
