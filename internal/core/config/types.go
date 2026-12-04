package config

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/tim5wang/godex/internal/core/llm"
)

type Options struct {
	WorkspaceDir string
	HomeDir      string
	ProjectDir   string
	ConfigPath   string
	EnvFile      string
	SessionSpec  string
}

// ConfigFile is the canonical YAML shape persisted to godex.yaml.
type ConfigFile struct {
	API       APISection       `yaml:"api"`
	ACP       ACPSection       `yaml:"acp"`
	Agent     AgentSection     `yaml:"agent"`
	Logging   LoggingSection   `yaml:"logging"`
	Web       WebSection       `yaml:"web"`
	Cron      CronSection      `yaml:"cron"`
	Heartbeat HeartbeatSection `yaml:"heartbeat"`
	Control   ControlSection   `yaml:"control"`
	Relay     RelaySection     `yaml:"relay"`
	Runtime   RuntimeSection   `yaml:"runtime"`
	Security  SecuritySection  `yaml:"security"`
	Storage   StorageSection   `yaml:"storage"`
	Team      TeamSection      `yaml:"team"`
	Paths     PathsSection     `yaml:"paths"`
	Tools     ToolsSection     `yaml:"tools"`
	Media     MediaSection     `yaml:"media"`
	Channels  ChannelsSection  `yaml:"channels"`
	Memory    MemorySection    `yaml:"memory"`
}

type SecuritySection struct {
	Profile string `yaml:"profile"`
	// Screener is the content-level security screener configuration (roadmap 6.1).
	Screener ScreenerSection `yaml:"screener"`
}

type ScreenerSection struct {
	Enabled  bool   `yaml:"enabled"`
	Shadow   bool   `yaml:"shadow"`
	Provider string `yaml:"provider"`
	// TimeoutMS bounds one classification call.
	TimeoutMS int `yaml:"timeout_ms"`
	// MaxTokens bounds the classifier response.
	MaxTokens int `yaml:"max_tokens"`
}

type StorageSection struct {
	TmpTTLHours                 int    `yaml:"tmp_ttl_hours"`
	ArtifactTTLHours            int    `yaml:"artifact_ttl_hours"`
	BrowserCacheAutoClean       bool   `yaml:"browser_cache_auto_clean"`
	BrowserCacheMaxMB           int    `yaml:"browser_cache_max_mb"`
	SessionCheckpointKeepLatest int    `yaml:"session_checkpoint_keep_latest"`
	SessionCheckpointTTLHours   int    `yaml:"session_checkpoint_ttl_hours"`
	SessionCheckpointAutoPrune  bool   `yaml:"session_checkpoint_auto_prune"`
	SessionBackend              string `yaml:"session_backend"`
	SQLitePath                  string `yaml:"sqlite_path"`
}

type APISection struct {
	DefaultProfile      string                        `yaml:"default_profile"`
	DefaultModel        string                        `yaml:"default_model"`
	AutoFallbackEnabled bool                          `yaml:"auto_fallback_enabled"`
	Providers           map[string]llm.ProviderConfig `yaml:"providers"`
	ModelStrategy       llm.StrategyConfig            `yaml:"model_strategy"`
	TimeoutSeconds      int                           `yaml:"timeout_seconds"`
}

type ACPSection struct {
	Agents                 map[string]ACPAgentSection `yaml:"agents"`
	BridgeClientMCPServers bool                       `yaml:"bridge_client_mcp_servers"`
}

type ACPAgentSection struct {
	Command             string                `yaml:"command" json:"command"`
	Args                []string              `yaml:"args" json:"args,omitempty"`
	Env                 map[string]string     `yaml:"env" json:"env,omitempty"`
	TimeoutSeconds      int                   `yaml:"timeout_seconds" json:"timeout_seconds,omitempty"`
	Description         string                `yaml:"description" json:"description,omitempty"`
	Model               string                `yaml:"model" json:"model,omitempty"`
	ForwardHistoryTurns int                   `yaml:"forward_history_turns" json:"forward_history_turns,omitempty"`
	PermissionMode      string                `yaml:"permission_mode" json:"permission_mode,omitempty"`
	ReuseToolSessions   bool                  `yaml:"reuse_tool_sessions" json:"reuse_tool_sessions,omitempty"`
	McpServers          []ACPMcpServerSection `yaml:"mcp_servers" json:"mcp_servers,omitempty"`
}

type ACPMcpServerSection struct {
	Name    string            `yaml:"name" json:"name"`
	Command string            `yaml:"command" json:"command"`
	Args    []string          `yaml:"args" json:"args,omitempty"`
	Env     map[string]string `yaml:"env" json:"env,omitempty"`
}

type AgentSection struct {
	CompressThreshold int                         `yaml:"compress_threshold"`
	Compaction        AgentCompactionSection      `yaml:"compaction"`
	MaxTurns          int                         `yaml:"max_turns"`
	Profile           string                      `yaml:"profile"`
	DefaultProfiles   AgentDefaultProfilesSection `yaml:"default_profiles"`
	// Decision configures the low-cost structured decision model used by
	// workflow decision nodes (Jev/Laya-class); disabled by default.
	Decision DecisionSection `yaml:"decision"`
}

// DecisionSection configures the workflow decision-model caller. Provider
// references an entry in the shared providers registry; no separate
// credentials section is kept.
type DecisionSection struct {
	Enabled   bool   `yaml:"enabled"`
	Provider  string `yaml:"provider"`
	TimeoutMS int    `yaml:"timeout_ms"`
	MaxTokens int    `yaml:"max_tokens"`
}

type AgentCompactionSection struct {
	AutoEnabled         bool   `yaml:"auto_enabled"`
	TriggerTokens       int    `yaml:"trigger_tokens"`
	TargetHistoryTokens int    `yaml:"target_history_tokens"`
	Mode                string `yaml:"mode"`
	ModelProfileID      string `yaml:"model_profile_id"`
	MaxLatencyMS        int    `yaml:"max_latency_ms"`
	KeepRecentMessages  int    `yaml:"keep_recent_messages"`
	// ContextWindowTokens is the model context window used to scale the
	// auto-compaction trigger and the verbatim retention tail (DSH-style
	// thresholdRatio / retainRatio). Explicit trigger_tokens wins over the
	// window-scaled trigger; explicit retain_tokens wins over the ratio.
	ContextWindowTokens int     `yaml:"context_window_tokens"`
	TriggerRatio        float64 `yaml:"trigger_ratio"`
	RetainRatio         float64 `yaml:"retain_ratio"`
	RetainTokens        int     `yaml:"retain_tokens"`
	// PruneThresholdChars/PruneHeadChars/PruneTailChars configure the
	// model-free tool-result pruner (Phase 4.1): oversized tool results in the
	// LLM summary input are trimmed to head + marker + tail.
	PruneThresholdChars int `yaml:"prune_threshold_chars"`
	PruneHeadChars      int `yaml:"prune_head_chars"`
	PruneTailChars      int `yaml:"prune_tail_chars"`
	// ModelPolicies overrides the window/ratio/retention per provider/model
	// (Phase 4.3, DSH modelPolicies): exact provider + longest model prefix
	// match wins.
	ModelPolicies []CompactionModelPolicySection `yaml:"model_policies"`
}

// CompactionModelPolicySection is one per-model compaction policy override.
type CompactionModelPolicySection struct {
	Provider            string  `yaml:"provider"`
	Model               string  `yaml:"model"`
	ContextWindowTokens int     `yaml:"context_window_tokens"`
	TriggerTokens       int     `yaml:"trigger_tokens"`
	RetainTokens        int     `yaml:"retain_tokens"`
	TriggerRatio        float64 `yaml:"trigger_ratio"`
	RetainRatio         float64 `yaml:"retain_ratio"`
}

type AgentDefaultProfilesSection struct {
	ACP    string `yaml:"acp"`
	CLI    string `yaml:"cli"`
	TUI    string `yaml:"tui"`
	Web    string `yaml:"web"`
	Weixin string `yaml:"weixin"`
	Feishu string `yaml:"feishu"`
}

type LoggingSection struct {
	Level      string `yaml:"level"`
	FilePath   string `yaml:"file_path"`
	AlsoStderr bool   `yaml:"also_stderr"`
}

type WebSection struct {
	Token string `yaml:"token"`
	// AllowSelfSignup opens POST /auth/register to anonymous callers. Closed by
	// default: self-service signup mints a NEW tenant, so leaving it open lets
	// anyone who can reach the instance create one of their own. The platform
	// admin can always create a tenant by presenting the web token, so closing
	// this removes exposure without removing the capability.
	AllowSelfSignup bool `yaml:"allow_self_signup"`
	// FreeTierMaxUsers / FreeTierMaxDevicesPerUser / FreeTierMaxDailyMB are the
	// allowance a FRESH self-serve tenant starts with. 0 means unlimited, i.e. write
	// no policy row at all, which keeps the pre-existing behaviour for every deployment
	// that does not configure them. They are defaults for SIGNUP only: an existing
	// tenant's stored policy is never rewritten, so raising a default cannot silently
	// change the terms under which someone already enrolled.
	//
	// MaxUsers and MaxDevicesPerUser are two knobs because they answer two different
	// questions (how many people may join vs how many devices each of them may have);
	// collapsing them into one "max nodes" is what made "2 devices" impossible to
	// state. The traffic allowance is in MB rather than bytes because that is the unit
	// an operator reasons in ("100" not "104857600").
	FreeTierMaxUsers          int `yaml:"free_tier_max_users"`
	FreeTierMaxDevicesPerUser int `yaml:"free_tier_max_devices_per_user"`
	FreeTierMaxDailyMB        int `yaml:"free_tier_max_daily_mb"`
}

type CronSection struct {
	Enabled           bool   `yaml:"enabled"`
	TickSeconds       int    `yaml:"tick_seconds"`
	DefaultTimezone   string `yaml:"default_timezone"`
	MaxConcurrentRuns int    `yaml:"max_concurrent_runs"`
}

type HeartbeatSection struct {
	Enabled                bool   `yaml:"enabled"`
	TickSeconds            int    `yaml:"tick_seconds"`
	ChecklistPath          string `yaml:"checklist_path"`
	OKToken                string `yaml:"ok_token"`
	DefaultIntervalSeconds int    `yaml:"default_interval_seconds"`
	DefaultTimezone        string `yaml:"default_timezone"`
	// DefaultWatchdogScript is the default pre-run watchdog script (shell,
	// exit 0 runs the agent, non-zero skips the tick).
	DefaultWatchdogScript string `yaml:"default_watchdog_script"`
}

// ControlSection holds this instance's control-plane identity.
//
// TenantID is the tenant this node was enrolled into, as returned by the center's
// /control/join. It is what lets a node answer "is this wrist mine?": with no tenant
// this instance IS the operator's own machine, and a wrist belonging to some tenant
// must not read its workspace (§6: the center holds no tenant content).
type ControlSection struct {
	NodeName            string               `yaml:"node_name"`
	NodeID              string               `yaml:"node_id"`
	DefaultNode         string               `yaml:"default_node"`
	TrustLevel          string               `yaml:"trust_level"`
	Kind                string               `yaml:"kind"`
	TenantID            string               `yaml:"tenant_id"`
	CenterURL           string               `yaml:"center_url"`
	CenterToken         string               `yaml:"center_token"`
	NodeProxyToken      string               `yaml:"node_proxy_token"`
	Credential          string               `yaml:"credential"`
	HeartbeatSeconds    int                  `yaml:"heartbeat_seconds"`
	OfflineAfterSeconds int                  `yaml:"offline_after_seconds"`
	ForwardAllow        []string             `yaml:"forward_allow"`
	SandboxExecOn       bool                 `yaml:"sandbox_exec_on"`
	ToolNodeID          string               `yaml:"tool_node_id"`
	ToolExportDir       string               `yaml:"tool_export_dir"`
	Nodes               []ControlNodeSection `yaml:"nodes"`
	Forwards            []ForwardSection     `yaml:"forwards"`
}

// RelaySection configures what the relay layer is allowed to persist on the
// CENTER side (design §6/§7).
type RelaySection struct {
	Observation RelayObservationSection `yaml:"observation"`
}

type RelayObservationSection struct {
	// IncludeTitles, when true, lets the center retain session titles pushed by
	// nodes. Default false: a session title is user content, and requirement ② is
	// that the center stores no user data. With it off the center keeps only
	// session id + running state, which still supports the Nodes panel and the
	// watch home screen.
	IncludeTitles bool `yaml:"include_titles"`
}

type ControlNodeSection struct {
	ID           string   `yaml:"id" json:"id"`
	Name         string   `yaml:"name" json:"name,omitempty"`
	Endpoint     string   `yaml:"endpoint" json:"endpoint,omitempty"`
	WorkspaceDir string   `yaml:"workspace_dir" json:"workspace_dir,omitempty"`
	GodexHome    string   `yaml:"godex_home" json:"godex_home,omitempty"`
	Version      string   `yaml:"version" json:"version,omitempty"`
	Capabilities []string `yaml:"capabilities" json:"capabilities,omitempty"`
	// ExecApproval is this node's remote-execution policy (approve | trusted |
	// review). It is deliberately NOT part of NodeInput: the register/heartbeat
	// DTO is decoded straight from the wire, so a field there would let a node
	// declare itself trusted. Only config seeding and the owner-only HTTP route
	// write it. Empty / unknown normalises to approve.
	ExecApproval string `yaml:"exec_approval" json:"exec_approval,omitempty"`
}

// ForwardSection is one persistent TCP forward tunnel managed by the center
// process: the center listens on 127.0.0.1:LocalPort and relays connections
// over the node's relay channel to Target on the node's network (ssh -L style).
type ForwardSection struct {
	ID        string `yaml:"id" json:"id"`
	Name      string `yaml:"name" json:"name,omitempty"`
	NodeID    string `yaml:"node_id" json:"node_id"`
	LocalPort int    `yaml:"local_port" json:"local_port"`
	Target    string `yaml:"target" json:"target"`
}

type RuntimeSection struct {
	Recovery                    RuntimeRecoverySection `yaml:"recovery"`
	RequireArchitectureRevision bool                   `yaml:"require_architecture_revision"`
}

type RuntimeRecoverySection struct {
	AutoResumeInterruptedTurns bool `yaml:"auto_resume_interrupted_turns"`
	AutoRepairSessions         bool `yaml:"auto_repair_sessions"`
}

type TeamSection struct {
	LeadName                string   `yaml:"lead_name"`
	TeamName                string   `yaml:"team_name"`
	DefaultSkills           []string `yaml:"default_skills"`
	TeammateWorkLimit       int      `yaml:"teammate_work_limit"`
	TeammatePollSeconds     int      `yaml:"teammate_poll_seconds"`
	TeammateIdleTimeoutSecs int      `yaml:"teammate_idle_timeout_seconds"`
}

type PathsSection struct {
	StateDir       string `yaml:"state_dir"`
	TeamDir        string `yaml:"team_dir"`
	TasksDir       string `yaml:"tasks_dir"`
	TodosDir       string `yaml:"todos_dir"`
	MemoryDir      string `yaml:"memory_dir"`
	RulesDir       string `yaml:"rules_dir"`
	SkillsDir      string `yaml:"skills_dir"`
	MCPConfigPath  string `yaml:"mcp_config_path"`
	TempDir        string `yaml:"temp_dir"`
	TranscriptsDir string `yaml:"transcripts_dir"`
	SessionsDir    string `yaml:"sessions_dir"`
}

type ChannelsSection struct {
	Feishu FeishuSection `yaml:"feishu"`
	Weixin WeixinSection `yaml:"weixin"`
}

// MemorySection configures the durable-memory strategy.
type MemorySection struct {
	ExtractionMode string `yaml:"extraction_mode"`
	// Strategy selects the memory behavior: per-turn (default), agent-only,
	// or consolidated (per-turn capture + LLM merge/dedup/delete of candidates).
	Strategy string `yaml:"strategy"`
	// ConsolidateAfter is the pending-candidate count that triggers an LLM
	// consolidation pass when Strategy is consolidated.
	ConsolidateAfter int `yaml:"consolidate_after"`
	// SessionScope, when true, isolates durable memory per session (roadmap
	// 6.2): each session gets its own memory directory under paths.memory_dir.
	// When false (default), all sessions share the org/workspace memory layer.
	SessionScope bool `yaml:"session_scope"`
}

type MediaSection struct {
	Moonshot MediaMoonshotSection `yaml:"moonshot"`
	Document MediaDocumentSection `yaml:"document"`
	OCR      MediaOCRSection      `yaml:"ocr"`
	Audio    MediaAudioSection    `yaml:"audio"`
	Video    MediaVideoSection    `yaml:"video"`
}

type FeishuSection struct {
	Enabled   bool   `yaml:"enabled"`
	AppID     string `yaml:"app_id"`
	AppSecret string `yaml:"app_secret"`
	Domain    string `yaml:"domain"`
}

type WeixinSection struct {
	Enabled           bool     `yaml:"enabled"`
	BaseURL           string   `yaml:"base_url"`
	CDNBaseURL        string   `yaml:"cdn_base_url"`
	AccountID         string   `yaml:"account_id"`
	AllowFrom         []string `yaml:"allow_from"`
	RouteTag          string   `yaml:"route_tag"`
	LongPollTimeoutMs int      `yaml:"long_poll_timeout_ms"`
	Proxy             string   `yaml:"proxy"`
}

type ToolsSection struct {
	WebSearch   WebSearchSection     `yaml:"web_search"`
	WebFetch    WebFetchSection      `yaml:"web_fetch"`
	Glob        GlobSection          `yaml:"glob"`
	Subagent    SubagentSection      `yaml:"subagent"`
	Execution   ExecutionSection     `yaml:"execution"`
	Browser     BrowserSection       `yaml:"browser"`
	Lightpanda  LightpandaSection    `yaml:"lightpanda"`
	History     HistorySearchSection `yaml:"history_search"`
	Permissions PermissionsSection   `yaml:"permissions"`
	LoopGuard   LoopGuardSection     `yaml:"loop_guard"`
	// BackgroundIdle is the background tool's idle-timeout policy.
	BackgroundIdle BackgroundIdleSection `yaml:"background_idle"`
}

type LightpandaSection struct {
	Enabled        bool   `yaml:"enabled"`
	BinaryPath     string `yaml:"binary_path"`
	AutoDownload   bool   `yaml:"auto_download"`
	SearchEngine   string `yaml:"search_engine"`
	SearchTemplate string `yaml:"search_template"`
	WaitNetworkMS  int    `yaml:"wait_network_ms"`
	ObeyRobots     bool   `yaml:"obey_robots"`
	LogLevel       string `yaml:"log_level"`
}

type WebSearchSection struct {
	Enabled         bool                    `yaml:"enabled"`
	ProviderOrder   []string                `yaml:"provider_order"`
	CacheTTLSeconds int                     `yaml:"cache_ttl_seconds"`
	Browser         WebSearchBrowserSection `yaml:"browser"`
	Brave           APIKeyRefSection        `yaml:"brave"`
	Exa             APIKeyRefSection        `yaml:"exa"`
	Tavily          APIKeyRefSection        `yaml:"tavily"`
	SerpAPI         APIKeyRefSection        `yaml:"serpapi"`
}

type WebSearchBrowserSection struct {
	Engine               string                                   `yaml:"engine"`
	EngineFallback       []string                                 `yaml:"engine_fallback"`
	Engines              map[string]WebSearchBrowserEngineSection `yaml:"engines"`
	WaitNetworkIdleMS    int                                      `yaml:"wait_network_idle_ms"`
	WaitAfterLoadMS      int                                      `yaml:"wait_after_load_ms"`
	MaxScrolls           int                                      `yaml:"max_scrolls"`
	ResultTimeoutSeconds int                                      `yaml:"result_timeout_seconds"`
	PreferredHosts       []string                                 `yaml:"preferred_hosts"`
}

type WebSearchBrowserEngineSection struct {
	SearchURLTemplate       string   `yaml:"search_url_template"`
	BlockedHosts            []string `yaml:"blocked_hosts"`
	ResultContainerSelector string   `yaml:"result_container_selector"`
	ResultLinkSelector      string   `yaml:"result_link_selector"`
	ResultSnippetSelector   string   `yaml:"result_snippet_selector"`
}

type WebFetchSection struct {
	Enabled           bool     `yaml:"enabled"`
	MaxChars          int      `yaml:"max_chars"`
	TimeoutSeconds    int      `yaml:"timeout_seconds"`
	Policy            string   `yaml:"policy"`
	AllowedDomains    []string `yaml:"allowed_domains"`
	BlockedDomains    []string `yaml:"blocked_domains"`
	AllowPrivateHosts bool     `yaml:"allow_private_hosts"`
}

type GlobSection struct {
	DefaultMaxResults int `yaml:"default_max_results"`
}

type SubagentSection struct {
	MaxBatchSize         int    `yaml:"max_batch_size"`
	MaxConcurrentJobs    int    `yaml:"max_concurrent_jobs"`
	DefaultMaxTurns      int    `yaml:"default_max_turns"`
	MaxJobTimeoutMs      int    `yaml:"max_job_timeout_ms"`
	ReadOnlyIsolation    string `yaml:"readonly_isolation"`
	GitDirtyIsolation    string `yaml:"git_dirty_isolation"`
	NonGitWriteIsolation string `yaml:"non_git_write_isolation"`
	WorkspaceTTLHours    int    `yaml:"workspace_ttl_hours"`
}

type ExecutionSection struct {
	Mode          string   `yaml:"mode"`
	DockerImage   string   `yaml:"docker_image"`
	DockerNetwork string   `yaml:"docker_network"`
	SSHTarget     string   `yaml:"ssh_target"`
	SSHWorkspace  string   `yaml:"ssh_workspace"`
	SSHOptions    []string `yaml:"ssh_options"`
	// Relay backend (mode=relay): run tools on a remote godex node (sandbox
	// node B) through the center relay tunnel. RelayToken is the restricted
	// nk_ credential (control.center_token), kept in .env, not yaml.
	RelayCenter        string   `yaml:"relay_center"`
	RelayNode          string   `yaml:"relay_node"`
	RelayToken         string   `yaml:"relay_token"`
	ShellAllowPatterns []string `yaml:"shell_allow_patterns"`
	ShellDenyPatterns  []string `yaml:"shell_deny_patterns"`
	ToolTimeoutSeconds int      `yaml:"tool_timeout_seconds"`
	// ScopeWrite, when true (default), rejects write-tool paths that escape
	// the scope workspace root (roadmap 6.2 M4). Set false for legacy
	// permissive behavior.
	ScopeWrite bool `yaml:"scope_write"`
}

type BrowserSection struct {
	Enabled              bool   `yaml:"enabled"`
	Headless             bool   `yaml:"headless"`
	BrowserPath          string `yaml:"browser_path"`
	CDPURL               string `yaml:"cdp_url"`
	ActionTimeoutSeconds int    `yaml:"action_timeout_seconds"`
	IdleTimeoutSeconds   int    `yaml:"idle_timeout_seconds"`
	MaxPagesPerSession   int    `yaml:"max_pages_per_session"`
	AllowPrivateHosts    bool   `yaml:"allow_private_hosts"`
	PersistentProfile    bool   `yaml:"persistent_profile"`
	CDPListen            string `yaml:"cdp_listen"`
	CDPRelayNode         string `yaml:"cdp_relay_node"`
	CDPRelayTarget       string `yaml:"cdp_relay_target"`
}

type HistorySearchSection struct {
	Enabled bool                      `yaml:"enabled"`
	Auto    HistorySearchAutoSection  `yaml:"auto"`
	Cues    HistorySearchCueSection   `yaml:"cues"`
	Blocks  HistorySearchBlockSection `yaml:"blocks"`
}

type HistorySearchAutoSection struct {
	Enabled                   bool   `yaml:"enabled"`
	MaxPerTurn                int    `yaml:"max_per_turn"`
	DefaultScope              string `yaml:"default_scope"`
	AllowArchiveOnClear       bool   `yaml:"allow_archive_on_clear"`
	AllowArchiveOnCompact     bool   `yaml:"allow_archive_on_compact"`
	AllowAllArchivesAutomatic bool   `yaml:"allow_all_archives_automatic"`
	MinScore                  int    `yaml:"min_score"`
}

type HistorySearchCueSection struct {
	Explicit []string `yaml:"explicit"`
	Implicit []string `yaml:"implicit"`
}

type HistorySearchBlockSection struct {
	SessionSources []string `yaml:"session_sources"`
}

type PermissionsSection struct {
	BlockAutomationMutations   bool     `yaml:"block_automation_mutations"`
	InteractiveApprovalEnabled bool     `yaml:"interactive_approval_enabled"`
	InteractiveApprovalMode    string   `yaml:"interactive_approval_mode"`
	InteractiveApprovalSources []string `yaml:"interactive_approval_sources"`
	InteractiveApprovalTools   []string `yaml:"interactive_approval_tools"`
	PendingTTLSeconds          int      `yaml:"pending_ttl_seconds"`
	TrustedPathPrefixes        []string `yaml:"trusted_path_prefixes"`
	TrustedCommandPrefixes     []string `yaml:"trusted_command_prefixes"`
}

// BackgroundIdleSection configures what the background tool's idle
// (no-response) watchdog does when a task falls silent.
//
// Grace defaults to 60s with the notice enabled, so an idle kill announces
// itself and gives the owning conversation a window to extend it. That default
// is inert unless a task was started with an explicit idle_timeout: the watchdog
// itself still defaults to off, so an install that never sets idle_timeout
// produces no grace window and no notice at all. Setting grace_seconds to 0
// restores the older "kill the moment the threshold is reached" behavior.
type BackgroundIdleSection struct {
	// GraceSeconds is how long the process may keep running after the pending-
	// termination notice. It is bounded by a hard ceiling, because a window that
	// can be unbounded would mean "never terminate". 0 means kill immediately
	// with no notice.
	GraceSeconds int `yaml:"grace_seconds"`
	// WarningEnabled delivers the pre-termination notice so an owner can extend
	// the window. Only meaningful together with a positive GraceSeconds.
	WarningEnabled bool `yaml:"warning_enabled"`
	// LegacyCanceledStatus reports an idle kill as "canceled" (the old behavior)
	// instead of "timed_out". It exists so the new status can be switched off.
	LegacyCanceledStatus bool `yaml:"legacy_canceled_status"`
}

type LoopGuardSection struct {
	Mode                       string `yaml:"mode"`
	MaxRecoveries              int    `yaml:"max_recoveries"`
	MaxRepeatedTools           int    `yaml:"max_repeated_tools"`
	MaxRepeatedPollingTools    int    `yaml:"max_repeated_polling_tools"`
	MaxStalledTaskPollingTools int    `yaml:"max_stalled_task_polling_tools"`
}

type APIKeyRefSection struct {
	APIKey string `yaml:"api_key"`
}

type MediaMoonshotSection struct {
	Enabled bool   `yaml:"enabled"`
	BaseURL string `yaml:"base_url"`
	APIKey  string `yaml:"api_key"`
}

type MediaDocumentSection struct {
	MaxChars      int    `yaml:"max_chars"`
	PDFToTextPath string `yaml:"pdftotext_path"`
}

type MediaOCRSection struct {
	Mode          string `yaml:"mode"`
	TesseractPath string `yaml:"tesseract_path"`
	MaxChars      int    `yaml:"max_chars"`
}

type MediaAudioSection struct {
	Enabled          bool   `yaml:"enabled"`
	FFmpegPath       string `yaml:"ffmpeg_path"`
	FFprobePath      string `yaml:"ffprobe_path"`
	WhisperCPPPath   string `yaml:"whisper_cpp_path"`
	WhisperModelPath string `yaml:"whisper_model_path"`
	MaxChars         int    `yaml:"max_chars"`
	// VoiceEnabled 启用实时语音对话（voice-engine 集成，M4/M5）。
	VoiceEnabled bool `yaml:"voice_enabled"`
	// VoiceEngineAddr 是 voice-engine WebSocket 地址（如 127.0.0.1:17021）。
	// 空值时使用 voice-engine protocol 默认地址。
	VoiceEngineAddr string `yaml:"voice_engine_addr"`
}

type MediaVideoSection struct {
	Enabled                 bool `yaml:"enabled"`
	KeyframeIntervalSeconds int  `yaml:"keyframe_interval_seconds"`
	MaxFrames               int  `yaml:"max_frames"`
}

// Source describes where one effective value comes from.
type Source string

const (
	SourceDefault Source = "default"
	SourceYAML    Source = "yaml"
	SourceDotEnv  Source = "dotenv"
	SourceEnv     Source = "env"
)

// FieldSchema describes one editable config field for the Web UI.
type FieldSchema struct {
	Path        string   `json:"path"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	Type        string   `json:"type"`
	Secret      bool     `json:"secret,omitempty"`
	LiveApply   bool     `json:"live_apply,omitempty"`
	Env         string   `json:"env,omitempty"`
	Options     []string `json:"options,omitempty"`
	// PlatformAdmin marks a setting that only a platform admin may change
	// (design §3.3 / decision ⑫). Declared here, next to the field it guards,
	// so the restriction cannot drift from the schema the UI renders and the
	// gate reads from one source.
	PlatformAdmin bool `json:"platform_admin,omitempty"`
}

// SectionSchema groups a set of config fields for UI rendering.
type SectionSchema struct {
	ID          string        `json:"id"`
	Label       string        `json:"label"`
	Description string        `json:"description,omitempty"`
	Fields      []FieldSchema `json:"fields"`
}

// FieldState reports source and masking status for one field.
type FieldState struct {
	Source        Source `json:"source"`
	OverriddenBy  Source `json:"overridden_by,omitempty"`
	Secret        bool   `json:"secret,omitempty"`
	Masked        bool   `json:"masked,omitempty"`
	Configured    bool   `json:"configured,omitempty"`
	LiveApply     bool   `json:"live_apply,omitempty"`
	Env           string `json:"env,omitempty"`
	DeprecatedEnv string `json:"deprecated_env,omitempty"`
}

type StorageStatus string
type RuntimeStatus string

const (
	StorageStatusSaved      StorageStatus = "saved"
	StorageStatusSaveFailed StorageStatus = "save_failed"

	RuntimeStatusApplied            RuntimeStatus = "applied"
	RuntimeStatusAppliedWithWarning RuntimeStatus = "applied_with_warnings"
	RuntimeStatusFailed             RuntimeStatus = "failed"
	RuntimeStatusSkipped            RuntimeStatus = "skipped"
)

// ApplyReport captures the result of the last config apply attempt.
type ApplyReport struct {
	AppliedAt     time.Time     `json:"applied_at,omitempty"`
	StorageStatus StorageStatus `json:"storage_status,omitempty"`
	RuntimeStatus RuntimeStatus `json:"runtime_status,omitempty"`
	Message       string        `json:"message,omitempty"`
	Warnings      []string      `json:"warnings,omitempty"`
	Errors        []string      `json:"errors,omitempty"`
}

// Meta describes config storage state.
type Meta struct {
	FilePath          string      `json:"file_path"`
	EnvFile           string      `json:"env_file"`
	HomeDir           string      `json:"home_dir,omitempty"`
	ProjectDir        string      `json:"project_dir,omitempty"`
	HomeConfigFile    string      `json:"home_config_file,omitempty"`
	ProjectConfigFile string      `json:"project_config_file,omitempty"`
	HomeEnvFile       string      `json:"home_env_file,omitempty"`
	ProjectEnvFile    string      `json:"project_env_file,omitempty"`
	Revision          int64       `json:"revision"`
	LastApply         ApplyReport `json:"last_apply"`
}

// View is the editor-facing config payload.
type View struct {
	FilePath          string                `json:"file_path"`
	EnvFile           string                `json:"env_file"`
	HomeDir           string                `json:"home_dir,omitempty"`
	ProjectDir        string                `json:"project_dir,omitempty"`
	HomeConfigFile    string                `json:"home_config_file,omitempty"`
	ProjectConfigFile string                `json:"project_config_file,omitempty"`
	HomeEnvFile       string                `json:"home_env_file,omitempty"`
	ProjectEnvFile    string                `json:"project_env_file,omitempty"`
	Revision          int64                 `json:"revision"`
	StoredValues      map[string]any        `json:"stored_values"`
	EffectiveValues   map[string]any        `json:"effective_values"`
	Fields            map[string]FieldState `json:"fields"`
	LastApply         ApplyReport           `json:"last_apply"`
}

// UpdateRequest saves edited YAML values back into godex.yaml.
type UpdateRequest struct {
	Values       map[string]any `json:"values,omitempty"`
	ClearSecrets []string       `json:"clear_secrets,omitempty"`
}

// DoctorCheck is one config diagnosis item.
type DoctorCheck struct {
	Severity   string `json:"severity"`
	Code       string `json:"code"`
	Path       string `json:"path,omitempty"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion,omitempty"`
}

// DoctorReport aggregates config diagnostics.
type DoctorReport struct {
	GeneratedAt       time.Time     `json:"generated_at"`
	HomeDir           string        `json:"home_dir,omitempty"`
	ProjectDir        string        `json:"project_dir,omitempty"`
	HomeConfigFile    string        `json:"home_config_file,omitempty"`
	ProjectConfigFile string        `json:"project_config_file,omitempty"`
	HomeEnvFile       string        `json:"home_env_file,omitempty"`
	ProjectEnvFile    string        `json:"project_env_file,omitempty"`
	Errors            int           `json:"errors"`
	Warnings          int           `json:"warnings"`
	Infos             int           `json:"infos"`
	Checks            []DoctorCheck `json:"checks"`
	LastApply         ApplyReport   `json:"last_apply"`
}

// Text renders a concise command-friendly doctor output.
func (r DoctorReport) Text() string {
	lines := []string{
		fmt.Sprintf("Doctor summary: %d error(s), %d warning(s), %d info item(s)", r.Errors, r.Warnings, r.Infos),
	}
	for _, check := range r.Checks {
		line := fmt.Sprintf("[%s] %s", strings.ToUpper(check.Severity), check.Message)
		if check.Path != "" {
			line = fmt.Sprintf("[%s] %s: %s", strings.ToUpper(check.Severity), check.Path, check.Message)
		}
		if check.Suggestion != "" {
			line += " | " + check.Suggestion
		}
		lines = append(lines, line)
	}
	if r.LastApply.StorageStatus != "" || r.LastApply.RuntimeStatus != "" {
		lines = append(lines, fmt.Sprintf("Last apply: storage=%s runtime=%s", defaultApplyStorage(r.LastApply.StorageStatus), defaultApplyRuntime(r.LastApply.RuntimeStatus)))
		if r.LastApply.Message != "" {
			lines = append(lines, "  "+r.LastApply.Message)
		}
		for _, warning := range r.LastApply.Warnings {
			lines = append(lines, "  warning: "+warning)
		}
		for _, err := range r.LastApply.Errors {
			lines = append(lines, "  error: "+err)
		}
	}
	return strings.Join(lines, "\n")
}

// ApplyFunc applies one new effective config to the live runtime.
type ApplyFunc func(context.Context, *Config, *Config) ApplyReport

type envValue struct {
	Value string
	Name  string
	Set   bool
}

type fieldOrigin struct {
	Source       Source
	OverriddenBy Source
	CanonicalEnv string
	UsedEnv      string
	YAMLValue    any
	DotEnvValue  any
	EnvValue     any
	Effective    any
}

// Manager owns canonical YAML config loading, writing, diagnostics, and live apply.
type Manager struct {
	mu                sync.RWMutex
	workspace         string
	homeDir           string
	projectDir        string
	configPath        string
	envPath           string
	homeConfigPath    string
	projectConfigPath string
	homeEnvPath       string
	projectEnvPath    string

	stored    ConfigFile
	current   *Config
	origins   map[string]fieldOrigin
	revision  int64
	schema    []SectionSchema
	lastApply ApplyReport
	applier   ApplyFunc

	doctorAugmenter func(DoctorReport) DoctorReport
}
