//go:build gmem_probe

package memorymigration

import (
	"context"
	"maps"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

const cutoverCapture = "godex-g05-capture"

type captureState struct {
	Keys        map[string]string                       `json:"observation_keys"`
	Extractions map[string]workcontext.ExtractionResult `json:"extractions"`
}

func (t cutoverTrial) readCaptureState(ctx context.Context, tx store.Store) (captureState, error) {
	state := captureState{Keys: map[string]string{}, Extractions: map[string]workcontext.ExtractionResult{}}
	_, err := t.readJournalEpisode(ctx, tx, cutoverCapture, &state)
	if err == nil && (state.Keys == nil || state.Extractions == nil) {
		err = &coordinationIssue{Reason: "invalid capture checkpoint"}
	}
	return state, err
}

func (t cutoverTrial) Capture(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact,
	jobID string, derive workcontext.CaptureChanges) (result workcontext.ExtractionResult, found bool, err error) {
	err = t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			state, err := t.readCaptureState(ctx, tx)
			if err != nil {
				return err
			}
			if result, found = state.Extractions[jobID]; found || derive == nil {
				return nil
			}
			journal, facts, targets, err := t.replayJournal(ctx, tx, c, baseline)
			if err != nil {
				return err
			}
			at := time.Now().UTC()
			changes, keys, planned, err := derive(facts, state.Keys, at)
			if err != nil {
				return err
			}
			batchID := jobID
			if batchID == "" {
				batchID = uuid.NewString()
			}
			if _, err := t.writeFactBatch(ctx, ports, tx, journal, facts, targets, changes, batchID, at); err != nil {
				return err
			}
			maps.Copy(state.Keys, keys)
			if jobID != "" {
				state.Extractions[jobID] = planned
			}
			result, found = planned, true
			if len(keys) == 0 && jobID == "" {
				return nil
			}
			return t.writeJournalEpisode(ctx, tx, cutoverCapture, state, at)
		})
	})
	return result, found, err
}
