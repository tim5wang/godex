//go:build gmem_probe

package memorymigration

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

type auditedFactChange struct {
	ChangeID string `json:"change_id"`
	factChangeReceipt
}

type cutoverAudit struct {
	workcontext.FactCutover
	Changes        []auditedFactChange                     `json:"changes"`
	Extractions    map[string]workcontext.ExtractionResult `json:"extractions,omitempty"`
	Verifications  []workcontext.MemoryVerificationRecord  `json:"verifications,omitempty"`
	Dreams         []workcontext.CutoverDreamReceipt       `json:"dreams,omitempty"`
	CandidateLinks []workcontext.FactCandidateLink         `json:"candidate_links,omitempty"`
}

func (t cutoverTrial) audit(ctx context.Context, out io.Writer) error {
	c, err := t.store.FactCutover(ctx, t.scope, t.desktop, t.operation)
	if err != nil {
		return err
	}
	var report cutoverAudit
	switch {
	case c.Phase == workcontext.FactCutoverGmem:
		err = t.store.UseFactCutover(ctx, t.scope, t.desktop, t.operation, func(c workcontext.FactCutover, baseline []workcontext.Fact) error {
			report, err = t.readAudit(ctx, c, baseline)
			return err
		})
	case c.Phase == workcontext.FactCutoverLegacy && c.MappingHash != "":
		// Rollback closes this journal to writers. The retained backup supplies
		// the original watermark even after normal SQLite writes resume.
		var baseline []workcontext.Fact
		baseline, err = t.auditBaseline(c)
		if err == nil {
			report, err = t.readAudit(ctx, c, baseline)
		}
	default:
		return workcontext.ErrConflict
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}

func (t cutoverTrial) auditBaseline(c workcontext.FactCutover) ([]workcontext.Fact, error) {
	source := filepath.Join(t.directory, "source")
	if err := checkPrivateDir(source); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(source)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	raw, err := root.ReadFile("facts.json")
	if err != nil {
		return nil, err
	}
	var snapshot DesktopSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return nil, err
	}
	data, err := json.Marshal(snapshot.Facts)
	if err != nil {
		return nil, err
	}
	if snapshot.Context.ID != t.desktop || hash(data) != c.SourceHash {
		return nil, workcontext.ErrConflict
	}
	return snapshot.Facts, nil
}

func (t cutoverTrial) readAudit(ctx context.Context, c workcontext.FactCutover, baseline []workcontext.Fact) (cutoverAudit, error) {
	report := cutoverAudit{FactCutover: c, Changes: []auditedFactChange{}}
	err := t.useTarget(ctx, c, func(ports store.Ports) error {
		return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
			journal, _, _, err := t.replayJournal(ctx, tx, c, baseline)
			if err != nil {
				return err
			}
			for _, id := range journal {
				entry := auditedFactChange{ChangeID: id}
				ok, err := t.readJournalEpisode(ctx, tx, id, &entry.factChangeReceipt)
				if err != nil {
					return err
				}
				if !ok {
					return workcontext.ErrConflict
				}
				report.Changes = append(report.Changes, entry)
			}
			state, err := t.readCaptureState(ctx, tx)
			if err != nil {
				return err
			}
			report.Extractions = state.Extractions
			report.Verifications, err = t.readVerifications(ctx, tx)
			if err != nil {
				return err
			}
			report.Dreams, err = t.readDreamReceipts(ctx, tx)
			if err != nil {
				return err
			}
			report.CandidateLinks, err = t.readCandidateLinks(ctx, tx)
			return err
		})
	})
	return report, err
}
