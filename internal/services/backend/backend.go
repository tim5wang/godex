// godex-feature: session-runtime
// 共享 Session Runtime：CLI/TUI/Web/HTTP/IM 入口共用 session、timeline、attachment、
// permission 与 memory；会话持久化与多入口一致性。
// 入口：godex ask/command/serve、/sessions/* API
// 文档：docs/user-guide.md、docs/feature-implementation-matrix.md
package backend

import (
	"context"
	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/insights"
	"github.com/tim5wang/godex/internal/core/mcp"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/teammate"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/domain/task"
	"github.com/tim5wang/godex/internal/domain/todo"
	"github.com/tim5wang/godex/internal/platform/processlock"
	"github.com/tim5wang/godex/internal/pluginrt"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/commands"
	"github.com/tim5wang/godex/internal/services/workattention"
	"github.com/tim5wang/godex/internal/services/workemployee"
	"github.com/tim5wang/godex/internal/sessiongraph"
	"github.com/tim5wang/godex/internal/sessionstore"
	"github.com/tim5wang/godex/internal/toolruntime"
	"github.com/tim5wang/godex/internal/tools"
	"io"
	"sync"
	"time"
)

const (
	manifestFileName      = "manifest.json"
	stateFileName         = "state.json"
	timelineFileName      = "timeline.json"
	eventJournalFileName  = "events.jsonl"
	turnsFileName         = "turns.json"
	turnQueueFileName     = "turn_queue.json"
	securityAuditFileName = "security/audit.jsonl"
	attachmentsDir        = "attachments"
	// MaxTimelineEvents bounds the in-memory timeline recorder (and the root
	// timeline file snapshot). ACP/tool-heavy turns emit dozens of events per
	// turn, so a small window evicts earlier turns' assistant_text/node events
	// and re-entry loses the ordering between text and tool logs. 1000 keeps
	// several multi-tool turns while staying cheap to persist on every emit.
	MaxTimelineEvents                 = 1000
	snapshotTimelineLimit             = 200
	snapshotTurnLimit                 = 20
	persistedTurnLimit                = 200
	sessionProjectDirMetadataKey      = "project_dir"
	sessionRequestedSkillsMetadataKey = "requested_skills"
	sessionExecutionModeMetadataKey   = "exec_mode"
	sessionGraphBranchMetadataKey     = "session_graph_branch_id"
	sessionGraphNodeMetadataKey       = "session_graph_node_id"
	taskboardCardIDMetadataKey        = "taskboard_card_id"
	taskboardTitleMetadataKey         = "taskboard_title"
	latestSessionFileName             = "latest-session"
)

var maxAttachmentBytes int64 = 128 << 20

// MaxAttachmentUploadBytes returns the per-attachment hard cap enforced by the backend.
func MaxAttachmentUploadBytes() int64 {
	if maxAttachmentBytes <= 0 {
		return 128 << 20
	}
	return maxAttachmentBytes
}

// SessionLocator identifies one frontend-facing session namespace.
type SessionLocator struct {
	Channel  string            `json:"channel"`
	Key      string            `json:"key,omitempty"`
	UserID   string            `json:"user_id,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
	// SkipLatestSessionLookup selects this exact key without consulting the
	// process-wide latest-session pointer. It is consumed by OpenSession.
	SkipLatestSessionLookup bool `json:"-"`
}

// SessionRef identifies a session on its owner node. The node is assigned by
// the backend. Tenant and user authorization come from the request context.
type SessionRef struct {
	OwnerNodeID string `json:"owner_node_id"`
	SessionID   string `json:"session_id"`
}

// SessionManifest is the persisted session metadata file.
type SessionManifest struct {
	MemoryOwner            memory.Owner        `json:"memory_owner,omitempty"`
	OwnerNodeID            string              `json:"owner_node_id,omitempty"`
	SessionID              string              `json:"session_id"`
	Locator                SessionLocator      `json:"locator"`
	Identity               agent.AgentIdentity `json:"identity,omitempty"`
	Title                  string              `json:"title,omitempty"`
	ModelProfileID         string              `json:"model_profile_id,omitempty"`
	ReasoningEffort        string              `json:"reasoning_effort,omitempty"`
	AcpModel               string              `json:"acp_model,omitempty"`
	AcpReasoningEffort     string              `json:"acp_reasoning_effort,omitempty"`
	AcpHarnessID           string              `json:"acp_harness_id,omitempty"`
	AcpSessionID           string              `json:"acp_session_id,omitempty"`
	LastAcpSessionID       string              `json:"last_acp_session_id,omitempty"`
	ParentSessionID        string              `json:"parent_session_id,omitempty"`
	ForkedFromTurnID       string              `json:"forked_from_turn_id,omitempty"`
	ForkedFromMessageIndex *int                `json:"forked_from_message_index,omitempty"`
	BranchTitle            string              `json:"branch_title,omitempty"`
	StateDigest            string              `json:"state_digest"`
	CreatedAt              time.Time           `json:"created_at"`
	UpdatedAt              time.Time           `json:"updated_at"`
	LastActivityAt         time.Time           `json:"last_activity_at"`
}

// TimelinePageRequest selects a durable, paged slice of one session timeline.
type TimelinePageRequest struct {
	Limit  int
	Cursor string
	Types  []string
	Query  string
	JobID  string
	TurnID string
}

// TimelinePage returns timeline items newest-first with an offset cursor.
type TimelinePage struct {
	Items      []events.Event `json:"items"`
	NextCursor string         `json:"next_cursor,omitempty"`
	HasMore    bool           `json:"has_more"`
	Total      int            `json:"total"`
}

type sessionCheckpointPointer struct {
	Current   string    `json:"current"`
	CreatedAt time.Time `json:"created_at"`
}

type sessionCheckpointSnapshot struct {
	Manifest *SessionManifest
	State    *agent.SessionState
	Timeline []events.Event
	Turns    []TurnRecord
	Queue    []QueuedTurn
}

// SessionListFilter narrows ListSessions results.
type SessionListFilter struct {
	Channel string
}

// ListedSession is the lightweight session list item returned to frontends.
type ListedSession struct {
	SessionID              string         `json:"session_id"`
	Locator                SessionLocator `json:"locator"`
	Title                  string         `json:"title,omitempty"`
	ModelProfileID         string         `json:"model_profile_id,omitempty"`
	ReasoningEffort        string         `json:"reasoning_effort,omitempty"`
	ParentSessionID        string         `json:"parent_session_id,omitempty"`
	ForkedFromTurnID       string         `json:"forked_from_turn_id,omitempty"`
	ForkedFromMessageIndex *int           `json:"forked_from_message_index,omitempty"`
	BranchTitle            string         `json:"branch_title,omitempty"`
	CreatedAt              time.Time      `json:"created_at"`
	UpdatedAt              time.Time      `json:"updated_at"`
	LastActivityAt         time.Time      `json:"last_activity_at"`
	Running                bool           `json:"running,omitempty"`
}

// OpenedSession describes one opened or resumed session.
type OpenedSession struct {
	SessionID              string         `json:"session_id"`
	Ref                    *SessionRef    `json:"ref,omitempty"`
	Locator                SessionLocator `json:"locator"`
	ModelProfileID         string         `json:"model_profile_id,omitempty"`
	ReasoningEffort        string         `json:"reasoning_effort,omitempty"`
	ParentSessionID        string         `json:"parent_session_id,omitempty"`
	ForkedFromTurnID       string         `json:"forked_from_turn_id,omitempty"`
	ForkedFromMessageIndex *int           `json:"forked_from_message_index,omitempty"`
	BranchTitle            string         `json:"branch_title,omitempty"`
	CreatedAt              time.Time      `json:"created_at"`
	UpdatedAt              time.Time      `json:"updated_at"`
}

// ModelProfile describes one selectable model profile for HTTP/UI callers.
type ModelProfile struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	// ProviderName is the human-readable provider display name resolved from the
	// configured LLM provider (fallback: provider ID, then protocol type). UI
	// model pickers group profiles by this value.
	ProviderName      string `json:"provider_name,omitempty"`
	Model             string `json:"model"`
	BaseURL           string `json:"base_url"`
	MaxTokens         int    `json:"max_tokens"`
	TimeoutSeconds    int    `json:"timeout_seconds"`
	SupportsStreaming bool   `json:"supports_streaming"`
	SupportsVision    bool   `json:"supports_vision"`
	ReasoningEffort   string `json:"reasoning_effort,omitempty"`
	Default           bool   `json:"default,omitempty"`
	Selected          bool   `json:"selected,omitempty"`
}

// ModelsView is returned by GET /models.
type ModelsView struct {
	DefaultProfileID string `json:"default_profile_id"`
	SessionProfileID string `json:"session_profile_id,omitempty"`
	ReasoningEffort  string `json:"reasoning_effort,omitempty"`
	// AcpModel is the session's ACP model override (raw ACP model id) when the
	// session routes turns to an external ACP agent; empty otherwise.
	AcpModel string `json:"acp_model,omitempty"`
	// AcpReasoningEffort is the session's ACP reasoning-effort override (raw
	// ACP config value, e.g. "high") when the session routes turns to an
	// external ACP agent; empty otherwise.
	AcpReasoningEffort string         `json:"acp_reasoning_effort,omitempty"`
	Profiles           []ModelProfile `json:"profiles"`
}

// SubmitResult summarizes one submitted user turn.
type SubmitResult struct {
	SessionID        string    `json:"session_id"`
	TurnID           string    `json:"turn_id"`
	RetryOf          string    `json:"retry_of,omitempty"`
	Completed        bool      `json:"completed"`
	Status           string    `json:"status,omitempty"`
	PendingApproval  bool      `json:"pending_approval,omitempty"`
	PendingRequestID string    `json:"pending_request_id,omitempty"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// AttachmentUpload is one inbound attachment stream to persist into a session.
type AttachmentUpload struct {
	Name     string
	MIMEType string
	Reader   io.Reader
}

// Snapshot is the unified frontend view of one session.
type Snapshot struct {
	SessionID               string                    `json:"session_id"`
	Locator                 SessionLocator            `json:"locator"`
	Messages                []protocol.Message        `json:"messages"`
	DisplayMessages         []protocol.Message        `json:"display_messages,omitempty"`
	Tasks                   []*task.FileTask          `json:"tasks"`
	Todos                   []todo.Item               `json:"todos"`
	Team                    []*teammate.Teammate      `json:"team"`
	ActiveSkills            []string                  `json:"active_skills"`
	ToolCatalog             tools.ToolCatalog         `json:"tool_catalog"`
	PendingPermissions      []tools.PendingPermission `json:"pending_permissions,omitempty"`
	ActivePermissionBlocker *PermissionBlocker        `json:"active_permission_blocker,omitempty"`
	Timeline                []events.Event            `json:"timeline,omitempty"`
	Turns                   []TurnRecord              `json:"turns,omitempty"`
	Running                 bool                      `json:"running"`
	ActiveTurnID            string                    `json:"active_turn_id,omitempty"`
	ActivePhase             string                    `json:"active_phase,omitempty"`
	Identity                agent.AgentIdentity       `json:"identity,omitempty"`
	ModelProfileID          string                    `json:"model_profile_id,omitempty"`
	ReasoningEffort         string                    `json:"reasoning_effort,omitempty"`
	HarnessIDs              []string                  `json:"harness_ids,omitempty"`
	QueuedTurns             []QueuedTurn              `json:"queued_turns,omitempty"`
	UpdatedAt               time.Time                 `json:"updated_at"`
}

// PermissionBlocker is the frontend-facing current approval blocker for one session.
type PermissionBlocker struct {
	RequestID string                 `json:"request_id"`
	Status    tools.PermissionStatus `json:"status"`
	TurnID    string                 `json:"turn_id,omitempty"`
	Intent    string                 `json:"intent,omitempty"`
	Risk      string                 `json:"risk,omitempty"`
	Expiry    string                 `json:"expiry,omitempty"`
	ToolName  string                 `json:"tool_name,omitempty"`
	Action    string                 `json:"action,omitempty"`
	Command   string                 `json:"command,omitempty"`
	Paths     []string               `json:"paths,omitempty"`
	Source    string                 `json:"source,omitempty"`
	Sender    string                 `json:"sender,omitempty"`
	CreatedAt time.Time              `json:"created_at,omitempty"`
	ExpiresAt time.Time              `json:"expires_at,omitempty"`
}

// CancelTurnResult summarizes a requested turn cancellation.
type CancelTurnResult struct {
	SessionID string    `json:"session_id"`
	TurnID    string    `json:"turn_id"`
	Status    string    `json:"status"`
	UpdatedAt time.Time `json:"updated_at"`
}

// CancelQueuedTurnResult summarizes a queued-turn cancellation and carries the
// original text/attachments so clients can offer edit-and-resend.
type CancelQueuedTurnResult struct {
	SessionID   string                  `json:"session_id"`
	TurnID      string                  `json:"turn_id"`
	Status      string                  `json:"status"`
	UpdatedAt   time.Time               `json:"updated_at"`
	Text        string                  `json:"text,omitempty"`
	Attachments []message.AttachmentRef `json:"attachments,omitempty"`
}

// TurnRecord is the persisted lifecycle state for one user turn.
type TurnRecord struct {
	MemoryVerification    *memoryVerificationGrant `json:"memory_verification,omitempty"`
	ID                    string                   `json:"id"`
	Status                string                   `json:"status"`
	Source                string                   `json:"source,omitempty"`
	Sender                string                   `json:"sender,omitempty"`
	Summary               string                   `json:"summary,omitempty"`
	StartedAt             time.Time                `json:"started_at"`
	UpdatedAt             time.Time                `json:"updated_at"`
	CompletedAt           *time.Time               `json:"completed_at,omitempty"`
	PendingRequestID      string                   `json:"pending_request_id,omitempty"`
	BlockedByPermissionID string                   `json:"blocked_by_permission_id,omitempty"`
	PermissionStatus      tools.PermissionStatus   `json:"permission_status,omitempty"`
	Error                 string                   `json:"error,omitempty"`
	RetryOf               string                   `json:"retry_of,omitempty"`
	CanRetry              bool                     `json:"can_retry,omitempty"`
	CanResume             bool                     `json:"can_resume,omitempty"`
	ResumeAvailable       bool                     `json:"resume_available,omitempty"`
	RecoveryHint          string                   `json:"recovery_hint,omitempty"`
	Phase                 string                   `json:"phase,omitempty"`
	InjectionCount        int                      `json:"injection_count,omitempty"`
	LastToolName          string                   `json:"last_tool_name,omitempty"`

	Capabilities    *toolruntime.TaskCapabilitySummary `json:"capabilities,omitempty"`
	Delivery        *events.TurnDelivery               `json:"delivery,omitempty"`
	EmployeeOutcome *workemployee.Outcome              `json:"employee_outcome,omitempty"`
	AutoResume      automaticResumeState               `json:"auto_resume,omitempty"`

	PriorMessageCount int                `json:"prior_message_count,omitempty"`
	Envelope          *message.Envelope  `json:"envelope,omitempty"`
	Injections        []message.Envelope `json:"injections,omitempty"`
}

// QueueMode controls how a message submitted during an active turn is handled.
type QueueMode string

const (
	QueueModeFollowUp QueueMode = "follow_up"
	QueueModeSteering QueueMode = "steering"
)

// QueuedTurn is one persisted queued user turn.
type QueuedTurn struct {
	ID        string           `json:"id"`
	Mode      QueueMode        `json:"mode"`
	Status    string           `json:"status"`
	Source    string           `json:"source,omitempty"`
	Sender    string           `json:"sender,omitempty"`
	Summary   string           `json:"summary,omitempty"`
	CreatedAt time.Time        `json:"created_at"`
	UpdatedAt time.Time        `json:"updated_at"`
	Envelope  message.Envelope `json:"envelope,omitempty"`
}

// SubmitOptions controls queued submission behavior.
type SubmitOptions struct {
	QueueMode QueueMode
}

// ForkRequest describes a linked session fork operation.
type ForkRequest struct {
	TurnID       string `json:"turn_id,omitempty"`
	MessageIndex *int   `json:"message_index,omitempty"`
	Title        string `json:"title,omitempty"`
}

// Service is the persistent multi-entrypoint runtime backend.
type Service struct {
	cfg      *config.Config
	shared   *agent.SharedDependencies
	commands *commands.Service
	analyze  func(insights.Input) (*insights.Report, error)
	now      func() time.Time

	mu sync.Mutex
	// configMu excludes config replacement during session construction, without
	// holding the session-map mutex across disk I/O or runtime initialization.
	configMu sync.RWMutex
	sessions map[string]*sessionState
	loading  map[string]*sessionLoad
	deleting map[string]bool
	store    sessionstore.Store
	storeErr error

	sessionNodeOnce sync.Once
	sessionNodeID   string

	workContextOnce     sync.Once
	workContextStore    *workcontext.Store
	workContextErr      error
	workContextBridgeMu sync.Mutex
	workContextOpener   func(string) (*workcontext.Store, error)
	attentionRT         *workattention.Runtime
	employeeMu          sync.Mutex
	dreamMu             sync.Mutex
	dreamCtx            context.Context
	dreamCancel         context.CancelFunc
	dreamLoopCancel     context.CancelFunc
	dreamClosing        bool
	dreamWG             sync.WaitGroup
	dreamLoopWG         sync.WaitGroup
	dreamOrganize       func(context.Context, string, string) (string, error)

	extractionWorkers map[string]bool // guarded by dreamMu
	memoryExtract     func(context.Context, string, string) (string, error)

	// Attention sweep: records delegated-card progress as events even when nobody
	// is looking at the desktop, and pushes the subset that needs a human. The
	// notifier is optional so a center without Web Push still gets the inbox.

	flowRunsMu sync.Mutex
	flowRuns   map[agent.FlowRunRef]struct{}

	// sideQueries retains in-flight and just-finished /btw side questions for
	// this process only. Nothing here is persisted: a side question leaves no
	// journal entry, so the store exists purely so a reconnecting client can
	// re-fetch an answer it already had an id for.
	sideQueries sideQueryRegistry

	flowReconcilerMu     sync.Mutex
	flowReconcilerCancel context.CancelFunc
	flowReconcilerDone   chan struct{}
	flowSessionScheduler *flowSessionScheduler
	flowSessionStateLock *processlock.Lock
	flowSessionStopping  bool
}

type sessionLockContextKey struct{}

type sessionLoad struct {
	done    chan struct{}
	session *sessionState
	err     error
}

type sessionState struct {
	memoryOwner            memory.Owner
	ownerNodeID            string
	workContextScope       workcontext.Scope
	workContextID          string
	id                     string
	locator                SessionLocator
	title                  string
	agent                  *agent.Agent
	events                 *events.Broadcaster
	gate                   chan struct{}
	createdAt              time.Time
	updatedAt              time.Time
	lastActive             time.Time
	modelProfileID         string
	reasoningEffort        string
	acpModel               string
	acpReasoningEffort     string
	acpHarnessID           string
	acpSessionID           string
	lastAcpSessionID       string
	parentSessionID        string
	forkedFromTurnID       string
	forkedFromMessageIndex *int
	branchTitle            string
	identity               agent.AgentIdentity
	graph                  *sessiongraph.SessionGraph
	turnCounter            uint64

	mu                 sync.RWMutex
	running            bool
	timeline           *events.Recorder
	journal            *sessionEventBatcher
	active             *activeTurn
	memoryVerification *memoryVerificationRuntime
	// stopping refuses new work while the runtime drains (see drain.go).
	stopping bool
	// bgCount counts detached writers that are not turns (the title generator).
	// Drain has to wait for these too, because they write files after the turn ends.
	bgCount int
	// bgCtx is the parent of detached writers' contexts. A drain cancels it so such a
	// writer returns promptly instead of spending its own (longer) timeout first.
	// Dropped after a drain so a stopped-then-started service works.
	bgCtx    context.Context
	bgCancel context.CancelCauseFunc
	// idle is a lazily created condition for "this session has gone quiet". Lazily,
	// because it must cover every session constructor without threading a change
	// through the struct literals in load.go and session.go.
	idle *sync.Cond

	timelineMu sync.Mutex
	turnsMu    sync.RWMutex
	turns      []TurnRecord
	queueMu    sync.RWMutex
	queue      []QueuedTurn

	capabilityRun turnCapabilityRun // guarded by turnsMu
	turnsWriteMu  sync.Mutex        // orders checkpoints and direct turn writes
	storeSyncMu   sync.Mutex        // orders SQLite snapshot reads and writes
}

type activeTurn struct {
	id        string
	cancel    context.CancelCauseFunc
	startedAt time.Time
	phase     string
}

// EventReplayOptions controls which recorded events are replayed when a client
// reconnects to a session event stream.
type EventReplayOptions struct {
	// ActiveOnly replays only the current active turn's events.
	ActiveOnly bool
	// TurnID, when non-empty, replays only events belonging to that turn.
	// It takes precedence over ActiveOnly.
	TurnID string
	Limit  int
	// After resumes strictly after this cursor in the retained replay window.
	After ReplayCursor
}

type persistentTimelineSink struct {
	service *Service
	session *sessionState
}

func (s persistentTimelineSink) Emit(event events.Event) {
	if s.session == nil || s.session.timeline == nil {
		return
	}
	s.session.timeline.Emit(event)
	if !events.RecordableEvent(event) {
		return
	}
	if event.Type == events.EventAssistantThinkingDelta {
		// Thinking deltas live in the in-memory Recorder only: the final
		// assistant message carries the consolidated reasoning, and per-delta
		// journaling is what grew events.jsonl to tens of MB in long turns.
		return
	}
	s.session.journal.Add(event)
}

type artifactCollector struct {
	mu    sync.Mutex
	paths []string
}

func (c *artifactCollector) Emit(event events.Event) {
	if event.Type != events.EventToolCallFinished {
		return
	}
	payload, ok := event.Payload.(events.ToolCallPayload)
	if !ok || len(payload.ArtifactPaths) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.paths = append(c.paths, payload.ArtifactPaths...)
}

func (c *artifactCollector) Paths() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.paths...)
}

// NewService creates the shared persistent runtime backend.
func NewService(cfg *config.Config, shared *agent.SharedDependencies, commandService *commands.Service) *Service {
	if shared == nil {
		shared = agent.NewSharedDependencies(cfg)
	}
	if commandService == nil {
		commandService = commands.NewService(cfg)
	}
	service := &Service{
		cfg:      cfg,
		shared:   shared,
		commands: commandService,
		analyze: func(input insights.Input) (*insights.Report, error) {
			return insights.NewAnalyzer(cfg.TranscriptsDir, cfg.MemoryDir).Analyze(input)
		},
		now:      time.Now,
		sessions: make(map[string]*sessionState),
		flowRuns: make(map[agent.FlowRunRef]struct{}),
	}
	service.store, service.storeErr = newSessionStore(cfg)
	// Repair only sessions that fail to open. Full-store repair remains an
	// explicit maintenance operation, never a prerequisite for a CLI first frame.
	service.recoverQueuedSessions()
	service.wireSlashCommandHandlers()
	// Wire browser.view notifications into the session event stream so the Web
	// UI can auto-activate/follow the Browser panel when the agent drives the
	// browser tool. The notifier survives ApplyConfig rebuilds (the shared
	// dependency set re-applies it to the fresh BrowserService).
	if b := service.BrowserService(); b != nil {
		shared.SetBrowserViewNotifier(service.emitBrowserView)
		// browser.step carries each executed script primitive so the panel can
		// show a live action log instead of only the resulting picture.
		shared.SetBrowserStepNotifier(service.emitBrowserStep)
	}
	// One-time startup sweep: flip any longtask run records left "running"
	// by a crashed process to "interrupted" so they can be resumed via
	// --resume-run-id. Idempotent (guarded by sync.Once inside shared).
	shared.ResumeLongTasksAfterRestart()
	// Route finished background tasks back into the conversation that started
	// them. Without this a task that outlives its turn only surfaces on the next
	// unrelated turn, so an idle session parked the result until the user typed.
	if bgMgr := shared.BackgroundManager(); bgMgr != nil {
		bgMgr.SetCompletionHandler(service.handleBackgroundCompletion)
		// A task one grace window away from being killed has to reach its owner
		// while the process is still alive, otherwise "extend it" arrives after
		// the kill and there is nothing left to take over.
		bgMgr.SetIdleWarningHandler(service.handleBackgroundIdleWarning)
	}
	return service
}

// MCPManager returns the workspace-scoped MCP registry manager used for MCP
// lifecycle management (list/upsert/delete/test), or nil if unavailable. It
// delegates to the shared dependencies so the HTTP API can manage the MCP
// server registry without opening a session.
func (s *Service) MCPManager() *mcp.Manager {
	if s == nil || s.shared == nil {
		return nil
	}
	return s.shared.MCPManager()
}

// BrowserService returns the workspace-scoped browser automation service used
// by all sessions (frame streams, browser.view events), or nil if unavailable.
func (s *Service) BrowserService() *tools.BrowserService {
	if s == nil || s.shared == nil {
		return nil
	}
	return s.shared.BrowserService()
}

// emitBrowserView routes a browser.view notification into the owning session's
// event stream. Unknown sessions are ignored (the browser tool may run from a
// context that is not a backend session, e.g. TUI).
func (s *Service) emitBrowserView(sessionID, pageID, url string) {
	if s == nil || sessionID == "" {
		return
	}
	session, err := s.requireSession(sessionID)
	if err != nil {
		return
	}
	session.events.Emit(events.Event{
		SessionID: sessionID,
		Type:      events.EventBrowserView,
		Timestamp: time.Now(),
		Payload:   events.BrowserViewPayload{SessionID: sessionID, PageID: pageID, URL: url},
	})
}

// emitBrowserStep routes one executed browser script primitive into the owning
// session's event stream. The Browser panel renders these as a live action log;
// unknown sessions are ignored like emitBrowserView.
func (s *Service) emitBrowserStep(sessionID string, step tools.BrowserStep) {
	if s == nil || sessionID == "" {
		return
	}
	session, err := s.requireSession(sessionID)
	if err != nil {
		return
	}
	session.events.Emit(events.Event{
		SessionID: sessionID,
		Type:      events.EventBrowserStep,
		Timestamp: time.Now(),
		Payload: events.BrowserStepPayload{
			SessionID: sessionID,
			Index:     step.Index,
			Op:        step.Op,
			Target:    step.Target,
			OK:        step.OK,
			MS:        step.MS,
			Error:     step.Error,
		},
	})
}

// PluginManager exposes the shared plugin kernel for HTTP assembly (plugin
// route mounting and activation), or nil if unavailable.
func (s *Service) PluginManager() *pluginrt.Manager {
	if s == nil || s.shared == nil {
		return nil
	}
	return s.shared.PluginManager()
}

// TaskboardLedger returns the shared host-authoritative taskboard ledger, or
// nil if unavailable. main, the executor, and the per-session taskboard tool
// all share this one instance so ledger.json mutations are always serialized
// through a single handle.
func (s *Service) TaskboardLedger() *taskboard.Ledger {
	if s == nil || s.shared == nil {
		return nil
	}
	return s.shared.TaskboardLedger()
}
