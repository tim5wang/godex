package backend

import (
	"context"
	"errors"

	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/retrieval"
	"github.com/tim5wang/godex/internal/platform/textutil"
	"github.com/tim5wang/godex/internal/services/contextinspection"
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
	HistoryRecall      *HistoryRecallDecisionSummary `json:"history_recall,omitempty"`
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
	}
	if session.timeline != nil {
		result.HistoryRecall = contextinspection.LatestHistoryRecall(session.timeline.Entries(snapshotTimelineLimit))
	}

	return result, nil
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
