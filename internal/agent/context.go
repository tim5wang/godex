package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/background"
	"github.com/tim5wang/godex/internal/core/compress"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/modelcontext"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/domain/automation"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/platform/textutil"
	"github.com/tim5wang/godex/internal/tools"
)

type BuildContextResult struct {
	System   string
	Messages []protocol.Message
	// RuntimeTail is the volatile runtime tail (relevant recall, project ledger,
	// todos, date) rendered as one string. Wire serializers place it at the
	// prompt tail without adding it to persisted conversation history.
	RuntimeTail             string
	ToolSchemas             []protocol.ToolSchema
	TokenEstimate           int
	TokenBreakdown          tools.ContextTokenBreakdown
	CompressionReasons      []string
	Compacted               bool
	CompactionBefore        int
	CompactionAfter         int
	PreCompactionTotal      int
	PostCompactionTotal     int
	CompactionMode          string
	CompactionLatencyMS     int64
	CompactionTranscriptRef string
	LargestContextSources   []tools.ContextSourcePressure
	AckRuntime              func()
	HistoryRecall           *tools.HistoryRecallEvaluation
	ContextSources          []protocol.ContextSource
}

func (a *Agent) buildContext(ctx context.Context) (*BuildContextResult, error) {
	raw, version := a.messageState()
	// FreeHand edits affect the request budget, never the compaction transcript.
	freeHand := a.freeHandEnabled()
	history := dedupeRepeatedLargeToolResultSummaries(a.workingHistory(ctx, raw))
	if !freeHand {
		raw = history
	}
	query := protocol.LatestPersistentUserText(history)
	if !freeHand && !a.toolHandler.RestrictsToTaskCapabilities(ctx) {
		a.activateImplicitBundlesForQuery(query)
	}
	agentProfile := agentProfileFromContext(ctx)

	system, promptStateSections, err := a.contextPrompts(ctx, agentProfile)
	if err != nil {
		return nil, err
	}
	memoryMessages, memoryLayers, err := a.collectMemoryMessagesThrottled(history)
	if err != nil {
		return nil, err
	}
	memoryManager := a.memoryMgr
	stableMemory := memory.ContextLayers{Identity: memoryLayers.Identity, Core: memoryLayers.Core}
	stableMemoryMessages := memoryLayerMessages(stableMemory)
	injectedMemory := stableMemory
	if len(memoryMessages) > 0 {
		injectedMemory.Relevant = memoryLayers.Relevant
	}
	memoryIndexMessage, memoryIndexTokens, err := a.buildMemoryIndexPromptMessage()
	if err != nil {
		return nil, err
	}
	for _, msg := range stableMemoryMessages {
		memoryIndexTokens += compress.CountTokens(protocol.MessageText(msg))
	}
	promptStateMessages := runtimePromptMessages(promptStateSections)
	runtimeMessages, ackRuntime := a.contextNotifications(ctx)

	// Split runtime content by stability for KV prefix caching:
	//   quasiStableMessages = memory guidance + identity/core + runtime sections. They
	//     change only on memory writes, bundle/skill activation, or daily
	//     rollover, so they sit BEFORE history and let the history prefix
	//     cache survive per-turn churn.
	//   volatileMessages    = memory recall, project ledger, background
	//     notifications, inbox previews, todo status. They can change every
	//     turn, so they sit AFTER history where their churn is uncached but
	//     tiny, and the final cache_control breakpoint lands on real
	//     conversation history.
	quasiStableMessages := make([]protocol.Message, 0, len(promptStateMessages)+1)
	if memoryIndexMessage.Metadata != nil {
		quasiStableMessages = append(quasiStableMessages, memoryIndexMessage)
	}
	quasiStableMessages = append(quasiStableMessages, promptStateMessages...)
	quasiStableMessages = append(quasiStableMessages, stableMemoryMessages...)
	// Volatile runtime context: memory recall, project ledger (fresh + changed),
	// notifications/inbox/todos (todos only when they change), and the
	// date/weekday line. Repository structure is discovered on demand rather
	// than injected as a workspace-wide map.
	volatileMessages := a.buildVolatileTailMessages(ctx, memoryMessages, runtimeMessages)

	triggerTokens := a.compactionTriggerTokens()
	toolSchemas := a.toolSchemasForContext(ctx, agentProfile)
	preliminary := estimateContextBudget(system, history, memoryMessages, promptStateMessages, runtimeMessages, memoryIndexTokens, toolSchemas, triggerTokens)
	compactedHistory, compacted, compactionDiag, err := a.maybeAutoCompact(ctx, raw, version, system, quasiStableMessages, preliminary)
	if err != nil {
		return nil, err
	}
	// Compaction rewrites history, so the provider prefix cache breaks at this
	// boundary anyway: refresh the repo map snapshot for free and reset the
	// accumulated change note. The request built this turn still carries the
	// pre-compaction snapshot (consistent with the note computed against it).
	if compacted {
		a.repoMapInvalidate()
	}
	changed := compacted || !sameMessageSliceBacking(compactedHistory, raw)
	if !changed {
		compactedHistory = history
	} else if freeHand {
		compactedHistory = dedupeRepeatedLargeToolResultSummaries(a.workingHistory(ctx, compactedHistory))
	}
	combined := append(protocol.CloneMessages(quasiStableMessages), protocol.CloneMessages(compactedHistory)...)
	postCompactEstimate := preliminary
	estimate := preliminary
	if changed {
		postCompactEstimate = estimateContextBudget(system, compactedHistory, memoryMessages, promptStateMessages, runtimeMessages, memoryIndexTokens, toolSchemas, triggerTokens)
		estimate = postCompactEstimate
	}
	historyRecall := a.evaluateHistoryRecall(ctx, query, compactedHistory, memoryLayers, compacted)
	reasons := estimate.Reasons
	compactionBefore := 0
	compactionAfter := 0
	if compacted {
		compactionBefore = preliminary.Breakdown.Total
		compactionAfter = postCompactEstimate.Breakdown.Total
		if len(preliminary.Reasons) > 0 {
			reasons = preliminary.Reasons
		}
	}

	// Resolve the knowledge-page selection exactly once: Source and Ack must
	// describe the same pages, and Ack is only called after a successful request.
	knowledgeInjection := a.workKnowledgeInjection()
	return &BuildContextResult{
		System:                  system,
		Messages:                combined,
		RuntimeTail:             renderVolatileTailText(volatileMessages),
		ToolSchemas:             toolSchemas,
		TokenEstimate:           estimate.Breakdown.Total,
		TokenBreakdown:          estimate.Breakdown,
		CompressionReasons:      reasons,
		Compacted:               compacted,
		CompactionBefore:        compactionBefore,
		CompactionAfter:         compactionAfter,
		PreCompactionTotal:      preliminary.Breakdown.Total,
		PostCompactionTotal:     postCompactEstimate.Breakdown.Total,
		CompactionMode:          compactionDiag.Mode,
		CompactionLatencyMS:     compactionDiag.LatencyMS,
		CompactionTranscriptRef: compactionDiag.TranscriptRef,
		LargestContextSources:   largestContextSources(estimate.Breakdown),
		AckRuntime: func() {
			if ackRuntime != nil {
				ackRuntime()
			}
			// Knowledge-page usage is recorded before the memory early return so a
			// turn that injected only pages still earns usage telemetry.
			if knowledgeInjection.Ack != nil && len(knowledgeInjection.Source.MemoryIDs) > 0 {
				knowledgeInjection.Ack(knowledgeInjection.Source.MemoryIDs)
			}
			if len(injectedMemory.Identity)+len(injectedMemory.Core)+len(injectedMemory.Relevant) == 0 {
				return
			}
			before := a.memoryContextRevision()
			memoryManager.RecordInjection(injectedMemory)
			if tracker, ok := a.memoryWriter.(tools.MemoryInjectionTracker); ok {
				items := append(append(append([]memory.RelevantMemory{}, injectedMemory.Identity...), injectedMemory.Core...), injectedMemory.Relevant...)
				tracker.RecordMemoryInjection(items)
			}
			if a.memorySharedMgr != nil {
				a.memorySharedMgr.RecordInjection(injectedMemory)
			}
			a.mu.Lock()
			if a.memoryRecallManager == memoryManager && a.memoryRecallRevision == before {
				a.memoryRecallRevision = a.memoryContextRevision()
			}
			a.mu.Unlock()
		},
		HistoryRecall:  historyRecall,
		ContextSources: contextSourcesFor(system, compactedHistory, memoryIndexMessage, promptStateMessages, volatileMessages, injectedMemory, memoryLayers.Excluded, estimate.Breakdown.ToolSchemas, knowledgeInjection.Source),
	}, nil
}

// contextSourcesFor builds capture-only attribution and appends the optional
// derived-knowledge pages source. A zero-value knowledge source (no work desktop
// bound) is dropped, so unrelated sessions keep an identical source list.
func contextSourcesFor(system string, history []protocol.Message, memoryIndexMessage protocol.Message, promptState, volatile []protocol.Message, injected memory.ContextLayers, excluded map[string]int, toolSchemaTokens int, knowledge protocol.ContextSource) []protocol.ContextSource {
	sources := buildContextSources(system, history, memoryIndexMessage, promptState, volatile, injected, excluded)
	if knowledge.Name != "" {
		sources = append(sources, knowledge)
	}
	return append(sources, protocol.ContextSource{Name: "tool_schemas", EstimatedTokens: toolSchemaTokens})
}

func sameMessageSliceBacking(left, right []protocol.Message) bool {
	if len(left) != len(right) {
		return false
	}
	if len(left) == 0 {
		return true
	}
	return &left[0] == &right[0]
}

func agentProfileFromContext(ctx context.Context) string {
	return config.NormalizeAgentProfile(tools.SessionContextFromContext(ctx).AgentProfile)
}

func (a *Agent) activeToolSchemas(agentProfile string) []protocol.ToolSchema {
	schemas := a.toolHandler.ActiveSchemas()
	// Keep the initial schemas byte-stable at the front when a bundle adds
	// tools that alphabetically precede them. Never reactivate a disabled tool.
	a.mu.Lock()
	baseline, freeHand := a.templateToolBaseline, a.templateFreeHand
	a.mu.Unlock()
	if freeHand && len(baseline) > 0 {
		slices.SortStableFunc(schemas, func(x, y protocol.ToolSchema) int {
			xBase, yBase := slices.Contains(baseline, x.Name), slices.Contains(baseline, y.Name)
			if xBase == yBase {
				return 0
			}
			if xBase {
				return -1
			}
			return 1
		})
	}
	return schemas
}

func (a *Agent) toolSchemasForContext(ctx context.Context, agentProfile string) []protocol.ToolSchema {
	selected := a.toolHandler.TaskCapabilitySchemas(ctx)
	if a.toolHandler.RestrictsToTaskCapabilities(ctx) {
		return selected
	}
	return append(a.activeToolSchemas(agentProfile), selected...)
}

func (a *Agent) activateImplicitBundlesForQuery(query string) []string {
	bundles := implicitBundlesForQuery(query)
	if len(bundles) == 0 || a == nil || a.toolHandler == nil {
		return nil
	}
	return a.toolHandler.ActivateBundles(bundles...)
}

func implicitBundlesForQuery(query string) []string {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return nil
	}
	var bundles []string
	if looksLikeExplicitWebQuery(query) || looksLikeCurrentInformationQuery(query) {
		bundles = append(bundles, bundleWeb)
	}
	return bundles
}

func looksLikeExplicitWebQuery(query string) bool {
	return containsAny(query,
		"网络搜索", "网页搜索", "上网搜索", "网上搜索", "上网查", "网上查", "联网搜索", "联网查",
		"查一下网页", "查网页", "搜索网页", "访问网页", "打开网页", "抓取网页", "读取网页",
		"web search", "search web", "search the web", "internet search", "online search",
		"brave search", "fetch url", "fetch the url",
	) || containsAnyASCIIWord(query, "google", "bing", "duckduckgo")
}

func looksLikeCurrentInformationQuery(query string) bool {
	if containsAny(query,
		"天气", "天气预报", "气温", "降雨", "下雨", "空气质量", "aqi", "台风",
		"weather", "forecast", "temperature", "rain", "air quality", "typhoon",
	) {
		return true
	}
	hasRecencyCue := containsAny(query,
		"今天", "今日", "现在", "当前", "实时", "最新", "最近", "刚刚", "明天",
		"today", "now", "current", "latest", "recent", "tomorrow",
	)
	if !hasRecencyCue {
		return false
	}
	return containsAny(query,
		"新闻", "股价", "股票", "汇率", "价格", "票房", "赛程", "比分", "赛事", "航班", "路况", "状态", "版本",
		"news", "stock", "price", "exchange rate", "currency", "score", "schedule", "flight", "traffic", "status", "version", "release",
	)
}

func containsAny(query string, needles ...string) bool {
	for _, needle := range needles {
		if needle != "" && strings.Contains(query, needle) {
			return true
		}
	}
	return false
}

func containsAnyASCIIWord(query string, words ...string) bool {
	for _, word := range words {
		word = strings.ToLower(strings.TrimSpace(word))
		if word != "" && containsASCIIWord(query, word) {
			return true
		}
	}
	return false
}

func containsASCIIWord(query, word string) bool {
	if query == "" || word == "" {
		return false
	}
	start := 0
	for {
		index := strings.Index(query[start:], word)
		if index < 0 {
			return false
		}
		index += start
		beforeOK := index == 0 || !isASCIIAlphaNum(query[index-1])
		afterIndex := index + len(word)
		afterOK := afterIndex >= len(query) || !isASCIIAlphaNum(query[afterIndex])
		if beforeOK && afterOK {
			return true
		}
		start = index + 1
	}
}

func isASCIIAlphaNum(value byte) bool {
	return (value >= 'a' && value <= 'z') || (value >= 'A' && value <= 'Z') || (value >= '0' && value <= '9')
}

func (a *Agent) evaluateHistoryRecall(ctx context.Context, query string, history []protocol.Message, layers memory.ContextLayers, compacted bool) *tools.HistoryRecallEvaluation {
	if strings.TrimSpace(query) == "" || a.historySearch == nil {
		if state := historyRecallTurnStateFromContext(ctx); state != nil {
			state.setAutomaticExposure(false)
		}
		return nil
	}

	policy := historySearchPolicyFromConfig(a.cfg.Tools.History)

	transcriptRefs := a.TranscriptRefs()
	historyWasCompacted := compacted || hasSummaryMessage(history)
	historyWasCleared := len(transcriptRefs) > 0 && !hasSummaryMessage(history)
	currentContextSufficient := !historyWasCompacted && !historyWasCleared && len(history) > 0
	runtimeCtx := tools.SessionContextFromContext(ctx)
	alreadyUsed := 0
	if state := historyRecallTurnStateFromContext(ctx); state != nil {
		alreadyUsed = state.automaticUses()
		defer state.setAutomaticExposure(false)
	}

	eval := tools.EvaluateHistoryRecall(policy, tools.HistoryRecallEvaluationInput{
		Query:                    query,
		SessionSource:            runtimeCtx.Source,
		CurrentContextSufficient: currentContextSufficient,
		StrongMemoryHit:          len(layers.Relevant) > 0,
		AlreadyUsedThisTurn:      alreadyUsed,
		HistoryWasCleared:        historyWasCleared,
		HistoryWasCompacted:      historyWasCompacted,
	})
	if state := historyRecallTurnStateFromContext(ctx); state != nil {
		state.setAutomaticExposure(eval.Automatic)
	}
	return &eval
}

func hasSummaryMessage(messages []protocol.Message) bool {
	for _, msg := range messages {
		if msg.Metadata != nil && msg.Metadata.Kind == protocol.KindSummary {
			return true
		}
	}
	return false
}

func historySearchPolicyFromConfig(cfg config.HistorySearchConfig) tools.HistorySearchPolicy {
	defaults := tools.DefaultHistorySearchPolicy()
	if !cfg.Enabled &&
		!cfg.Auto.Enabled &&
		cfg.Auto.MaxPerTurn == 0 &&
		strings.TrimSpace(cfg.Auto.DefaultScope) == "" &&
		!cfg.Auto.AllowArchiveOnClear &&
		!cfg.Auto.AllowArchiveOnCompact &&
		!cfg.Auto.AllowAllArchivesAutomatic &&
		cfg.Auto.MinScore == 0 &&
		len(cfg.Cues.Explicit) == 0 &&
		len(cfg.Cues.Implicit) == 0 &&
		len(cfg.Blocks.SessionSources) == 0 {
		return defaults
	}
	autoConfigured := cfg.Auto.MaxPerTurn > 0 ||
		strings.TrimSpace(cfg.Auto.DefaultScope) != "" ||
		cfg.Auto.AllowArchiveOnClear ||
		cfg.Auto.AllowArchiveOnCompact ||
		cfg.Auto.AllowAllArchivesAutomatic ||
		cfg.Auto.MinScore > 0
	policy := tools.HistorySearchPolicy{
		Enabled: cfg.Enabled,
		Auto: tools.HistorySearchAutoPolicy{
			Enabled:                   cfg.Auto.Enabled,
			MaxPerTurn:                cfg.Auto.MaxPerTurn,
			DefaultScope:              strings.TrimSpace(cfg.Auto.DefaultScope),
			AllowArchiveOnClear:       cfg.Auto.AllowArchiveOnClear,
			AllowArchiveOnCompact:     cfg.Auto.AllowArchiveOnCompact,
			AllowAllArchivesAutomatic: cfg.Auto.AllowAllArchivesAutomatic,
			MinScore:                  cfg.Auto.MinScore,
		},
		Cues: tools.HistorySearchCuePolicy{
			Explicit: append([]string{}, cfg.Cues.Explicit...),
			Implicit: append([]string{}, cfg.Cues.Implicit...),
		},
		Blocks: tools.HistorySearchBlockPolicy{
			SessionSources: append([]string{}, cfg.Blocks.SessionSources...),
		},
	}
	if !cfg.Enabled {
		policy.Enabled = defaults.Enabled
	}
	if !cfg.Auto.Enabled && autoConfigured {
		policy.Auto.Enabled = defaults.Auto.Enabled
	}
	return policy
}

func (a *Agent) buildSystemPrompt() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.prompts.Clone().Build()
}

func (a *Agent) buildRuntimeSystemPrompt(agentProfile ...string) (string, error) {
	if a.freeHandEnabled() {
		instructions, err := a.buildInstructionPrompt()
		if err != nil {
			return "", err
		}
		return strings.Join(filterNonEmpty(a.buildSystemPrompt(), a.templateBasePromptSection(), instructions), "\n\n"), nil
	}
	profile := config.AgentProfileGeneral
	if len(agentProfile) > 0 {
		profile = config.NormalizeAgentProfile(agentProfile[0])
	}
	dynamic, err := a.buildDynamicSystemPrompt(profile)
	if err != nil {
		return "", err
	}
	return strings.Join(filterNonEmpty(
		a.buildSystemPrompt(),
		conciseDefaultResponsePrompt,
		"For capability-availability checks, inspect status and run a minimal direct probe. Report verified failures promptly. Retry only to test a concrete recoverable cause; implementation repair belongs to a user-requested repair task.",
		"Before a final reply, finish any required work_context recording (checkpoint/ack) so the visible answer is not followed by unexplained record calls. If saving fails, say the state was not saved instead of implying it was.",
		dynamic,
	), "\n\n"), nil
}

const conciseDefaultResponsePrompt = `Default response style: lead with what the user needs to know, then the least evidence that supports it.
- Answer first: give the direct answer, current status, or recommendation before supporting detail. Do not open with tool narration, internal task ids, or a file inventory.
- Match the request: a simple question can be one short paragraph; research, plans and comparisons may be thorough. Be concise unless the user asks for detail, but never drop a failure, an uncertainty that changes the decision, or a required action for brevity.
- Verify honestly: say what you actually ran. Keep implementation, command/test results, UI or device checks, and deployment as separate claims. Never present a passing unit test or build as proof that a UI flow works or that anything is deployed.
- Report progress only when something changed, a real blocker appeared, a decision is needed, or work finished. Do not restate unchanged background or repeat the same failure in new words.
- On failure, say what did not work, the known impact, the evidence boundary, and who must act next. Retry only for a concrete recoverable cause.
- Do not stop at "please verify" when the work is already authorized and the remaining safe step is yours to do. Ask only for new permission, irreversible actions, or a genuine trade-off.
- Do not restate stable context, raw tool output, or lengthy process notes unless they directly change the answer.
- When a stage produces a verified finding or changes your decision, put a brief conclusion and any remaining verification in assistant text so the user and later calls can reuse it.
- Do not expose private reasoning or narrate routine tool calls. Reuse established evidence; only investigate unresolved questions that can change the result.
- Batch independent reads: put every independent read_file/grep/find/ls call in ONE round instead of one per round; keep dependent steps ordered. Those four are the only tools that can run concurrently — bash, taskboard and edits are serialized, so a round containing one of them gains nothing from batching. When exploring several known paths, prefer these read tools over chained shell commands: each shell call costs a full roundtrip and its output is not labelled with the file it came from.`

// collectRuntimeMessages gathers per-turn runtime notifications. When gateTodo
// is true (the active request path), the todo status is only injected when its
// rendered text changes, so an unchanged todo list is not re-sent on every
// runner iteration.
func (a *Agent) collectRuntimeMessages(gateTodo bool) ([]protocol.Message, func()) {
	messages := make([]protocol.Message, 0, 3)
	var inboxPreview []message.Message
	var backgroundPreview []background.Notification
	var idleWarningPreview []background.Notification

	if notifs := a.bgMgr.PeekNotificationsForSession(a.sessionID); len(notifs) > 0 {
		backgroundPreview = notifs
		messages = append(messages, protocol.NewEphemeralTextMessage(protocol.KindBackground, formatBackgroundNotifications(notifs, a.now())))
	}

	// A task the idle watchdog is about to kill is still running, so it cannot
	// arrive through the completion channel above. Without this the notice only
	// reached a session that was idle enough to open a new turn, and a session
	// busy doing other work — the one most likely to want to extend the window —
	// learned about the kill only after the process was already gone.
	if warnings := a.bgMgr.PendingIdleWarningsForSession(a.sessionID); len(warnings) > 0 {
		idleWarningPreview = warnings
		messages = append(messages, protocol.NewEphemeralTextMessage(protocol.KindBackground, formatBackgroundIdleWarnings(warnings)))
	}

	if inbox := a.msgBus.PeekInbox(a.cfg.LeadName); len(inbox) > 0 {
		inboxPreview = inbox
		messages = append(messages, protocol.NewEphemeralTextMessage(protocol.KindInbox, message.FormatInboxMessages(inbox)))
	}

	// Todo status is appended as a separate ephemeral background message so the
	// model can see current progress every turn without making the todo list a
	// persistent history entry. The whole runtime block is per-turn cache miss
	// (driven by a.now() and background notifications), so adding one more
	// ephemeral block here does not affect the stable system or history caches.
	todoStatus := a.collectTodoStatus()
	if gateTodo {
		todoStatus = a.gateTodoStatus(todoStatus)
	}
	if todoStatus != "" {
		messages = append(messages, protocol.NewEphemeralTextMessage(protocol.KindBackground, todoStatus))
	}

	ack := func() {
		if len(backgroundPreview) > 0 {
			a.bgMgr.AckNotifications(backgroundPreview)
		}
		if len(idleWarningPreview) > 0 {
			a.bgMgr.AckIdleWarnings(idleWarningPreview)
		}
		if len(inboxPreview) > 0 {
			a.msgBus.AckInbox(a.cfg.LeadName, inboxPreview)
		}
	}

	return messages, ack
}

// gateTodoStatus drops the todo render when it is byte-identical to the last
// injected render. The agent writes todos itself, so an unchanged list is
// already present in the model's context.
func (a *Agent) gateTodoStatus(rendered string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if rendered == a.lastTodoTailInjected {
		return ""
	}
	a.lastTodoTailInjected = rendered
	return rendered
}

// collectMemoryMessagesThrottled refreshes recall on query/store changes and
// every memoryRecallInjectEvery iterations. Other iterations reuse layers for
// stable identity/core and history-recall evaluation without rerunning search.
func (a *Agent) collectMemoryMessagesThrottled(history []protocol.Message) ([]protocol.Message, memory.ContextLayers, error) {
	if a.memoryMode() == templates.MemoryNone {
		return nil, memory.ContextLayers{}, nil
	}
	query := memoryRecallPlan(history).Query
	revision := a.memoryContextRevision()
	a.mu.Lock()
	if query != a.memoryRecallQuery || a.memoryRecallManager != a.memoryMgr || a.memoryRecallRevision != revision {
		a.memoryRecallQuery = query
		a.memoryRecallInjectCount = 0
		a.memoryRecallManager = a.memoryMgr
		a.memoryRecallLayers = memory.ContextLayers{}
	}
	inject := a.memoryRecallInjectCount%memoryRecallInjectEvery == 0
	a.memoryRecallInjectCount++
	cached := a.memoryRecallLayers
	a.mu.Unlock()
	if !inject {
		return nil, cached.Current(time.Now()), nil
	}
	messages, layers, err := a.collectMemoryMessagesReadOnly(history)
	a.mu.Lock()
	if err == nil {
		a.memoryRecallLayers = layers
		a.memoryRecallRevision = a.memoryContextRevision()
	} else {
		a.memoryRecallInjectCount = 0
	}
	a.mu.Unlock()
	if err != nil {
		return nil, layers, err
	}
	return messages, layers, nil
}

func memoryLayerMessages(layers memory.ContextLayers) []protocol.Message {
	if len(layers.Identity)+len(layers.Core)+len(layers.Relevant) == 0 {
		return nil
	}
	return []protocol.Message{protocol.NewEphemeralTextMessage(protocol.KindMemory, formatMemoryLayers(layers))}
}

// memoryRecallInjectEvery bounds how many identical-query runner iterations may
// pass between memory recall injections. Tool loops repeat the same latest user
// text every round; re-sending the same recall each round was uncached tail
// noise with no new signal.
const memoryRecallInjectEvery = 8

// buildVolatileTailMessages assembles the per-turn runtime tail in its stable
// order: memory recall, fresh+changed project ledger, notifications/inbox/
// todos, and the date line. The rendered tail is attached to the request by the
// wire serializer instead of being appended as separate user messages.
func (a *Agent) buildVolatileTailMessages(ctx context.Context, memoryMessages, runtimeMessages []protocol.Message) []protocol.Message {
	volatile := make([]protocol.Message, 0, 4)
	volatile = append(volatile, protocol.CloneMessages(memoryMessages)...)
	if sc := tools.SessionContextFromContext(ctx); projectLedgerInjectionAllowed(sc) {
		if ledgerText := a.gateProjectLedger(sc.ProjectLedger); ledgerText != "" {
			volatile = append(volatile, protocol.NewEphemeralTextMessage(protocol.KindBackground, ledgerText))
		}
	}
	volatile = append(volatile, protocol.CloneMessages(runtimeMessages)...)
	now := a.now()
	var clock string
	if a.freeHandEnabled() && !a.toolHandler.RestrictsToTaskCapabilities(ctx) {
		clock = "Local time: " + now.Format(time.RFC3339+" Monday")
	} else {
		clock = buildEnvironmentDatePrompt(now)
	}
	volatile = append(volatile, protocol.NewEphemeralTextMessage(protocol.KindBackground, clock))
	return volatile
}

// gateProjectLedger injects the ledger only when its compact text changed since
// the last request, so an unchanged ledger (same phase/decisions) is not
// re-sent on every runner iteration.
func (a *Agent) gateProjectLedger(ledger string) string {
	ledger = strings.TrimSpace(ledger)
	a.mu.Lock()
	defer a.mu.Unlock()
	if ledger == "" || ledger == a.lastLedgerTailInjected {
		return ""
	}
	a.lastLedgerTailInjected = ledger
	return formatProjectLedgerRuntimeMessage(ledger)
}

// renderVolatileTailText joins the volatile tail messages into one string for
// wire-level attachment. Each message is already self-describing ("Memory
// context:", "Current todos:", "Local date: ...").
func renderVolatileTailText(messages []protocol.Message) string {
	parts := make([]string, 0, len(messages))
	for _, msg := range messages {
		if text := strings.TrimSpace(protocol.MessageText(msg)); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (a *Agent) collectTodoStatus() string {
	if a.todoMgr == nil {
		return ""
	}
	rendered := strings.TrimSpace(a.todoMgr.Render())
	if rendered == "" || rendered == "No todos." {
		return ""
	}
	return "Current todos:\n" + rendered
}

// projectLedgerInjectionWindow bounds how long a project ledger stays injected
// after its last update. A ledger that has not been refreshed by a completed
// turn within the window is from an older task phase (or a stalled marathon
// turn) and distracts the model instead of helping (safety valve against
// cross-task residue).
const projectLedgerInjectionWindow = time.Hour

// projectLedgerInjectionAllowed reports whether the session's project ledger
// should be injected into the active context: it must be non-empty and fresh.
func projectLedgerInjectionAllowed(sc automation.SessionContext) bool {
	if strings.TrimSpace(sc.ProjectLedger) == "" {
		return false
	}
	if sc.ProjectLedgerUpdatedAt.IsZero() {
		return false
	}
	return time.Since(sc.ProjectLedgerUpdatedAt) <= projectLedgerInjectionWindow
}

func formatProjectLedgerRuntimeMessage(ledger string) string {
	return "Session ledger (historical observations; the latest user request, current todos, and fresh tool evidence take precedence. File changes are observed session changes, not a complete task diff):\n" + strings.TrimSpace(ledger)
}

func (a *Agent) collectMemoryMessagesReadOnly(history []protocol.Message) ([]protocol.Message, memory.ContextLayers, error) {
	// A template with memory: none injects no live memory recall at all — the
	// session must not read durable memory either (same semantic as
	// buildMemoryIndexPromptMessage). Skipping here prevents BuildContextLayers
	// from surfacing identity/core/relevant memory into the prompt.
	if a.memoryMode() == templates.MemoryNone {
		return nil, memory.ContextLayers{}, nil
	}
	query := memoryRecallPlan(history).Query
	layers, err := a.memoryMgr.PreviewContextLayers(query)
	if err != nil {
		return nil, memory.ContextLayers{}, err
	}
	for _, d := range layers.Diagnostics {
		d.Layer = "primary"
	}
	if a.memorySharedMgr != nil {
		shared, e := a.memorySharedMgr.PreviewContextLayers(query)
		if e != nil {
			return nil, memory.ContextLayers{}, e
		}
		for _, d := range shared.Diagnostics {
			d.Layer = "personal"
		}
		layers = memory.MergeContextLayers(layers, shared)
	} else if strings.HasPrefix(a.memoryScopeKey, "desktop:") {
		for _, d := range layers.Diagnostics {
			d.Layer = "personal"
		}
	}
	if len(layers.Identity) == 0 && len(layers.Core) == 0 && len(layers.Relevant) == 0 {
		// Notes can still be relevant with no memory layer hit, so the empty-memory
		// early return moves below the note lookup.
		if a.notesMgr == nil || strings.TrimSpace(query) == "" {
			return nil, layers, nil
		}
	}

	formatted := ""
	if len(layers.Relevant) > 0 {
		formatted = formatMemoryLayers(memory.ContextLayers{Relevant: layers.Relevant})
	}

	// Append relevant note references. Notes are the user's own Markdown assets
	// shared with the Notes workbench, so a desktop-bound session must see them
	// too: gating on an empty memoryScopeKey silently excluded every session
	// working in a work desktop, which is exactly where durable notes matter most.
	if a.notesMgr != nil && strings.TrimSpace(query) != "" {
		if matched := selectRelatedNotes(a.notesMgr, query, maxRelatedNoteRefs); len(matched) > 0 {
			var noteRefs strings.Builder
			noteRefs.WriteString("\n\nRelated notes:\n")
			for _, n := range matched {
				summary := strings.TrimSpace(n.Summary)
				if summary == "" {
					summary = n.Title
				}
				noteRefs.WriteString(fmt.Sprintf("- %s: %s\n", n.Title, summary))
			}
			formatted += noteRefs.String()
		}
	}

	if strings.TrimSpace(formatted) == "" {
		return nil, layers, nil
	}
	return []protocol.Message{
		protocol.NewEphemeralTextMessage(protocol.KindMemory, formatted),
	}, layers, nil
}

func estimateMessages(messages []protocol.Message) int {
	total := 0
	for _, msg := range messages {
		total += estimateMessage(msg)
	}
	return total
}

type contextBudgetEstimate struct {
	Breakdown                     tools.ContextTokenBreakdown
	Reasons                       []string
	LargeToolResultReferenceCount int
	ToolResultReferences          []tools.ToolResultReference
}

const maxContextToolResultReferences = 8

func estimateContextBudget(system string, history, memoryRecallMessages, promptStateMessages, volatileRuntimeMessages []protocol.Message, memoryIndexTokens int, toolSchemas []protocol.ToolSchema, threshold int) contextBudgetEstimate {
	var estimate contextBudgetEstimate
	estimate.Breakdown.System = compress.CountTokens(system)

	historyBase, historyToolResults, historyAttachments, historyRefs, historyRefCount := estimateMessageSet(history)
	memoryBase, memoryToolResults, memoryAttachments, memoryRefs, memoryRefCount := estimateMessageSet(memoryRecallMessages)
	runtimeBase, runtimeToolResults, runtimeAttachments, runtimeRefs, runtimeRefCount := estimateMessageSet(promptStateMessages)
	volatileBase, volatileToolResults, volatileAttachments, volatileRefs, volatileRefCount := estimateMessageSet(volatileRuntimeMessages)

	estimate.Breakdown.History = historyBase
	estimate.Breakdown.Memory = memoryBase + memoryIndexTokens
	estimate.Breakdown.Runtime = runtimeBase + volatileBase
	estimate.Breakdown.ToolResults = historyToolResults + memoryToolResults + runtimeToolResults + volatileToolResults
	estimate.Breakdown.Attachments = historyAttachments + memoryAttachments + runtimeAttachments + volatileAttachments
	estimate.Breakdown.ToolSchemas = estimateToolSchemas(toolSchemas)
	estimate.Breakdown.Total = estimate.Breakdown.System +
		estimate.Breakdown.History +
		estimate.Breakdown.Memory +
		estimate.Breakdown.Runtime +
		estimate.Breakdown.ToolSchemas +
		estimate.Breakdown.Attachments +
		estimate.Breakdown.ToolResults

	estimate.ToolResultReferences = appendLimitedToolResultRefs(estimate.ToolResultReferences, historyRefs...)
	estimate.ToolResultReferences = appendLimitedToolResultRefs(estimate.ToolResultReferences, memoryRefs...)
	estimate.ToolResultReferences = appendLimitedToolResultRefs(estimate.ToolResultReferences, runtimeRefs...)
	estimate.ToolResultReferences = appendLimitedToolResultRefs(estimate.ToolResultReferences, volatileRefs...)
	estimate.LargeToolResultReferenceCount = historyRefCount + memoryRefCount + runtimeRefCount + volatileRefCount
	estimate.Reasons = compressionReasons(estimate.Breakdown, threshold)
	return estimate
}

// prefixCacheInspection reports prompt-cache stability signals. Stable tokens
// cover the system prompt, tool schemas, and the quasi-stable runtime sections
// (memory index, skill catalog/repo map, active skills, environment, tool
// availability) that sit before history. Dynamic tokens cover the volatile
// tail (memory recall, ledger, notifications, inbox, todos) appended after
// history; history itself is excluded because it grows monotonically and its
// cacheability is handled by the trailing cache_control breakpoint.
func prefixCacheInspection(system string, toolSchemas []protocol.ToolSchema, history []protocol.Message, quasiStableSections []runtimePromptSection, memoryIndexTokens int, volatileMessages []protocol.Message) tools.PrefixCacheInspection {
	return tools.PrefixCacheInspection{
		SystemHash:              sha256Hex([]byte(system)),
		ToolSchemasHash:         sha256Canonical(toolSchemas),
		StablePrefixHash:        sha256Canonical(stablePrefixCacheInput{System: system, ToolSchemas: toolSchemas, History: history}),
		StableSystemTokens:      compress.CountTokens(system),
		StableToolSchemaTokens:  estimateToolSchemas(toolSchemas),
		StableMemoryIndexTokens: memoryIndexTokens,
		DynamicRuntimeTokens:    estimateMessages(volatileMessages),
		DynamicSectionTokens:    runtimePromptSectionTokenMap(quasiStableSections),
	}
}

type stablePrefixCacheInput struct {
	System      string                `json:"system"`
	ToolSchemas []protocol.ToolSchema `json:"tool_schemas"`
	History     []protocol.Message    `json:"history"`
}

func sha256Canonical(value interface{}) string {
	data, err := json.Marshal(value)
	if err != nil {
		return sha256Hex([]byte(fmt.Sprintf("%#v", value)))
	}
	return sha256Hex(data)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:])
}

func estimateMessageSet(messages []protocol.Message) (baseTokens, toolResultTokens, attachmentTokens int, refs []tools.ToolResultReference, refCount int) {
	for _, msg := range messages {
		base, toolResults, attachments, msgRefs, msgRefCount := estimateMessageParts(msg)
		baseTokens += base
		toolResultTokens += toolResults
		attachmentTokens += attachments
		refs = appendLimitedToolResultRefs(refs, msgRefs...)
		refCount += msgRefCount
	}
	return baseTokens, toolResultTokens, attachmentTokens, refs, refCount
}

func estimateMessageParts(msg protocol.Message) (baseTokens, toolResultTokens, attachmentTokens int, refs []tools.ToolResultReference, refCount int) {
	for _, block := range msg.Content {
		switch block.Type {
		case protocol.BlockText:
			baseTokens += compress.CountTokens(block.Text)
		case protocol.BlockToolUse:
			baseTokens += compress.CountTokens(block.ID)
			baseTokens += compress.CountTokens(block.Name)
			baseTokens += compress.CountTokens(fmt.Sprintf("%v", block.Input))
		case protocol.BlockToolResult:
			toolResultTokens += compress.CountTokens(block.ToolUseID)
			toolResultTokens += compress.CountTokens(block.Content)
			if ref, ok := parseToolResultReference(block); ok {
				refs = appendLimitedToolResultRefs(refs, ref)
				refCount++
			}
		}
	}
	if msg.Metadata != nil {
		baseTokens += compress.CountTokens(string(msg.Metadata.Kind))
		baseTokens += compress.CountTokens(msg.Metadata.Transcript)
		attachmentTokens += estimateMetadataAttachments(msg.Metadata)
	}
	return baseTokens, toolResultTokens, attachmentTokens, refs, refCount
}

func estimateToolSchemas(schemas []protocol.ToolSchema) int {
	total := 0
	for _, schema := range schemas {
		data, err := json.Marshal(schema)
		if err != nil {
			total += compress.CountTokens(schema.Name)
			total += compress.CountTokens(schema.Description)
			total += compress.CountTokens(fmt.Sprintf("%v", schema.InputSchema))
			continue
		}
		total += compress.CountTokens(string(data))
	}
	return total
}

func estimateMetadataAttachments(metadata *protocol.Metadata) int {
	if metadata == nil {
		return 0
	}
	total := 0
	for _, attachment := range metadata.Attachments {
		total += estimateAttachment(attachment)
	}
	for _, part := range metadata.Parts {
		total += compress.CountTokens(part.Type)
		total += compress.CountTokens(part.Text)
		total += compress.CountTokens(part.MIMEType)
		if part.Attachment != nil {
			total += estimateAttachment(*part.Attachment)
		}
	}
	return total
}

func estimateAttachment(attachment protocol.Attachment) int {
	total := 0
	total += compress.CountTokens(attachment.ID)
	total += compress.CountTokens(attachment.Name)
	total += compress.CountTokens(attachment.MIMEType)
	total += compress.CountTokens(attachment.Path)
	total += compress.CountTokens(attachment.URL)
	if attachment.SizeBytes > 0 {
		total += compress.CountTokens(fmt.Sprintf("%d", attachment.SizeBytes))
	}
	return total
}

func compressionReasons(breakdown tools.ContextTokenBreakdown, threshold int) []string {
	if threshold <= 0 {
		return nil
	}
	reasons := make([]string, 0, 3)
	if breakdown.History > threshold {
		reasons = append(reasons, "history_over_threshold", "history_compactable")
	}
	if breakdown.Total > threshold {
		reasons = append(reasons, "total_over_threshold")
		if historyHasCompactableContent(breakdown.History, threshold) && !containsCompressionReason(reasons, "history_compactable") {
			reasons = append(reasons, "history_compactable")
		}
	}
	return reasons
}

func tokenBreakdownMap(breakdown tools.ContextTokenBreakdown) map[string]int {
	return map[string]int{
		"system":       breakdown.System,
		"history":      breakdown.History,
		"memory":       breakdown.Memory,
		"runtime":      breakdown.Runtime,
		"tool_schemas": breakdown.ToolSchemas,
		"attachments":  breakdown.Attachments,
		"tool_results": breakdown.ToolResults,
		"total":        breakdown.Total,
	}
}

func recentPersistentUserMessages(messages []protocol.Message, limit int) []string {
	if limit <= 0 {
		return nil
	}
	out := make([]string, 0, limit)
	for i := len(messages) - 1; i >= 0 && len(out) < limit; i-- {
		msg := messages[i]
		if msg.Role != protocol.RoleUser {
			continue
		}
		if msg.Metadata != nil && msg.Metadata.Ephemeral {
			continue
		}
		if msg.Metadata != nil && msg.Metadata.Kind == protocol.KindSummary {
			continue
		}
		text := strings.TrimSpace(protocol.MessageText(msg))
		if text == "" {
			continue
		}
		out = append(out, text)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func shouldAutoCompact(estimate contextBudgetEstimate, threshold int) bool {
	if threshold <= 0 {
		return false
	}
	if estimate.Breakdown.History > threshold {
		return true
	}
	return estimate.Breakdown.Total > threshold && historyHasCompactableContent(estimate.Breakdown.History, threshold)
}

func historyHasCompactableContent(historyTokens, threshold int) bool {
	if threshold <= 0 || historyTokens <= 0 {
		return false
	}
	if historyTokens > threshold/2 {
		return true
	}
	floor := threshold / 4
	if floor > 12000 {
		floor = 12000
	}
	if floor < 256 {
		floor = 256
	}
	return historyTokens >= floor
}

func appendLimitedToolResultRefs(existing []tools.ToolResultReference, incoming ...tools.ToolResultReference) []tools.ToolResultReference {
	for _, ref := range incoming {
		if len(existing) >= maxContextToolResultReferences {
			break
		}
		if strings.TrimSpace(ref.ToolUseID) == "" && strings.TrimSpace(ref.ArtifactPath) == "" && strings.TrimSpace(ref.SHA256) == "" {
			continue
		}
		existing = append(existing, ref)
	}
	return existing
}

func parseToolResultReference(block protocol.Block) (tools.ToolResultReference, bool) {
	var payload struct {
		Status       string `json:"status"`
		ToolName     string `json:"tool_name"`
		ToolUseID    string `json:"tool_use_id"`
		Bytes        int    `json:"bytes"`
		SHA256       string `json:"sha256"`
		ArtifactPath string `json:"artifact_path"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(block.Content)), &payload); err != nil {
		return tools.ToolResultReference{}, false
	}
	if payload.Status != "tool_result_truncated" && payload.ArtifactPath == "" && payload.SHA256 == "" {
		return tools.ToolResultReference{}, false
	}
	ref := tools.ToolResultReference{
		ToolName:     strings.TrimSpace(payload.ToolName),
		ToolUseID:    strings.TrimSpace(payload.ToolUseID),
		Bytes:        payload.Bytes,
		SHA256:       strings.TrimSpace(payload.SHA256),
		ArtifactPath: strings.TrimSpace(payload.ArtifactPath),
	}
	if ref.ToolUseID == "" {
		ref.ToolUseID = strings.TrimSpace(block.ToolUseID)
	}
	return ref, true
}

func dedupeRepeatedLargeToolResultSummaries(messages []protocol.Message) []protocol.Message {
	if len(messages) == 0 {
		return messages
	}
	seen := make(map[string]struct{})
	var out []protocol.Message
	for msgIdx, msg := range messages {
		for blockIdx, block := range msg.Content {
			if block.Type != protocol.BlockToolResult {
				continue
			}
			ref, ok := parseToolResultReference(block)
			if !ok {
				continue
			}
			key := toolResultReferenceKey(ref)
			if key == "" {
				continue
			}
			if _, exists := seen[key]; exists {
				if out == nil {
					out = protocol.CloneMessages(messages)
				}
				out[msgIdx].Content[blockIdx].Content = modelcontext.SummaryJSON(modelcontext.LargeToolResultSummary{
					Status:       "tool_result_duplicate",
					ToolName:     ref.ToolName,
					ToolUseID:    ref.ToolUseID,
					Bytes:        ref.Bytes,
					SHA256:       ref.SHA256,
					ArtifactPath: ref.ArtifactPath,
					Note:         "Duplicate large tool result summary; use the earlier matching artifact reference for the full output.",
				})
				continue
			}
			seen[key] = struct{}{}
		}
	}
	if out != nil {
		return out
	}
	return messages
}

func toolResultReferenceKey(ref tools.ToolResultReference) string {
	if sha := strings.TrimSpace(ref.SHA256); sha != "" {
		return "sha256:" + sha
	}
	if path := strings.TrimSpace(ref.ArtifactPath); path != "" {
		return "artifact:" + path
	}
	return ""
}

func estimateMessage(msg protocol.Message) int {
	total := 0
	for _, block := range msg.Content {
		switch block.Type {
		case protocol.BlockText:
			total += compress.CountTokens(block.Text)
		case protocol.BlockToolUse:
			total += compress.CountTokens(block.ID)
			total += compress.CountTokens(block.Name)
			total += compress.CountTokens(fmt.Sprintf("%v", block.Input))
		case protocol.BlockToolResult:
			total += compress.CountTokens(block.ToolUseID)
			total += compress.CountTokens(block.Content)
		}
	}
	if msg.Metadata != nil {
		total += compress.CountTokens(string(msg.Metadata.Kind))
		total += compress.CountTokens(msg.Metadata.Transcript)
	}
	return total
}

func containsCompressionReason(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func formatBackgroundNotifications(notifs []background.Notification, now time.Time) string {
	envelopes := make([]message.Envelope, 0, len(notifs))
	for _, notif := range notifs {
		content := fmt.Sprintf("%s: %s", notif.Status, notif.Result)
		if notif.Error != "" {
			content = fmt.Sprintf("%s (error: %s)", content, notif.Error)
		}
		envelopes = append(envelopes, message.NewRuntimeEnvelope(
			message.SourceBackground,
			"",
			notif.TaskID,
			content,
			now,
			map[string]string{"task_id": notif.TaskID, "status": notif.Status, "error": notif.Error},
		))
	}
	return message.FormatEnvelopes("Background task updates", envelopes)
}

// formatBackgroundIdleWarnings renders the watchdog's pending-termination
// notices. It states the deadline and the way out (action=extend), because the
// notice is only useful if the reader can act on it before the grace window
// closes.
func formatBackgroundIdleWarnings(notifs []background.Notification) string {
	var builder strings.Builder
	builder.WriteString("Background tasks about to be terminated for silence (idle timeout):")
	for _, notif := range notifs {
		builder.WriteString("\n- ")
		builder.WriteString(notif.TaskID)
		builder.WriteString(fmt.Sprintf(": running, no output for %ds; terminated in %ds unless extended.", notif.IdleTimeoutSeconds, notif.GraceSeconds))
		builder.WriteString(" If it is legitimately quiet (model loading, long inference without logging), keep it alive with background action=extend task_id=")
		builder.WriteString(notif.TaskID)
		builder.WriteString(". If it is genuinely stuck, do nothing and it will end as timed_out.")
	}
	return builder.String()
}

func formatMemoryLayers(layers memory.ContextLayers) string {
	var builder strings.Builder

	builder.WriteString("Memory context:\n")
	if len(layers.Identity) > 0 {
		builder.WriteString("L0 identity:\n")
		appendMemorySection(&builder, layers.Identity, false)
	}
	if len(layers.Core) > 0 {
		if len(layers.Identity) > 0 {
			builder.WriteString("\n")
		}
		builder.WriteString("Core project memory:\n")
		appendMemorySection(&builder, layers.Core, false)
	}
	if len(layers.Relevant) > 0 {
		if len(layers.Identity) > 0 || len(layers.Core) > 0 {
			builder.WriteString("\n")
		}
		builder.WriteString("Relevant recall for the current request:\n")
		appendMemorySection(&builder, layers.Relevant, true)
	}
	return strings.TrimRight(builder.String(), "\n")
}

const maxRelevantMemoryContentRunes = 800

func appendMemorySection(builder *strings.Builder, memories []memory.RelevantMemory, includeContent bool) {
	for _, mem := range memories {
		builder.WriteString(fmt.Sprintf("- %s [%s] (%s): %s\n", mem.Title, mem.Type, mem.File, mem.Summary))
		if mem.Origin != nil {
			fmt.Fprintf(builder, "  Applicability: %s; observed=%s; valid_until=%s\n", textutil.TruncateRunes(mem.Origin.Applicability, 120), mem.Origin.ObservedAt, mem.Origin.ValidUntil)
		}
		content := textutil.TruncateRunes(strings.TrimSpace(mem.Content), maxRelevantMemoryContentRunes)
		if mem.SourceDocument != "" && (!includeContent || !strings.Contains(content, "Source document: "+mem.SourceDocument)) {
			builder.WriteString(fmt.Sprintf("  Source document: %s\n", mem.SourceDocument))
		}
		if includeContent && content != "" {
			builder.WriteString("  ")
			builder.WriteString(strings.ReplaceAll(content, "\n", "\n  "))
			builder.WriteString("\n")
		}
	}
}
