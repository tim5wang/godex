package agent

import (
	"context"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/compress"
	"github.com/tim5wang/godex/internal/core/insights"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/tools"
)

// ContextInspectionDetails keeps the full Inspector's related data derived
// from one history snapshot and one read-only memory lookup.
type ContextInspectionDetails struct {
	Context      tools.ContextInspection
	RecallQuery  string
	RecallMode   string
	MemoryLayers memory.ContextLayers
}

// InspectContext summarizes the current prompt budget without mutating history.
func (a *Agent) InspectContext(ctx context.Context, sessionID string) (tools.ContextInspection, error) {
	details, err := a.InspectContextDetails(ctx, sessionID)
	if err != nil {
		return tools.ContextInspection{}, err
	}
	return details.Context, nil
}

// InspectContextDetails builds the full Inspector snapshot while sharing the
// history snapshot and memory recall work with the backend's preview fields.
func (a *Agent) InspectContextDetails(ctx context.Context, sessionID string) (ContextInspectionDetails, error) {
	system, err := a.buildRuntimeSystemPrompt(agentProfileFromContext(ctx))
	if err != nil {
		return ContextInspectionDetails{}, err
	}
	history, _ := a.messageState()
	history = dedupeRepeatedLargeToolResultSummaries(a.workingHistory(ctx, history))
	plan := memoryRecallPlan(history)
	recallQuery := plan.Query
	memoryMessages, memoryLayers, err := a.collectMemoryMessagesReadOnly(history)
	if err != nil {
		return ContextInspectionDetails{}, err
	}
	agentProfile := agentProfileFromContext(ctx)
	memoryIndexTokens := 0
	if _, tokens, err := a.buildMemoryIndexPromptMessage(); err == nil {
		memoryIndexTokens = tokens
	}
	for _, msg := range memoryLayerMessages(memory.ContextLayers{Identity: memoryLayers.Identity, Core: memoryLayers.Core}) {
		memoryIndexTokens += compress.CountTokens(protocol.MessageText(msg))
	}
	promptStateSections, err := a.buildDynamicRuntimePromptSections(agentProfile, tools.SessionContextFromContext(ctx))
	if err != nil {
		return ContextInspectionDetails{}, err
	}
	promptStateMessages := runtimePromptMessages(promptStateSections)
	runtimeMessages, _ := a.collectRuntimeMessages(false)
	volatileMessages := append(protocol.CloneMessages(memoryMessages), protocol.CloneMessages(runtimeMessages)...)

	toolSchemas := a.toolSchemasForContext(ctx, agentProfile)
	triggerTokens := a.compactionTriggerTokens()
	estimate := estimateContextBudget(system, history, memoryMessages, promptStateMessages, runtimeMessages, memoryIndexTokens, toolSchemas, triggerTokens)
	pendingCount := 0
	if a.permissions != nil && strings.TrimSpace(sessionID) != "" {
		pendingCount = len(a.permissions.ListPending(sessionID))
	}
	cumInput, cumOutput := a.cumulativeTokenUsage()
	return ContextInspectionDetails{
		Context: tools.ContextInspection{
			SessionID:                     strings.TrimSpace(sessionID),
			MessageCount:                  len(history),
			TokenEstimate:                 estimate.Breakdown.Total,
			HistoryTokenEstimate:          estimate.Breakdown.History,
			TotalTokenEstimate:            estimate.Breakdown.Total,
			TokenBreakdown:                estimate.Breakdown,
			PrefixCache:                   prefixCacheInspection(system, toolSchemas, history, promptStateSections, memoryIndexTokens, volatileMessages),
			CacheUsage:                    a.cacheUsageSnapshot(),
			CompressThreshold:             triggerTokens,
			ContextWindowTokens:           compactionContextWindowTokensFromConfig(a.cfg),
			RetainTokens:                  a.compactionRetainTokens(),
			SuggestCompact:                len(estimate.Reasons) > 0,
			CompressionReasons:            append([]string{}, estimate.Reasons...),
			PreCompactionTotal:            estimate.Breakdown.Total,
			PostCompactionTotal:           estimate.Breakdown.Total,
			CompactionMode:                normalizeAgentCompactionMode(a.cfg.Compaction.Mode),
			LargestContextSources:         largestContextSources(estimate.Breakdown),
			ActiveSkillCount:              len(a.ActiveSkillNames()),
			PendingPermissionCount:        pendingCount,
			LargeToolResultReferenceCount: estimate.LargeToolResultReferenceCount,
			ToolResultReferences:          append([]tools.ToolResultReference{}, estimate.ToolResultReferences...),
			CumulativeTokens:              int(cumInput + cumOutput),
			CumulativeInputTokens:         int(cumInput),
			CumulativeOutputTokens:        int(cumOutput),
		},
		RecallQuery:  recallQuery,
		RecallMode:   plan.Mode,
		MemoryLayers: memoryLayers,
	}, nil
}

// CompactConversation manually compacts the persistent conversation history.
func (a *Agent) CompactConversation() (string, error) {
	return a.CompactConversationContext(context.Background())
}

// CompactConversationContext manually compacts history and honors cancellation.
func (a *Agent) CompactConversationContext(ctx context.Context) (string, error) {
	return a.CompactConversationWithModeContext(ctx, "fast")
}

// CompactConversationWithMode manually compacts persistent conversation history.
func (a *Agent) CompactConversationWithMode(mode string) (string, error) {
	return a.CompactConversationWithModeContext(context.Background(), mode)
}

// CompactConversationWithModeContext manually compacts history and honors cancellation.
func (a *Agent) CompactConversationWithModeContext(ctx context.Context, mode string) (string, error) {
	system, err := a.buildRuntimeSystemPrompt()
	if err != nil {
		return "", err
	}
	history, _ := a.messageState()
	if len(history) == 0 {
		return "No messages to compress", nil
	}

	result, err := a.runCompaction(ctx, mode, compress.SessionSummaryRequest{
		System:               system,
		History:              protocol.CloneMessages(history),
		RecentUserMessages:   recentPersistentUserMessages(history, 6),
		ContinuationSnapshot: a.continuationSnapshot("", history),
	})
	if err != nil {
		return "", err
	}
	compacted := result.Messages

	a.storeCompactedMessages(compacted)

	// Emit the same snapshot_ready + compacted=true event the automatic path
	// emits in the runner (runtime.go) so manual compactions are recorded in
	// the session timeline and shown in the compaction history panel.
	if sink := a.emitSink; sink != nil {
		sink.Emit(events.Event{
			Type:      events.EventSnapshotReady,
			Timestamp: a.now(),
			Payload: events.SnapshotPayload{
				UpdatedAt:           a.now(),
				Running:             true,
				Compacted:           true,
				CompressionReasons:  []string{"manual"},
				TokenEstimateBefore: estimateMessages(history),
				TokenEstimateAfter:  estimateMessages(compacted),
				CompactionMode:      result.Mode,
				CompactionLatencyMS: result.LatencyMS,
				TranscriptRef:       result.TranscriptRef,
			},
		})
	}

	summary := "Conversation compressed."
	if len(compacted) > 0 {
		if text := protocol.MessageText(compacted[0]); text != "" {
			summary = text
		}
	}
	return summary, nil
}

func (a *Agent) captureMemoryCandidates() error {
	// A template with memory: none also skips candidate extraction so the
	// session never writes durable memory.
	if a.memoryMode() == templates.MemoryNone {
		return nil
	}
	if a.memoryStrategy != nil {
		messages, _ := a.messageState()
		_, err := a.memoryStrategy.Capture(messages)
		return err
	}
	if a.memoryExt == nil {
		return nil
	}
	messages, _ := a.messageState()
	_, err := a.memoryExt.Capture(messages)
	return err
}

// CaptureInsightMemoryCandidates stores durable memory suggestions derived from an insights report.
func (a *Agent) CaptureInsightMemoryCandidates(report *insights.Report) error {
	if sink, ok := a.memoryStrategy.(interface{ CaptureInsightCandidates(*insights.Report) error }); ok {
		return sink.CaptureInsightCandidates(report)
	}
	if a.memoryMode() == templates.MemoryNone || a.memoryExt == nil {
		return nil
	}
	_, err := a.memoryExt.CaptureInsightsReport(report)
	return err
}

// CaptureTimelineMemoryCandidates stores durable memory suggestions derived from runtime timeline events.
func (a *Agent) CaptureTimelineMemoryCandidates(items []events.Event) error {
	if a.memoryMode() == templates.MemoryNone {
		return nil
	}
	if sink, ok := a.memoryStrategy.(interface{ CaptureTimelineCandidates([]events.Event) error }); ok {
		return sink.CaptureTimelineCandidates(items)
	}
	if a.memoryExt == nil {
		return nil
	}
	_, err := a.memoryExt.CaptureTimeline(items)
	return err
}

func (a *Agent) storeCompactedMessages(messages []protocol.Message) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.messages = protocol.CloneMessages(messages)
	a.transcriptRefs = mergeTranscriptRefs(a.transcriptRefs, extractTranscriptRefs(messages))
	a.historyVersion++
	a.lastCompactedVersion = a.historyVersion
	// Compaction rewrote the prompt prefix, so the next request should re-seed
	// the volatile tail (memory recall, todos, ledger) instead of suppressing
	// it as "unchanged since last request".
	a.memoryRecallQuery = ""
	a.memoryRecallInjectCount = 0
	a.lastTodoTailInjected = ""
	a.lastLedgerTailInjected = ""
}

func (a *Agent) maybeAutoCompact(ctx context.Context, history []protocol.Message, version int64, system string, prefix []protocol.Message, estimate contextBudgetEstimate) ([]protocol.Message, bool, compactionRunResult, error) {
	if !a.shouldAutoCompact(estimate) {
		return history, false, compactionRunResult{}, nil
	}

	a.mu.Lock()
	if a.lastCompactedVersion == version {
		current := protocol.CloneMessages(a.messages)
		a.mu.Unlock()
		return current, false, compactionRunResult{}, nil
	}
	a.mu.Unlock()

	if candidate := a.takeCompactionCandidate(version); candidate != nil {
		compacted := candidate.Result.Messages
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.historyVersion != version {
			return protocol.CloneMessages(a.messages), false, compactionRunResult{}, nil
		}
		a.messages = protocol.CloneMessages(compacted)
		a.transcriptRefs = mergeTranscriptRefs(a.transcriptRefs, extractTranscriptRefs(compacted))
		a.historyVersion++
		a.lastCompactedVersion = a.historyVersion
		return protocol.CloneMessages(a.messages), true, candidate.Result, nil
	}

	mode := a.autoCompactionMode()
	// The synchronous path runs inside the request that crossed the threshold;
	// bound LLM-backed compaction so a slow summary cannot block the turn.
	// The hybrid fallback in runCompaction converts a timeout into the
	// rule-based summarizer.
	runCtx := ctx
	if mode == "model" || mode == "hybrid" {
		if ms := a.compactionMaxLatencyMS(); ms > 0 {
			var cancel context.CancelFunc
			runCtx, cancel = context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
			defer cancel()
		}
	}
	result, err := a.runCompaction(runCtx, mode, compress.SessionSummaryRequest{
		System:               system,
		Prefix:               protocol.CloneMessages(prefix),
		History:              protocol.CloneMessages(history),
		TokenBreakdown:       tokenBreakdownMap(estimate.Breakdown),
		RecentUserMessages:   recentPersistentUserMessages(history, 6),
		ContinuationSnapshot: a.continuationSnapshot(tools.SessionContextFromContext(ctx).SessionID, history),
	})
	if err != nil {
		return nil, false, compactionRunResult{}, err
	}
	compacted := result.Messages

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.historyVersion != version {
		return protocol.CloneMessages(a.messages), false, compactionRunResult{}, nil
	}
	a.messages = protocol.CloneMessages(compacted)
	a.transcriptRefs = mergeTranscriptRefs(a.transcriptRefs, extractTranscriptRefs(compacted))
	a.historyVersion++
	a.lastCompactedVersion = a.historyVersion
	return protocol.CloneMessages(a.messages), true, result, nil
}
