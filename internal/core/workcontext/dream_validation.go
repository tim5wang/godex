package workcontext

import (
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/platform/textutil"
)

func validateDreamEvidence(in DreamInput, result DreamResult, load func(string) (Fact, error)) (DreamResult, []DreamSkippedCandidate, error) {
	if len([]rune(result.Summary)) > 2400 || len(result.Candidates) > 4 || len(result.Duplicates) > 16 || len(result.Conflicts) > 16 {
		return result, nil, fmt.Errorf("%w: oversized Dream output", ErrInvalid)
	}
	known := map[string]Fact{}
	for _, f := range in.Facts {
		known[f.ID] = f
	}
	for _, pair := range append(append([][]string{}, result.Duplicates...), result.Conflicts...) {
		for _, id := range pair {
			f, ok := known[id]
			if !ok {
				return result, nil, fmt.Errorf("%w: Dream referenced outside evidence", ErrInvalid)
			}
			current, err := load(id)
			if err != nil {
				return result, nil, err
			}
			if current.Version != f.Version {
				return result, nil, ErrConflict
			}
		}
	}
	var accepted []DreamCandidate
	var skipped []DreamSkippedCandidate
	for _, proposal := range result.Candidates {
		reason, err := validateDreamCandidate(known, proposal, load)
		if err != nil {
			return result, nil, err
		}
		if reason != "" {
			skipped = append(skipped, DreamSkippedCandidate{DreamCandidate: proposal, Reason: reason})
			continue
		}
		accepted = append(accepted, proposal)
	}
	result.Candidates = accepted
	result.EvidenceReviews = validateDreamEvidenceReviews(in, result.EvidenceReviews, known, load)
	representations, err := validateDreamRepresentations(in, result)
	if err != nil {
		return result, nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	result.Representations = representations
	return result, skipped, nil
}

func validateDreamCandidate(known map[string]Fact, proposal DreamCandidate, load func(string) (Fact, error)) (string, error) {
	if strings.TrimSpace(proposal.Title) == "" || strings.TrimSpace(proposal.Content) == "" || len([]rune(proposal.Title)) > 200 || len([]rune(proposal.Content)) > 2000 || len(proposal.SourceFactIDs) == 0 {
		return "", fmt.Errorf("%w: invalid Dream candidate", ErrInvalid)
	}
	var scope string
	mixed, missing := false, false
	for i, id := range proposal.SourceFactIDs {
		fact, ok := known[id]
		if !ok {
			return "", fmt.Errorf("%w: unknown Dream source", ErrInvalid)
		}
		current, err := load(id)
		if err != nil {
			return "", err
		}
		if current.Version != fact.Version || current.Status == "rejected" || current.Status == "superseded" {
			return "", ErrConflict
		}
		key := dreamScopeKey(fact.Scope)
		if i == 0 {
			scope = key
		} else if scope != key {
			mixed = true
		}
		if strings.TrimSpace(fact.Scope) == "" {
			missing = true
		}
	}
	if missing {
		return "missing_applicability", nil
	}
	if mixed {
		return "mixed_applicability", nil
	}
	return "", nil
}

func dreamReviewExcerpt(f Fact) string {
	if f.Frozen || (f.Status != "observed" && f.Status != "candidate") ||
		!strings.HasPrefix(f.Source, "extraction://") ||
		len([]rune(f.Content)) > 600 || len([]rune(f.Title)) > 120 {
		return ""
	}
	return textutil.TruncateRunes(strings.TrimSpace(f.SourceExcerpt), 280)
}

func validateDreamEvidenceReviews(in DreamInput, reviews []DreamEvidenceReview, known map[string]Fact, load func(string) (Fact, error)) []DreamEvidenceReview {
	var valid []DreamEvidenceReview
	seen := map[string]bool{}
	for _, review := range reviews[:min(6, len(reviews))] {
		fact := known[review.FactID]
		excerpt := dreamReviewExcerpt(fact)
		transcript := dreamTranscriptForFact(in.Transcripts, fact)
		review.Quote = strings.TrimSpace(review.Quote)
		review.Reason = strings.TrimSpace(review.Reason)
		if (excerpt == "" && transcript == nil) || seen[review.FactID] || review.Reason == "" || len([]rune(review.Reason)) > 300 {
			continue
		}
		if review.Verdict != "supported" && review.Verdict != "insufficient" {
			continue
		}
		if (review.Verdict == "supported" && review.Quote == "") ||
			(review.Quote != "" && !strings.Contains(excerpt, review.Quote) &&
				(transcript == nil || !strings.Contains(transcript.Text, review.Quote))) {
			continue
		}
		current, err := load(review.FactID)
		if err != nil || current.Version != fact.Version {
			continue
		}
		seen[review.FactID] = true
		review.FactVersion = fact.Version
		valid = append(valid, review)
	}
	return valid
}

func dreamTranscriptForFact(evidence []DreamTranscriptEvidence, fact Fact) *DreamTranscriptEvidence {
	for i := range evidence {
		item := &evidence[i]
		if item.SessionID == fact.SourceSessionID && item.TurnID == fact.SourceTurnID &&
			item.Ref == fact.SourceTranscript && item.Digest != "" {
			return item
		}
	}
	return nil
}
