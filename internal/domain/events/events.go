package events

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
)

// EventType identifies one runtime event category.
type EventType string

const (
	EventUserMessageAccepted      EventType = "user_message_accepted"
	EventAssistantTextDelta       EventType = "assistant_text_delta"
	EventAssistantThinkingDelta   EventType = "assistant_thinking_delta"
	EventAssistantStreamReset     EventType = "assistant_stream_reset"
	EventTurnMetrics              EventType = "turn_metrics"
	EventAssistantMessageComplete EventType = "assistant_message_completed"
	EventModelRequestCompleted    EventType = "model_request_completed"
	EventToolCallStarted          EventType = "tool_call_started"
	EventToolCallFinished         EventType = "tool_call_finished"
	EventTodoListUpdated          EventType = "todo_list_updated"
	EventWarningRaised            EventType = "warning_raised"
	EventErrorRaised              EventType = "error_raised"
	EventCommandCompleted         EventType = "command_completed"
	EventSkillStateChanged        EventType = "skill_state_changed"
	EventHistoryRecallDecision    EventType = "history_recall_decision"
	EventSubagentJobUpdated       EventType = "subagent_job_updated"
	EventRunnerPhaseChanged       EventType = "runner_phase_changed"
	EventMessageInjected          EventType = "message_injected"
	EventAgentIdentityUpdated     EventType = "agent_identity_updated"
	EventSessionRepairStarted     EventType = "session_repair_started"
	EventSessionRepairCompleted   EventType = "session_repair_completed"
	EventSessionRepairFailed      EventType = "session_repair_failed"
	EventSnapshotReady            EventType = "snapshot_ready"
	EventTurnCapabilitiesChanged  EventType = "turn_capabilities_changed"
	EventTurnCompleted            EventType = "turn_completed"
	EventBrowserView              EventType = "browser.view"
	// EventBrowserStep carries one executed browser script primitive (op,
	// target, ok, ms). Separate from browser.view on purpose: view events are
	// page identity (activation/follow), step events are the action stream the
	// panel renders as "what the agent is doing right now".
	EventBrowserStep EventType = "browser.step"
	// Side question (/btw) events. These four types are deliberately NOT
	// recordable (see recordableEvent): a side question is a one-off read of
	// context the session already has, so it must leave no journal entry, never
	// enter the conversation messages, and never reach /context or compaction.
	// They travel on the live session Broadcaster only, tagged with their own
	// side_query_id rather than a turn ID so the chat timeline never renders
	// them as main-conversation output.
	EventSideQueryStarted   EventType = "side_query_started"
	EventSideQueryDelta     EventType = "side_query_delta"
	EventSideQueryCompleted EventType = "side_query_completed"
	EventSideQueryFailed    EventType = "side_query_failed"
)

// Event is the shared runtime event envelope for all frontends.
type Event struct {
	SessionID string    `json:"session_id,omitempty"`
	TurnID    string    `json:"turn_id,omitempty"`
	Type      EventType `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Payload   any       `json:"payload,omitempty"`
	// SideQueryID identifies one /btw side question. It is deliberately NOT a
	// TurnID: a side question has no turn, no turn lock and no journal entry, so
	// reusing turn_id would make every consumer that keys on turns treat it as
	// main-conversation output. Only side_query_* events carry it.
	SideQueryID string `json:"side_query_id,omitempty"`
}

// SideQueryPayload carries the progress of one /btw side question.
//
// One payload type covers all four side_query_* events: they differ by Status
// and by which fields are populated, so a client can render a partial answer
// (Delta), a final one (Completed) or a failure without switching types.
type SideQueryPayload struct {
	SideQueryID string `json:"side_query_id,omitempty"`
	// Question and Answer are bounded by the backend: a side question is
	// transient UI state, not a transcript, so an unbounded echo would be kept
	// alive in every connected client for the rest of the process.
	Question string `json:"question,omitempty"`
	// Delta carries only the newly streamed text; Answer carries the full reply
	// on completion.
	Delta  string `json:"delta,omitempty"`
	Answer string `json:"answer,omitempty"`
	// Status is one of started|delta|completed|failed.
	Status string `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
	// Model reports the model the one-off call used, so the panel can say so
	// without implying the side question changed the session's model.
	Model string `json:"model,omitempty"`
	// SuppressedToolCalls counts tool_use blocks the model wrote that were NOT
	// executed (they were replaced by a "（此项未执行）" note). A non-zero value
	// is the measurement that the no-tool instruction did not fully hold.
	SuppressedToolCalls int   `json:"suppressed_tool_calls,omitempty"`
	DurationMS          int64 `json:"duration_ms,omitempty"`
}

// BrowserViewPayload reports the page an agent's browser tool just operated
// on, so frontends can auto-activate/follow the browser panel.
type BrowserViewPayload struct {
	SessionID string `json:"session_id,omitempty"`
	PageID    string `json:"page_id,omitempty"`
	URL       string `json:"url,omitempty"`
}

// BrowserStepPayload carries one executed browser script primitive so the panel
// can show live progress instead of only the resulting picture.
type BrowserStepPayload struct {
	SessionID string `json:"session_id,omitempty"`
	Index     int    `json:"index"`
	Op        string `json:"op"`
	Target    string `json:"target,omitempty"`
	OK        bool   `json:"ok"`
	MS        int64  `json:"ms"`
	Error     string `json:"error,omitempty"`
}

// MessagePayload carries one accepted inbound message.
type MessagePayload struct {
	Source      string                `json:"source,omitempty"`
	Sender      string                `json:"sender,omitempty"`
	Text        string                `json:"text,omitempty"`
	Attachments []protocol.Attachment `json:"attachments,omitempty"`
	Metadata    map[string]string     `json:"metadata,omitempty"`
}

// Sink receives runtime events.
type Sink interface {
	Emit(Event)
}

// SinkFunc adapts a function into an event sink.
type SinkFunc func(Event)

// Emit dispatches the event to the wrapped function.
func (f SinkFunc) Emit(event Event) {
	if f != nil {
		f(event)
	}
}

// NopSink discards all events.
var NopSink Sink = SinkFunc(func(Event) {})

// TextPayload carries assistant text output.
type TextPayload struct {
	Role string `json:"role,omitempty"`
	Text string `json:"text"`
	// Thinking carries the full accumulated reasoning text for the completed
	// assistant message (populated on assistant_message_completed so timeline
	// detail panels can show the model's reasoning alongside the answer).
	Thinking string `json:"thinking,omitempty"`
}

// ModelRequestPayload records one completed model request with usage and
// timing facts for timeline detail inspection (TTFT / duration / tokens).
type ModelRequestPayload struct {
	Model            string    `json:"model,omitempty"`
	InputTokens      int       `json:"input_tokens,omitempty"`
	OutputTokens     int       `json:"output_tokens,omitempty"`
	CacheReadTokens  int       `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int       `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  int       `json:"reasoning_tokens,omitempty"`
	StartedAt        time.Time `json:"started_at,omitempty"`
	FirstTokenAt     time.Time `json:"first_token_at,omitempty"`
	CompletedAt      time.Time `json:"completed_at,omitempty"`
	DurationMS       int64     `json:"duration_ms,omitempty"`
	TTFTMS           int64     `json:"ttft_ms,omitempty"`
	StopReason       string    `json:"stop_reason,omitempty"`
	Error            string    `json:"error,omitempty"`
}

// ToolCallPayload carries one tool invocation lifecycle event.
type ToolCallPayload struct {
	ExitCode      *int                   `json:"exit_code,omitempty"`
	ID            string                 `json:"id,omitempty"`
	Name          string                 `json:"name"`
	Input         map[string]interface{} `json:"input,omitempty"`
	Output        string                 `json:"output,omitempty"`
	Error         string                 `json:"error,omitempty"`
	ArtifactPaths []string               `json:"artifact_paths,omitempty"`
	Code          string                 `json:"code,omitempty"`
	RecoveryHint  string                 `json:"recovery_hint,omitempty"`
	TimedOut      bool                   `json:"timed_out,omitempty"`
	DurationMS    int64                  `json:"duration_ms,omitempty"`
}

// TodoItemPayload is one item in a runtime todo-list update.
type TodoItemPayload struct {
	ID         int    `json:"id,omitempty"`
	Content    string `json:"content"`
	Status     string `json:"status"`
	ActiveForm string `json:"active_form,omitempty"`
}

// TodoListPayload carries a structured todo-list update for frontends.
type TodoListPayload struct {
	Items            []TodoItemPayload `json:"items,omitempty"`
	Total            int               `json:"total"`
	Completed        int               `json:"completed"`
	InProgress       int               `json:"in_progress"`
	Pending          int               `json:"pending"`
	SourceToolCallID string            `json:"source_tool_call_id,omitempty"`
	SourceToolName   string            `json:"source_tool_name,omitempty"`
}

// NoticePayload carries warning or error text.
type NoticePayload struct {
	Message      string `json:"message"`
	Code         string `json:"code,omitempty"`
	ActorKind    string `json:"actor_kind,omitempty"`
	ActorID      string `json:"actor_id,omitempty"`
	Iteration    int    `json:"iteration,omitempty"`
	MaxTurns     int    `json:"max_turns,omitempty"`
	RecoveryHint string `json:"recovery_hint,omitempty"`
}

// SessionRepairPayload summarizes one deterministic session state repair pass.
type SessionRepairPayload struct {
	Status    string `json:"status,omitempty"`
	Code      string `json:"code,omitempty"`
	Findings  int    `json:"findings,omitempty"`
	Actions   int    `json:"actions,omitempty"`
	BackupDir string `json:"backup_dir,omitempty"`
	Message   string `json:"message,omitempty"`
}

// CommandPayload carries a completed command result.
type CommandPayload struct {
	Name               string `json:"name"`
	Output             string `json:"output,omitempty"`
	ArtifactPath       string `json:"artifact_path,omitempty"`
	RefreshSnapshot    bool   `json:"refresh_snapshot,omitempty"`
	DispatchMode       string `json:"dispatch_mode,omitempty"`
	DispatchInvocation string `json:"dispatch_invocation,omitempty"`
	DispatchStatus     string `json:"dispatch_status,omitempty"`
	DispatchError      string `json:"dispatch_error,omitempty"`
	DispatchedTurnID   string `json:"dispatched_turn_id,omitempty"`
	DispatchedJobID    string `json:"dispatched_job_id,omitempty"`
	Error              string `json:"error,omitempty"`
}

// SkillPayload carries one skill lifecycle change.
type SkillPayload struct {
	Action             string   `json:"action"`
	ID                 string   `json:"id,omitempty"`
	Name               string   `json:"name,omitempty"`
	Source             string   `json:"source,omitempty"`
	Sections           []string `json:"sections,omitempty"`
	RecommendedBundles []string `json:"recommended_bundles,omitempty"`
}

// HistoryRecallPayload carries one policy evaluation for history_search exposure.
type HistoryRecallPayload struct {
	AllowTool        bool     `json:"allow_tool"`
	Automatic        bool     `json:"automatic"`
	ExplicitRequest  bool     `json:"explicit_request"`
	RecommendedScope string   `json:"recommended_scope,omitempty"`
	Score            int      `json:"score"`
	Reasons          []string `json:"reasons,omitempty"`
}

// SubagentJobPayload carries one durable subagent progress update.
type SubagentJobPayload struct {
	JobID             string    `json:"job_id"`
	ParentTurnID      string    `json:"parent_turn_id,omitempty"`
	Sequence          int       `json:"sequence,omitempty"`
	Objective         string    `json:"objective,omitempty"`
	DisplayTitle      string    `json:"display_title,omitempty"`
	IdentityID        string    `json:"identity_id,omitempty"`
	WorkerID          string    `json:"worker_id,omitempty"`
	SourceBranchID    string    `json:"source_branch_id,omitempty"`
	SourceNodeID      string    `json:"source_node_id,omitempty"`
	WorkerBranchID    string    `json:"worker_branch_id,omitempty"`
	AgentType         string    `json:"agent_type,omitempty"`
	RoleID            string    `json:"role_id,omitempty"`
	RoleName          string    `json:"role_name,omitempty"`
	PackageName       string    `json:"package_name,omitempty"`
	Status            string    `json:"status,omitempty"`
	Phase             string    `json:"phase,omitempty"`
	Message           string    `json:"message,omitempty"`
	ToolID            string    `json:"tool_id,omitempty"`
	ToolName          string    `json:"tool_name,omitempty"`
	Error             string    `json:"error,omitempty"`
	Result            string    `json:"result,omitempty"`
	ToolNames         []string  `json:"tool_names,omitempty"`
	CapabilitySummary []string  `json:"capability_summary,omitempty"`
	ModelHint         string    `json:"model_hint,omitempty"`
	BudgetHint        string    `json:"budget_hint,omitempty"`
	MaxTurns          int       `json:"max_turns,omitempty"`
	ModelRequestCount int       `json:"model_request_count,omitempty"`
	ToolCallCount     int       `json:"tool_call_count,omitempty"`
	LastRunnerPhase   string    `json:"last_runner_phase,omitempty"`
	LastIteration     int       `json:"last_iteration,omitempty"`
	LastRecoveryHint  string    `json:"last_recovery_hint,omitempty"`
	WriteScope        []string  `json:"write_scope,omitempty"`
	SandboxID         string    `json:"sandbox_id,omitempty"`
	WorktreeDir       string    `json:"worktree_dir,omitempty"`
	Isolation         string    `json:"isolation,omitempty"`
	WorkspaceOrigin   string    `json:"workspace_origin,omitempty"`
	GitBranch         string    `json:"git_branch,omitempty"`
	CleanupState      string    `json:"cleanup_state,omitempty"`
	MergeStatus       string    `json:"merge_status,omitempty"`
	ScopeLabel        string    `json:"scope_label,omitempty"`
	UpdatedAt         time.Time `json:"updated_at,omitempty"`
}

// RunnerPhasePayload carries shared runner phase state for main agents,
// subagents, and workflow nodes.
type RunnerPhasePayload struct {
	RunnerID     string `json:"runner_id,omitempty"`
	ActorKind    string `json:"actor_kind,omitempty"`
	ActorID      string `json:"actor_id,omitempty"`
	Objective    string `json:"objective,omitempty"`
	DisplayTitle string `json:"display_title,omitempty"`
	Phase        string `json:"phase"`
	Iteration    int    `json:"iteration,omitempty"`
	MaxTurns     int    `json:"max_turns,omitempty"`
	Model        string `json:"model,omitempty"`
	Message      string `json:"message,omitempty"`
	ToolID       string `json:"tool_id,omitempty"`
	ToolName     string `json:"tool_name,omitempty"`
	RecoveryHint string `json:"recovery_hint,omitempty"`
	ScopeLabel   string `json:"scope_label,omitempty"`

	ContinueAnswer bool `json:"continue_answer,omitempty"`
}

// MessageInjectedPayload records user follow-up messages that were folded into
// an already-running turn.
type MessageInjectedPayload struct {
	Count          int    `json:"count"`
	Mode           string `json:"mode,omitempty"`
	Remaining      int    `json:"remaining,omitempty"`
	InjectionCycle int    `json:"injection_cycle,omitempty"`
	Summary        string `json:"summary,omitempty"`
}

// AgentIdentityPayload announces one agent identity/manifest update.
type AgentIdentityPayload struct {
	ID                string            `json:"id"`
	Name              string            `json:"name,omitempty"`
	Kind              string            `json:"kind,omitempty"`
	Role              string            `json:"role,omitempty"`
	ParentID          string            `json:"parent_id,omitempty"`
	SessionID         string            `json:"session_id,omitempty"`
	Source            string            `json:"source,omitempty"`
	CapabilitySummary []string          `json:"capability_summary,omitempty"`
	ModelHint         string            `json:"model_hint,omitempty"`
	BudgetHint        string            `json:"budget_hint,omitempty"`
	Display           map[string]string `json:"display,omitempty"`
	LastActivityAt    time.Time         `json:"last_activity_at,omitempty"`
}

// SnapshotPayload announces a fresh snapshot.
type SnapshotPayload struct {
	UpdatedAt           time.Time `json:"updated_at"`
	Running             bool      `json:"running"`
	Compacted           bool      `json:"compacted,omitempty"`
	CompressionReasons  []string  `json:"compression_reasons,omitempty"`
	TokenEstimateBefore int       `json:"token_estimate_before,omitempty"`
	TokenEstimateAfter  int       `json:"token_estimate_after,omitempty"`
	CompactionMode      string    `json:"compaction_mode,omitempty"`
	CompactionLatencyMS int64     `json:"compaction_latency_ms,omitempty"`
	TranscriptRef       string    `json:"transcript_ref,omitempty"`
}

// TurnPayload summarizes one completed turn.
type TurnPayload struct {
	Status   string        `json:"status"`
	Delivery *TurnDelivery `json:"delivery,omitempty"`
}

// TurnDelivery is the user-facing result of a completed or paused turn.
type TurnDelivery struct {
	ID               string                 `json:"id"`
	Text             string                 `json:"text,omitempty"`
	AttachmentIDs    []string               `json:"attachment_ids,omitempty"`
	References       []protocol.DeliveryRef `json:"references,omitempty"`
	PendingRequestID string                 `json:"pending_request_id,omitempty"`
	Failure          string                 `json:"failure,omitempty"`
}

// Broadcaster fans runtime events out to multiple sinks.
type Broadcaster struct {
	mu     sync.RWMutex
	nextID atomic.Uint64
	sinks  map[uint64]Sink
}

// NewBroadcaster creates a new broadcaster.
func NewBroadcaster() *Broadcaster {
	return &Broadcaster{sinks: make(map[uint64]Sink)}
}

// Emit delivers the event to all current sinks.
func (b *Broadcaster) Emit(event Event) {
	if b == nil {
		return
	}

	b.mu.RLock()
	sinks := make([]Sink, 0, len(b.sinks))
	for _, sink := range b.sinks {
		sinks = append(sinks, sink)
	}
	b.mu.RUnlock()

	for _, sink := range sinks {
		if sink != nil {
			sink.Emit(event)
		}
	}
}

// Attach registers one sink and returns an unsubscribe function.
func (b *Broadcaster) Attach(sink Sink) func() {
	if b == nil || sink == nil {
		return func() {}
	}

	id := b.nextID.Add(1)
	b.mu.Lock()
	b.sinks[id] = sink
	b.mu.Unlock()

	return func() {
		b.mu.Lock()
		delete(b.sinks, id)
		b.mu.Unlock()
	}
}

// Subscribe keeps the sink attached until ctx is canceled.
func (b *Broadcaster) Subscribe(ctx context.Context, sink Sink) error {
	unsubscribe := b.Attach(sink)
	defer unsubscribe()

	<-ctx.Done()
	return ctx.Err()
}
