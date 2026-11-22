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
			for _, fact := range projected {
				facts = append(facts, fact)
			}
			slices.SortFunc(facts, func(a, b workcontext.Fact) int {
				if a.CreatedAt != b.CreatedAt {
					return strings.Compare(b.CreatedAt, a.CreatedAt)
				}
				return strings.Compare(a.ID, b.ID)
			})
			return nil
		})
	})
	return facts, err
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

func (t cutoverTrial) Change(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact, factID string, version int,
	derive func(workcontext.Fact) (workcontext.Fact, error)) (workcontext.Fact, error) {
	var result factChangeReceipt
	err := t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			journal, facts, targets, err := t.replayJournal(ctx, tx, c, baseline)
			if err != nil {
				return err
			}
			before := facts[factID]
			if before.ID != "" && version != before.Version {
				return workcontext.ErrConflict
			}
			after, err := derive(before)
			if err != nil {
				return err
			}
			if after.ID != factID {
				return workcontext.ErrInvalid
			}
			input := factChange{ID: uuid.New(), IfVersion: version, After: after}
			data, err := json.Marshal(input)
			if err != nil {
				return err
			}
			result, err = t.applyFactChange(ctx, ports, tx, journal, targets, before, input, hash(data))
			return err
		})
	})
	return result.Fact, err
}
