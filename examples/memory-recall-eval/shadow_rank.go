//go:build gmem_probe

package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/retrieval"
	"github.com/tim5wang/godex/internal/services/memorymigration"
)

// Bound lexical hits and additional one-hop proof reads separately.
const shadowCandidateLimit = 20

type shadowReader struct {
	store    store.Store
	scope    store.Scope
	key      string
	at       time.Time
	labels   map[string]string
	expected map[string]shadowSource
}

type shadowCandidate struct {
	document retrieval.Document
	evidence shadowEvidence
	body     string
}

type shadowMatch struct {
	candidate shadowCandidate
	signals   retrieval.Signals
}

func (r shadowReader) read(ctx context.Context, m store.Memory) (shadowCandidate, error) {
	out := shadowCandidate{evidence: shadowEvidence{ID: m.ID}, body: m.Content}
	e, err := r.store.GetEpisode(ctx, m.SourceEpisode)
	if errors.Is(err, store.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var payload struct {
		Status string          `json:"status"`
		Source json.RawMessage `json:"source"`
		Body   string          `json:"body"`
	}
	var source shadowSource
	if json.Unmarshal([]byte(e.Content), &payload) != nil || json.Unmarshal(payload.Source, &source) != nil {
		return out, nil
	}
	if label, ok := r.labels[source.ID]; ok {
		out.evidence.ID = label
	}
	out.evidence.Source, out.evidence.SourceVersion, out.evidence.State = source.Source, source.Version, payload.Status
	want, ok := r.expected[source.ID]
	stamp := r.at.Unix()
	out.evidence.Valid = ok && source == want && m.Scope == r.scope && e.Scope == r.scope && e.Namespace == "godex:"+r.key &&
		m.ID == memorymigration.MemoryID(r.key, source.ID) && payload.Body == m.Content && payload.Status == "current" &&
		m.Version == 1 && m.TCreated == stamp && m.TValid <= stamp && (m.TInvalid == 0 || stamp < m.TInvalid) &&
		m.TExpired == 0 && m.RecallCount == 0
	if !out.evidence.Valid {
		return out, nil
	}
	if r.scope == store.ScopeProject {
		var fact workcontext.Fact
		if err := json.Unmarshal(payload.Source, &fact); err != nil {
			return out, err
		}
		fact.Content = payload.Body
		out.document = fact.RecallDocument()
	} else {
		var entry memory.Entry
		if err := json.Unmarshal(payload.Source, &entry); err != nil {
			return out, err
		}
		out.document = (memory.StoredMemory{Entry: entry, Content: payload.Body}).RecallDocument()
	}
	return out, nil
}

func (r shadowReader) rank(ctx context.Context, query string, catalog retrieval.Catalog, lexical []shadowCandidate) ([]shadowMatch, int, error) {
	docs := make([]retrieval.Document, 0, len(lexical))
	byID := make(map[string]shadowCandidate, len(lexical))
	rejected := 0
	add := func(candidate shadowCandidate) {
		if !candidate.evidence.Valid {
			rejected++
			return
		}
		if _, ok := byID[candidate.document.ID]; !ok {
			docs = append(docs, candidate.document)
			byID[candidate.document.ID] = candidate
		}
	}
	for _, candidate := range lexical {
		add(candidate)
	}
	remaining := shadowCandidateLimit
	for _, id := range catalog.RelatedEvidenceIDs(query) {
		if _, ok := byID[id]; ok {
			continue
		}
		if remaining == 0 {
			break
		}
		remaining--
		item, err := r.store.GetMemory(ctx, memorymigration.MemoryID(r.key, id))
		if errors.Is(err, store.ErrNotFound) {
			rejected++
			continue
		}
		if err != nil {
			return nil, rejected, err
		}
		candidate, err := r.read(ctx, item)
		if err != nil {
			return nil, rejected, err
		}
		add(candidate)
	}
	matches := retrieval.RankWithCatalog(query, docs, 5, catalog)
	out := make([]shadowMatch, 0, len(matches))
	for _, match := range matches {
		out = append(out, shadowMatch{candidate: byID[match.ID], signals: match.Signals})
	}
	return out, rejected, nil
}
