package backend

import (
	"context"
	"errors"
	"strings"

	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/retrieval"
	"github.com/tim5wang/godex/internal/platform/textutil"
	"github.com/tim5wang/godex/internal/services/contextinspection"
	"github.com/tim5wang/godex/internal/services/workcontextmemory"
	"github.com/tim5wang/godex/internal/tools"
)

type HistoryRecallDecisionSummary = contextinspection.HistoryRecallDecision

// MemoryContextPreview mirrors the layered durable-memory context that would be
// injected for the latest recalled user query.
type MemoryContextPreview struct {
	Identity []memory.RelevantMemory `json:"identity"`
	Core     []memory.RelevantMemory `json:"core"`
	Relevant []memory.RelevantMemory `json:"relevant"`
}

// SessionContextInspector aggregates context-budget, history-archive, memory,
// and history-recall signals for Chat UI inspection.
type SessionContextInspector struct {
	Context            tools.ContextInspection       `json:"context"`
	TranscriptRefCount int                           `json:"transcript_ref_count"`
	TranscriptRefs     []string                      `json:"transcript_refs,omitempty"`
	RecallQuery        string                        `json:"recall_query,omitempty"`
	RecallMode         string                        `json:"recall_mode,omitempty"`
	RecallDiagnostics  []*retrieval.Diagnostics      `json:"recall_diagnostics,omitempty"`
	MemoryPreview      MemoryContextPreview          `json:"memory_preview"`
	KnowledgePages     []KnowledgePagePreview        `json:"knowledge_pages,omitempty"`
	HistoryRecall      *HistoryRecallDecisionSummary `json:"history_recall,omitempty"`
}

// KnowledgePagePreview is one derived knowledge page that automatic recall
// would inject for the latest recalled query. It is a live preview only: page
// prose is bounded and no usage is recorded, so opening the Inspector never
// changes what the next turn injects.
type KnowledgePagePreview struct {
	ID               string   `json:"id"`
	Kind             string   `json:"kind"`
	Title            string   `json:"title"`
	Content          string   `json:"content"`
	ValidatedMethod  string   `json:"validated_method,omitempty"`
	SourceFactIDs    []string `json:"source_fact_ids"`
	Links            []string `json:"links,omitempty"`
	Status           string   `json:"status"`
	LastReferencedAt string   `json:"last_referenced_at,omitempty"`
}

// ContextInspector returns a read-only aggregate of the current context budget,
// transcript archive state, latest recall query, memory preview, and most
// recent history-search policy decision for one session.
func (s *Service) ContextInspector(ctx context.Context, sessionID string) (SessionContextInspector, error) {
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return SessionContextInspector{}, err
	}

	details, err := session.agent.InspectContextDetails(ctx, sessionID)
	if err != nil {
		return SessionContextInspector{}, err
	}

	transcriptRefs := contextinspection.UniqueTranscriptRefs(session.agent.TranscriptRefs())
	result := SessionContextInspector{
		Context:            details.Context,
		TranscriptRefCount: len(transcriptRefs),
		TranscriptRefs:     contextinspection.Recent(transcriptRefs, 3),
		RecallQuery:        contextinspection.Summarize(details.RecallQuery, 160),
		RecallMode:         details.RecallMode,
		RecallDiagnostics:  details.MemoryLayers.Diagnostics,
		MemoryPreview: MemoryContextPreview{
			Identity: append([]memory.RelevantMemory{}, details.MemoryLayers.Identity...),
			Core:     append([]memory.RelevantMemory{}, details.MemoryLayers.Core...),
			Relevant: append([]memory.RelevantMemory{}, details.MemoryLayers.Relevant...),
		},
	}
	if session.agent.AutomaticMemoryEnabled() {
		if diagnostic := s.desktopRecallDiagnostic(ctx, session, details.RecallQuery); diagnostic != nil {
			result.RecallDiagnostics = append(result.RecallDiagnostics, diagnostic)
		}
		result.KnowledgePages = s.desktopKnowledgePagePreview(ctx, session, details.RecallQuery)
	}
	if session.timeline != nil {
		result.HistoryRecall = contextinspection.LatestHistoryRecall(session.timeline.Entries(snapshotTimelineLimit))
	}

	return result, nil
}

// desktopKnowledgePagePreview lists the derived pages that automatic recall
// would inject for this query. It resolves the selection with the same budget
// the turn uses but never records usage: the Inspector is a read-only preview,
// not a confirmed request.
func (s *Service) desktopKnowledgePagePreview(ctx context.Context, session *sessionState, query string) []KnowledgePagePreview {
	if strings.TrimSpace(query) == "" {
		return nil
	}
	store, err := s.WorkContexts()
	if err != nil {
		return nil
	}
	scope, id, err := store.SessionBinding(ctx, session.id)
	if err != nil || id == "" {
		return nil
	}
	ownerCtx := memory.WithOwner(ctx, memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID})
	if !sessionMemoryOwnerMatches(ownerCtx, session) {
		return nil
	}
	resolved := workcontextmemory.SelectPromptPages(ctx, store, scope, id, query, automaticKnowledgePageBudget)
	out := make([]KnowledgePagePreview, 0, len(resolved.Pages))
	for _, page := range resolved.Pages {
		out = append(out, KnowledgePagePreview{
			ID: page.ID, Kind: page.Kind, Title: page.Title,
			Content:         textutil.TruncateRunes(page.Content, 220),
			ValidatedMethod: textutil.TruncateRunes(page.ValidatedMethod, 180),
			SourceFactIDs:   page.SourceFactIDs, Links: page.Links,
			Status: page.Status, LastReferencedAt: page.LastReferencedAt,
		})
	}
	return out
}

// This is an explicitly labeled live preview, not a replay of an earlier LLM
// request. It uses the same binding and source eligibility as automatic recall.
func (s *Service) desktopRecallDiagnostic(ctx context.Context, session *sessionState, query string) *retrieval.Diagnostics {
	unavailable := &retrieval.Diagnostics{Query: query, Layer: "desktop", Cache: "unavailable", Rejected: map[string]int{"binding_or_source_unavailable": 1}}
	store, err := s.WorkContexts()
	if err != nil {
		return unavailable
	}
	scope, id, err := store.SessionBinding(ctx, session.id)
	if errors.Is(err, workcontext.ErrNotFound) || err == nil && id == "" {
		return nil
	}
	if err != nil {
		return unavailable
	}
	ownerCtx := memory.WithOwner(ctx, memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID})
	if !sessionMemoryOwnerMatches(ownerCtx, session) {
		return unavailable
	}
	facts, trace, err := store.RecallCurrentWithDiagnostics(ctx, scope, id, query)
	if err != nil {
		return unavailable
	}
	ids, tokens := []string{}, 0
	for i, f := range facts {
		if i >= 4 {
			break
		}
		ids = append(ids, f.ID)
		tokens += len([]rune(f.Title+textutil.TruncateRunes(f.Content, 220))) / 2
	}
	retrieval.FinalizeSelection(&trace, ids, tokens)
	return &trace
}

// ContextUsage returns live provider usage counters without constructing the
// larger context/memory Inspector snapshot.
func (s *Service) ContextUsage(ctx context.Context, sessionID string) (tools.ContextUsageInspection, error) {
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return tools.ContextUsageInspection{}, err
	}
	return session.agent.InspectContextUsage(sessionID), nil
}
