package workcontext

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrMemoryCurationDenied = errors.New("work context: memory curation requires a human operator")

var errFrozenFact = fmt.Errorf("%w: fact is frozen by its owner", ErrConflict)

// HumanFactEdit applies one owner-authored revision with an audit receipt.
// A title-only edit or lock change preserves the original evidence.
type HumanFactEdit struct {
	Title     *string `json:"title,omitempty"`
	Content   *string `json:"content,omitempty"`
	Frozen    *bool   `json:"frozen,omitempty"`
	Confirm   bool    `json:"confirm,omitempty"`
	Undo      bool    `json:"undo,omitempty"`
	Use       *bool   `json:"use,omitempty"`
	IfVersion int     `json:"if_version"`
	Reason    string  `json:"reason"`
	previous  *Fact
}

func (s *Store) EditMemoryFact(ctx context.Context, scope Scope, id, factID string, edit HumanFactEdit) (Fact, error) {
	_, owner := scopeArgs(scope)
	if edit.Undo {
		if edit.Title != nil || edit.Content != nil || edit.Frozen != nil || edit.Use != nil || edit.Confirm {
			return Fact{}, ErrInvalid
		}
		records, err := s.MemoryVerificationHistory(ctx, scope, id, "", "")
		if err != nil {
			return Fact{}, err
		}
		for _, record := range records {
			if record.ActorID != owner {
				continue
			}
			for _, entry := range record.Entries {
				for _, change := range entry.Changes {
					if change.After.ID == factID && change.After.Version == edit.IfVersion {
						edit.previous = change.Before
					}
				}
			}
		}
		if edit.previous == nil {
			return Fact{}, ErrConflict
		}
	}
	record, err := s.applyMemoryVerification(ctx, scope, id, MemoryVerificationRecord{ActorID: owner}, []VerificationOperation{{
		Action: "human_edit", FactID: factID, IfVersion: edit.IfVersion, Reason: edit.Reason, humanEdit: &edit,
	}})
	if err != nil {
		return Fact{}, err
	}
	return record.Entries[0].Changes[0].After, nil
}

func planHumanFactEdit(load func(string) (Fact, error), auditID string, op VerificationOperation, now time.Time) ([]VerificationChange, error) {
	edit := op.humanEdit
	if edit == nil {
		return nil, ErrInvalid
	}
	f, err := load(op.FactID)
	if err != nil {
		return nil, err
	}
	if op.IfVersion <= 0 || op.IfVersion != f.Version {
		return nil, ErrConflict
	}
	if edit.Confirm && edit.Use != nil && !*edit.Use {
		return nil, ErrInvalid
	}
	if edit.previous != nil {
		next := *edit.previous
		next.MemoryCandidateID = f.MemoryCandidateID
		return []VerificationChange{verifiedChange(f, next)}, nil
	}
	next := f
	if edit.Title != nil {
		next.Title = strings.TrimSpace(*edit.Title)
		if next.Title == "" || len([]rune(next.Title)) > 200 {
			return nil, fmt.Errorf("%w: bounded title required", ErrInvalid)
		}
	}
	if edit.Content != nil {
		next.Content = strings.TrimSpace(*edit.Content)
		if next.Content == "" || len([]rune(next.Content)) > 8000 {
			return nil, fmt.Errorf("%w: bounded content required", ErrInvalid)
		}
		if next.Content != f.Content {
			next.Status = "observed"
			next.Provenance = provenanceHumanReport
			next.Source = "verification://" + auditID + "/" + f.ID
			next.SourceExcerpt = op.Reason
			next.SourceRevision = ""
			next.ObservedAt = dreamTime(now)
			next.VerifiedAt = ""
		}
	}
	if edit.Frozen != nil {
		next.Frozen = *edit.Frozen
	}
	if edit.Use != nil {
		if *edit.Use {
			if next.Status == "archived" {
				next.Status = "observed"
			}
		} else {
			next.Status = "archived"
			next.Frozen = true
		}
	}
	if edit.Confirm {
		if retiredDreamFact(f) {
			return nil, ErrConflict
		}
		if err = requireVerificationPredecessor(load, f, nil); err != nil {
			return nil, err
		}
		next.Provenance = provenanceHumanReport
		next.Source = "verification://" + auditID + "/" + f.ID
		next.SourceExcerpt = op.Reason
		next.SourceRevision = ""
		next.ObservedAt = dreamTime(now)
		locked := next.Frozen
		next.Frozen = false
		next, err = reviewedFact(next, FactReview{}, "confirmed", dreamTime(now))
		if err != nil {
			return nil, err
		}
		next.Frozen = locked
	}
	if next == f {
		return nil, fmt.Errorf("%w: no changes to save", ErrInvalid)
	}
	return []VerificationChange{verifiedChange(f, next)}, nil
}
