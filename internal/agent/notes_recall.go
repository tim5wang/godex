package agent

import (
	"strings"

	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/notes"
	"github.com/tim5wang/godex/internal/platform/retrieval"
)

// maxRelatedNoteRefs bounds how many note titles one turn may inject.
const maxRelatedNoteRefs = 3

// selectRelatedNotes picks the notes worth referencing for this query.
//
// Notes are matched per query term rather than by whole-sentence substring. The
// previous approach asked notes.Manager for a substring of the entire recall
// query, so a natural question such as "how do we verify a release runbook"
// never matched a note titled "Release runbook" and the feature silently did
// nothing. Eligibility is still a plain term hit because the note set is small
// and user-curated; ordering reuses the shared retrieval kernel so note order
// cannot disagree with memory order.
//
// The selection is capped by the same token budget the relevant recall layer
// uses, so notes and derived knowledge pages cannot quietly outgrow the memory
// content they accompany.
func selectRelatedNotes(manager *notes.Manager, query string, limit int) []notes.Note {
	if manager == nil {
		return nil
	}
	terms := retrieval.Terms(query)
	if len(terms) == 0 {
		return nil
	}
	if limit <= 0 {
		limit = maxRelatedNoteRefs
	}
	items, err := manager.List(notes.SearchOptions{})
	if err != nil {
		return nil
	}
	byID := make(map[string]notes.Note, len(items))
	documents := make([]retrieval.Document, 0, len(items))
	for _, item := range items {
		haystack := notesRecallText(item)
		if !noteMatchesAnyTerm(haystack, terms) {
			continue
		}
		byID[item.ID] = item
		documents = append(documents, retrieval.Document{
			ID: item.ID, Title: item.Title, Kind: "note", Group: "note", Source: "note",
			Text: haystack,
		})
	}
	if len(documents) == 0 {
		return nil
	}
	out := make([]notes.Note, 0, limit)
	seen := make(map[string]bool, len(documents))
	for _, match := range retrieval.Rank(query, documents, limit) {
		item, ok := byID[match.ID]
		if !ok || seen[match.ID] {
			continue
		}
		seen[match.ID] = true
		out = append(out, item)
		if len(out) >= limit {
			return capNoteTokens(out)
		}
	}
	// Notes the kernel declined keep their listing order instead of vanishing.
	for _, doc := range documents {
		if seen[doc.ID] {
			continue
		}
		seen[doc.ID] = true
		out = append(out, byID[doc.ID])
		if len(out) >= limit {
			break
		}
	}
	return capNoteTokens(out)
}

// capNoteTokens trims references to the relevant recall layer's token budget
// while always keeping the top-ranked note, matching how derived knowledge pages
// are bounded.
func capNoteTokens(items []notes.Note) []notes.Note {
	budget := memory.RelevantLayerTokenBudget()
	if budget <= 0 || len(items) == 0 {
		return items
	}
	out := make([]notes.Note, 0, len(items))
	used := 0
	for i, item := range items {
		summary := strings.TrimSpace(item.Summary)
		if summary == "" {
			summary = item.Title
		}
		cost := len([]rune(item.Title+summary)) / 2
		if i > 0 && used+cost > budget {
			break
		}
		out = append(out, item)
		used += cost
	}
	return out
}

func notesRecallText(item notes.Note) string {
	return strings.ToLower(item.Title + "\n" + item.Summary + "\n" + strings.Join(item.Tags, " ") + "\n" + item.Content)
}

func noteMatchesAnyTerm(text string, terms []string) bool {
	for _, term := range terms {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}
