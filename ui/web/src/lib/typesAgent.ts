export interface AttachmentRef {
  id?: string;
  name?: string;
  mime_type?: string;
  path?: string;
  url?: string;
  size_bytes?: number;
}

export interface AgentIdentity {
  id: string;
  name?: string;
  kind?: string;
  role?: string;
  parent_id?: string;
  session_id?: string;
  source?: string;
  created_at?: string;
  updated_at?: string;
  capability_summary?: string[];
  model_hint?: string;
  budget_hint?: string;
  display?: Record<string, string>;
}

export interface DurableSubagentProgress {
  timestamp?: string;
  phase?: string;
  message?: string;
  tool_id?: string;
  tool_name?: string;
  error?: string;
  result?: string;
  iteration?: number;
  max_turns?: number;
  model?: string;
  recovery_hint?: string;
}

export interface DurableSubagentFileChange {
  path: string;
  status: string;
  bytes?: number;
  binary?: boolean;
}

export interface DurableSubagentJob {
  job_id: string;
  session_id?: string;
  parent_turn_id?: string;
  identity?: AgentIdentity;
  identity_id?: string;
  agent_type?: string;
  role_id?: string;
  role_name?: string;
  package_name?: string;
  sequence?: number;
  objective?: string;
  display_title?: string;
  prompt?: string;
  status?: string;
  result?: string;
  error?: string;
  created_at: string;
  updated_at: string;
  started_at?: string;
  finished_at?: string;
  merged_at?: string;
  write_scope?: string[];
  default_bundles?: string[];
  tool_policy?: string[];
  tool_names?: string[];
  task_capabilities?: TurnCapabilities;
  worktree_dir?: string;
  isolation?: string;
  workspace_origin?: string;
  git_branch?: string;
  cleanup_state?: string;
  merge_status?: string;
  last_phase?: string;
  max_turns?: number;
  model_request_count?: number;
  tool_call_count?: number;
  last_runner_phase?: string;
  last_iteration?: number;
  last_recovery_hint?: string;
  context_budget?: number;
  last_message?: string;
  last_tool_id?: string;
  last_tool_name?: string;
  progress?: DurableSubagentProgress[];
}

export interface DurableSubagentReview {
  job_id: string;
  worktree_dir?: string;
  write_scope?: string[];
  changes: DurableSubagentFileChange[];
  diff?: string;
  diff_truncated?: boolean;
  conflicts?: string[];
}

export interface DurableSubagentMerge {
  job_id: string;
  status: string;
  applied?: DurableSubagentFileChange[];
  conflicts?: string[];
  worktree_dir?: string;
}

export interface LongTaskStory {
  id: string;
  node_id?: string;
  repair_attempts?: number;
  title?: string;
  description?: string;
  acceptance_criteria?: string[];
  priority?: number;
  status: string;
  passes: boolean;
  verdict?: string;
  job_id?: string;
  handoff_ref?: string;
  result_preview?: string;
  error?: string;
  validation_status?: string;
  validation_ref?: string;
  merge_status?: string;
  commit_status?: string;
  commit_hash?: string;
  commit_ref?: string;
  updated_at?: string;
}

export interface LongTaskRunSummary {
  status: string;
  iterations: number;
  max_iterations?: number;
  started?: string[];
  finalized?: string[];
  repaired?: Array<{ story_id: string; failed_node_id: string; repair_node_id: string; attempt: number; reason?: string }>;
  blocked_by?: string;
  message?: string;
}

export interface AgentGraphNode {
  id: string;
  node_type?: string;
  title?: string;
  status: string;
  agent_type?: string;
  write_scope?: string[];
  job_id?: string;
  attempt?: number;
  verdict?: string;
  handoff_ref?: string;
  error?: string;
}

export interface AgentGraphEdge {
  id: string;
  edge_type?: string;
  from: string;
  to: string;
  status?: string;
  verdict?: string;
}

export interface AgentGraphView {
  workflow_id: string;
  status: string;
  total: number;
  pending: number;
  running: number;
  completed: number;
  failed: number;
  nodes: AgentGraphNode[];
  edges: AgentGraphEdge[];
  started?: string[];
  appended?: string[];
}

export interface LongTaskView {
  longtask_id: string;
  workflow_id: string;
  project?: string;
  branch_name?: string;
  description?: string;
  quality_checks?: string[];
  status: string;
  total: number;
  pending: number;
  running: number;
  completed: number;
  failed: number;
  stories: LongTaskStory[];
  graph?: AgentGraphView;
  started?: string[];
  run?: LongTaskRunSummary;
}

// BackgroundTaskView is one running `background` tool task owned by a session.
// It mirrors the backend view: command/argv are already bounded there, and env
// is deliberately absent (the tool accepts an env map, so echoing it would
// publish secrets into the browser).
export interface BackgroundTaskView {
  id: string;
  command: string;
  argv?: string[];
  status: string;
  started_at: string;
  running_seconds: number;
  last_output_at?: string;
  idle_timeout_seconds: number;
  idle_warning_pending?: boolean;
  /** Reaction window between the pre-termination notice and the kill; 0 means a
   *  silent threshold kill. Reported even before a notice is pending, because
   *  "how long do I get" is asked before anything is on fire. */
  idle_grace_seconds?: number;
  /** When the process will be killed. Only set while a notice is pending, so a
   *  configured-but-idle grace window never renders as a live countdown. */
  idle_grace_ends_at?: string;
  /** Whether the notice is delivered at all: grace with warnings off still
   *  kills, silently. */
  idle_warning_enabled?: boolean;
}

/** BackgroundTaskOutput is one bounded read of a task's captured stdout/stderr.
 *  offset/bytes/total_bytes/truncated are what let the panel poll incrementally
 *  ("read the bytes I have not seen yet") instead of re-fetching the whole log,
 *  and output_path is where the complete log lives when truncated is true. */
export interface BackgroundTaskOutput {
  task_id: string;
  status: string;
  output: string;
  output_path?: string;
  offset: number;
  bytes: number;
  total_bytes: number;
  truncated?: boolean;
  query?: string;
  match_count?: number;
  /** The child's exit status, present only once the task is no longer running:
   *  a running task has no exit code, and rendering 0 there would read as
   *  "it succeeded". Absent is distinct from 0. */
  exit_code?: number;
}

export interface TurnRecord {
  id: string;
  status: string;
  source?: string;
  sender?: string;
  summary?: string;
  started_at: string;
  updated_at: string;
  completed_at?: string;
  pending_request_id?: string;
  error?: string;
  retry_of?: string;
  can_retry?: boolean;
  can_resume?: boolean;
  phase?: string;
  recovery_hint?: string;
  injection_count?: number;
  last_tool_name?: string;
  capabilities?: TurnCapabilities;
  delivery?: TurnDelivery;
}

export interface TurnDelivery {
  id: string;
  text?: string;
  attachment_ids?: string[];
  references?: DeliveryRef[];
  pending_request_id?: string;
  failure?: string;
}

export interface DeliveryRef {
  kind: string;
  resource_id: string;
  id: string;
}

export interface TurnCapabilities {
  resource: string;
  policy_version: string;
  authorization: string;
  call_limit: number;
  calls_started: number;
  allowed?: string[];
  selected?: string[];
  active?: string[];
  revoked_actions?: string[];
  action_holds?: Record<string, string>;
  state: string;
  last_approval_wait?: { tool: string; action?: string; request_id?: string };
  receipts?: { action: string; status: string; call_units?: number; ref?: string; delivery?: DeliveryRef }[];
}

export interface ProtocolBlock {
  type: "text" | "tool_use" | "tool_result";
  text?: string;
  id?: string;
  name?: string;
  input?: Record<string, unknown>;
  tool_use_id?: string;
  content?: string;
  is_error?: boolean;
}

export interface ProtocolMessage {
  role: string;
  content: ProtocolBlock[];
  metadata?: {
    kind?: string;
    ephemeral?: boolean;
    transcript?: string;
    source?: string;
    sender?: string;
    timestamp?: string;
    text?: string;
    attachments?: AttachmentRef[];
    app_object_type?: string;
    app_object_id?: string;
    app_object_title?: string;
  };
}

export type FeedItemKind = "user" | "assistant" | "background" | "summary" | "tool" | "todo" | "subagent" | "command" | "warning" | "error" | "side_question";

export type FeedSegmentType = "text" | "tool" | "todo" | "subagent";

/**
 * A single ordered piece inside a grouped assistant turn. `text` segments carry
 * markdown in `text`; other kinds reference the original FeedItem via `item`.
 */
export interface FeedSegment {
  type: FeedSegmentType;
  text?: string;
  item?: FeedItem;
  /**
   * True when this text segment is model reasoning ("Thinking…"), streamed
   * between tool calls. Rendered as a collapsible one-liner in the chat feed:
   * collapsed shows a single line with a trailing ellipsis, clicking expands
   * the full reasoning text.
   */
  thinking?: boolean;
}

export interface SubagentProgressItem {
  timestamp?: string;
  phase?: string;
  status?: string;
  message?: string;
  toolName?: string;
  error?: string;
  result?: string;
  iteration?: number;
  maxTurns?: number;
  model?: string;
  recoveryHint?: string;
}

export interface FeedItem {
  id: string;
  sessionId?: string;
  kind: FeedItemKind;
  title: string;
  body: string;
  timestamp?: string;
  attachments?: AttachmentRef[];
  summary?: string;
  status?: string;
  turnId?: string;
  /**
   * Snapshot-source message index of this feed item (the N in the synthetic
   * `msg-N` turnId). Used to fork at a historical turn: the grouped turn
   * tracks the max index and forks with message_index = max+1 so the new
   * session ends at that turn's completed state.
   */
  messageIndex?: number;
  /** Fork point for a grouped historical turn (max messageIndex + 1). */
  forkMessageIndex?: number;
  input?: Record<string, unknown>;
  output?: string;
  error?: string;
  /** ISO timestamp when the tool call started (live elapsed timer). */
  startedAt?: string;
  /** Total tool execution time in milliseconds (tool_call_finished). */
  durationMs?: number;
  /** Pre-compaction transcript archive referenced by a summary message. */
  transcriptRef?: string;
  /** True for messages loaded from a pre-compaction archive. */
  archiveOnly?: boolean;
  todoItems?: TodoFeedItem[];
  todoStats?: TodoFeedStats;
  expanded?: boolean;
  jobId?: string;
  parentTurnId?: string;
  agentType?: string;
  roleId?: string;
  roleName?: string;
  identity?: AgentIdentity;
  identityId?: string;
  capabilitySummary?: string[];
  modelHint?: string;
  budgetHint?: string;
  contextBudget?: number;
  packageName?: string;
  sequence?: number;
  objective?: string;
  displayTitle?: string;
  prompt?: string;
  phase?: string;
  lastToolName?: string;
  lastMessage?: string;
  toolNames?: string[];
  createdAt?: string;
  updatedAt?: string;
  finishedAt?: string;
  worktreeDir?: string;
  isolation?: string;
  workspaceOrigin?: string;
  gitBranch?: string;
  cleanupState?: string;
  writeScope?: string[];
  mergeStatus?: string;
  maxTurns?: number;
  modelRequestCount?: number;
  toolCallCount?: number;
  lastRunnerPhase?: string;
  lastIteration?: number;
  lastRecoveryHint?: string;
  progress?: SubagentProgressItem[];
  /**
   * V2 grouped rendering: ordered segments for a merged assistant turn.
   * Only present on items produced by groupFeedItemsIntoTurns().
   */
  segments?: FeedSegment[];
  /**
   * V2 grouped rendering: the FINAL assistant text of the turn (the result),
   * used by copy/save-to-note so only the answer is captured, not the process.
   */
  finalBody?: string;
  delivery?: TurnDelivery;
}

export interface TodoFeedItem {
  id?: number;
  content: string;
  status: string;
  activeForm?: string;
}

export interface TodoFeedStats {
  total: number;
  completed: number;
  inProgress: number;
  pending: number;
}
