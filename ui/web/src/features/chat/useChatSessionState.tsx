import { App as AntApp, Grid, Space, Tooltip, Button, Divider, Typography, Alert, Select, Badge, Drawer, Spin, Tag } from "antd";
import { useParams, useSearchParams, useLocation, useNavigate, Link } from "react-router-dom";
import { useQueryClient, useQuery, useMutation } from "@tanstack/react-query";
import { useI18n } from "../../i18n";
import { useSettingsStore } from "../../store/settings";
import { useNodeContextStore } from "../../store/nodeContext";
import { useChatStore, groupFeedItemsIntoTurns } from "../../store/chat";
import { useState, useRef, useEffect, useCallback, type PointerEvent as ReactPointerEvent, useMemo, type CSSProperties } from "react";
import { useLayoutStore } from "../../store/layout";
import type { SessionTimelineEntry, DurableSubagentReview, DurableSubagentMerge, FeedItem, ListedSession } from "../../lib/types";
import { type ReviewMergeFilter, buildReviewMergeSummary, defaultReviewMergeJobId, shouldAutoLoadReview } from "./reviewMergeCenter";
import { useConversationLayoutStore, type DockTab, DOCK_TABS } from "./layout/layoutStore";
import { useBrowserViewStore } from "../browser/browserViewStore";
import { useSideQuestionStore } from "./sideQuestionStore";
import { getMeta, openSession, getNote, saveNote, getSnapshot, getSessionTimeline, getSessionTimelinePage, getSessionCompactions, listSessionSubagents, listSessionLongTasks, listPackageCommands, listCommands, listPackageRoles, getSessionContextInspector, getSessionContextUsage, getActiveSessionSkills, getModels, listSessions, approveSessionPermission, denySessionPermission, deleteSession, renameSession, APIError, cancelSessionTurn, cancelQueuedTurn, steerQueuedTurn, retrySessionTurn, resumeSessionTurn, setSessionModel, unloadSessionSkill, forkSession, reviewSessionSubagent, cancelSessionSubagent, resumeSessionSubagent, mergeSessionSubagent, runSessionLongTask, cancelSessionLongTask, finalizeSessionLongTaskStory, executeCommand, uploadAttachments, submitMessage, listSkillsCatalog, listSessionSkills, listMCPServers, listAgentTemplates, listControlNodes } from "../../lib/api";
import type { SideQueryPayload, SkillCatalogEntry, Snapshot, TurnCapabilities, TurnDelivery } from "../../lib/types";
import { applyTurnCapabilities } from "./turnCapabilities";
import type { TerminalExecutionConfig } from "../../lib/terminalClient";
import { streamEvents } from "../../lib/sse";
import { isLongTaskRefluxMessage, LongTaskRefluxBubble } from "./LongTaskRefluxBubble";
import { readPersistedRefluxDismissed, writePersistedRefluxDismissed } from "./refluxDismissPersistence";
import { buildTaskOutcomes } from "./taskCenterOutcome";
import { locatorMatchesRoute, buildChatRouteForSession, sessionOpenQueryKey } from "../../lib/chatRoutes";
import { writeClipboardText } from "../../lib/clipboard";
import { type ComposerSubmission, Composer, type ComposerHandle } from "../../components/Composer";
import { VoiceBar } from "../../components/VoiceBar";
import { TaskCenterPanel } from "./TaskCenterPanel";
import { SessionsRail } from "./layout/SessionsRail";
import { VerticalRightOutlined, VerticalLeftOutlined, StopOutlined, CloseOutlined, PlusOutlined, ReloadOutlined, LogoutOutlined, BellOutlined, EditOutlined, EnterOutlined } from "@ant-design/icons";
import { DOCK_TAB_META } from "./layout/DockRail";
import { MessageFeedV2 } from "../../components/MessageFeedV2";
import { FilesPanel } from "../files/FilesPanel";
import { TerminalPanel } from "../terminal/TerminalPanel";
import { PreviewPanel } from "../preview/PreviewPanel";
import { ReviewMergeCenterPanel } from "./ReviewMergeCenterPanel";
import { type TimelineFilterState, defaultTimelineFilters, appendTimelineEvent, mergeChronologicalFeedItems, pendingSendToFeedItem, mergeSubagentItems, subagentJobToFeedItem, collectSubagentJobs, buildContextStatusSummary, shortTurnId } from "../../lib/timelineUtils";
import { compactWorkspaceName, noteContextMetadata, NoteContextBanner } from "./panels/NoteContextBanner";
import { InspectorTabs } from "./panels/InspectorTabs";
import { ApprovalBanner } from "./panels/ApprovalPanels";
import { ContextStatusInline } from "./panels/ContextPanels";
import { SubagentReviewPanel } from "./panels/TurnSubagentPanels";

function makeSessionKey() {
  return crypto.randomUUID();
}

const reasoningEffortOptions = [
  { value: "none", label: "None" },
  { value: "minimal", label: "Minimal" },
  { value: "low", label: "Low" },
  { value: "medium", label: "Medium" },
  { value: "high", label: "High" },
  { value: "xhigh", label: "X High" },
];

import type { ChatLayoutState } from "./useChatLayoutState";
import { isCodexChat } from "./sessionDriver";
export function useChatSessionState(layout: ChatLayoutState) {
  const {
    message,
    routeChannel,
    routeSessionKey,
    searchParams,
    location,
    navigate,
    queryClient,
    screens,
    t,
    token,
    remoteNodeID,
    remoteNodeName,
    clearRemoteNode,
    defaultSessionKey,
    setDefaultSessionKey,
    sessionId,
    historyItems,
    overlayItems,
    pendingSends,
    addPendingSend,
    removePendingSend,
    status,
    running,
    currentTurnId,
    streamConnected,
    setSession,
    syncSnapshot,
    setRunningTurn,
    handleEvent,
    toggleTool,
    setStreamConnected,
    reset,
    sessionsOpen,
    setSessionsOpen,
    inspectorOpen,
    setInspectorOpen,
    inspectorCollapsed,
    openInspector,
    closeInspector,
    inspectorActiveKey,
    setInspectorActiveKey,
    uploadProgress,
    setUploadProgress,
    uploading,
    setUploading,
    queuedComposerFiles,
    setQueuedComposerFiles,
    timelineItems,
    setTimelineItems,
    subagentReview,
    setSubagentReview,
    subagentMergeResult,
    setSubagentMergeResult,
    subagentReviewOpen,
    setSubagentReviewOpen,
    reviewMergeOpen,
    setReviewMergeOpen,
    reviewMergeFilter,
    setReviewMergeFilter,
    reviewMergeSelectedJobId,
    setReviewMergeSelectedJobId,
    reviewSubagentTargetRef,
    reviewMergeAutoLoadJobRef,
    channelFilter,
    setChannelFilter,
    notifyArmed,
    setNotifyArmed,
    pendingModelProfileID,
    setPendingModelProfileID,
    pendingReasoningEffort,
    setPendingReasoningEffort,
    timelineFilters,
    setTimelineFilters,
    timelineCursor,
    setTimelineCursor,
    timelineCursorStack,
    setTimelineCursorStack,
    openTaskCenterPanel,
    refluxDismissed,
    setRefluxDismissed,
    scrollerRef,
    composerRef,
    stickToBottom,
    setStickToBottom,
    stickToBottomRef,
    handleFeedScroll,
    v2LeftCollapsed,
    v2RightCollapsed,
    v2ActiveDockTab,
    v2LeftWidth,
    v2RightWidth,
    v2ToggleLeft,
    v2ToggleRight,
    v2CloseRight,
    v2SetActiveDockTab,
    v2SetLeftWidth,
    v2SetRightWidth,
    v2SessionSearch,
    setV2SessionSearch,
    filesFocusPath,
    setFilesFocusPath,
    mountedDockTabs,
    setMountedDockTabs,
    toggleNotifyMe,
    terminalTabs,
    setTerminalTabs,
    activeTerminal,
    setActiveTerminal,
    addTerminalTab,
    closeTerminalTab,
    beginV2LeftResize,
    beginV2RightResize,
  } = layout;


  const metaQuery = useQuery({ queryKey: ["meta"], queryFn: getMeta });
  const nativeSessionEnabled = !isCodexChat(routeChannel);
  const authRequired = metaQuery.data?.auth_required ?? false;
  const routeUserId = searchParams.get("user_id");
  const noteContextId = searchParams.get("note_id")?.trim() || "";
  const workspaceDirParam = searchParams.get("workspace_dir")?.trim() || "";
  const modeParam = searchParams.get("mode")?.trim() || "";
  const templateParam = searchParams.get("template")?.trim() || "";
  const skillsParam = searchParams.get("skills")?.trim() || "";
  const execModeParam = searchParams.get("exec_mode")?.trim() || "";
  const sessionKey = routeSessionKey || defaultSessionKey || "";
  const sessionLocator = useMemo(() => {
    const metadata: Record<string, string> = {};
    if (workspaceDirParam) {
      metadata.project_dir = workspaceDirParam;
    }
    if (modeParam) {
      metadata.mode = modeParam;
    }
    if (templateParam) {
      metadata.template = templateParam;
    }
    if (skillsParam) {
      metadata.requested_skills = skillsParam;
    }
    if (execModeParam) {
      metadata.exec_mode = execModeParam;
    }
    return {
      channel: routeChannel || "web",
      key: sessionKey,
      ...(routeUserId ? { user_id: routeUserId } : {}),
      ...(Object.keys(metadata).length > 0 ? { metadata } : {}),
    };
  }, [routeChannel, routeUserId, sessionKey, workspaceDirParam, modeParam, templateParam, skillsParam, execModeParam]);

  const openQuery = useQuery({
    queryKey: sessionOpenQueryKey(token, sessionLocator),
    enabled: nativeSessionEnabled && !!sessionKey && (!authRequired || !!token),
    queryFn: async () => openSession(token || null, sessionLocator),
    // Session identity resolves once; a short freshness window makes repeated
    // switches back to the same session (and hover-prefetched warm-ups in
    // ChatPageView) serve from cache instead of re-issuing the disk-loading
    // POST /sessions on every navigation.
    staleTime: 30 * 1000,
  });

  // Installed-skill catalog for the new-chat skill picker (skills install
  // globally, so this is independent of any session).
  const skillsCatalogQuery = useQuery({
    queryKey: ["skills-catalog", token],
    enabled: nativeSessionEnabled && (!authRequired || !!token),
    queryFn: () => listSkillsCatalog(token || null),
  });
  const mcpServersQuery = useQuery({
    queryKey: ["mcp-servers", token],
    enabled: nativeSessionEnabled && (!authRequired || !!token),
    queryFn: () => listMCPServers(token || null),
    staleTime: 60_000,
  });
  const templatesQuery = useQuery({
    queryKey: ["agent-templates", token],
    enabled: nativeSessionEnabled && (!authRequired || !!token),
    queryFn: () => listAgentTemplates(token || null),
  });
  // Center-reachable nodes for the new-chat "execution node" picker: selecting
  // a node id makes the new session run its tools on that remote node
  // (RemoteSandbox, docs/remote-sandbox-design.md) instead of locally.
  const nodesQuery = useQuery({
    queryKey: ["control-nodes", token],
    enabled: nativeSessionEnabled && (!authRequired || !!token),
    queryFn: () => listControlNodes(token || null),
  });
  // Selected agent template (talent market) for the current chat route:
  // shown in the topbar chip and on assistant message avatars/headers.
  const activeTemplate = useMemo(
    () => (templatesQuery.data ?? []).find((tpl) => tpl.id === templateParam) ?? null,
    [templatesQuery.data, templateParam],
  );

  // Resolve the session's working directory from locator metadata,
  // falling back to the service-level workspace_dir from /meta.
  const sessionWorkspaceDir = useMemo(() => {
    const locatorDir = openQuery.data?.locator?.metadata?.project_dir?.trim();
    if (locatorDir) return locatorDir;
    return metaQuery.data?.workspace_dir?.trim() || ".";
  }, [openQuery.data, metaQuery.data]);

  // Build execution config for terminal — derives from /meta which now
  // carries tools.execution.* settings. Falls back to local mode.
  // Session-level exec_mode=relay:<node> wins: only the terminal (a tool)
  // is routed through the center proxy to the remote node; the agent loop
  // itself stays local (no global nodeContext is touched).
  const terminalExecution = useMemo<TerminalExecutionConfig>(() => {
    const sessionExecMode =
      openQuery.data?.locator?.metadata?.exec_mode?.trim() || execModeParam;
    if (sessionExecMode?.startsWith("relay:")) {
      const relayNode = sessionExecMode.slice("relay:".length).trim();
      if (relayNode) return { mode: "relay", relayNode };
    }
    const mode = metaQuery.data?.execution_mode;
    if (!mode || mode === "local") return {};
    return {
      mode,
      sshTarget: metaQuery.data?.ssh_target ?? undefined,
      sshWorkspace: metaQuery.data?.ssh_workspace ?? undefined,
      sshOptions: metaQuery.data?.ssh_options?.length ? metaQuery.data.ssh_options : undefined,
      dockerImage: metaQuery.data?.docker_image ?? undefined,
      dockerNetwork: metaQuery.data?.docker_network ?? undefined,
    };
  }, [metaQuery.data, openQuery.data?.locator?.metadata?.exec_mode, execModeParam]);

  const noteContextQuery = useQuery({
    queryKey: ["note-context", token, noteContextId],
    enabled: !!noteContextId && (!authRequired || !!token),
    queryFn: () => getNote(token || null, noteContextId),
  });
  const saveMessageToNoteMutation = useMutation({
    mutationFn: async (item: FeedItem) => {
      // Grouped V2 turns store the answer in finalBody; copy/save use only that.
      const body = (item.finalBody ?? item.body).trim();
      if (!body) {
        throw new Error("No message text to save.");
      }
      const currentNote = noteContextQuery.data;
      if (currentNote) {
        const nextContent = [currentNote.content.trim(), body].filter(Boolean).join("\n\n");
        return saveNote(token || null, {
          id: currentNote.id,
          title: currentNote.title,
          summary: currentNote.summary,
          tags: currentNote.tags,
          content: nextContent,
        });
      }
      return saveNote(token || null, {
        title: item.summary || "Assistant note",
        summary: item.summary,
        tags: ["chat"],
        content: body,
      });
    },
    onSuccess: async (note) => {
      void message.success(noteContextQuery.data ? t("chat.savedToCurrentNote") : t("chat.savedAsNote"));
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["notes", token] }),
        queryClient.invalidateQueries({ queryKey: ["note-context", token, note.id] }),
      ]);
    },
    onError: (error) => {
      message.error(error instanceof Error ? error.message : String(error));
    },
  });

  useEffect(() => {
    if (openQuery.data) {
      setSession(openQuery.data.session_id, sessionKey);
      // A side question belongs to one conversation; drop the others so the
      // panel and the feed cannot show another session's answers.
      useSideQuestionStore.getState().retainSession(openQuery.data.session_id);
    }
  }, [openQuery.data, sessionKey, setSession]);

  const snapshotQuery = useQuery({
    queryKey: ["snapshot", token, openQuery.data?.session_id],
    enabled: !!openQuery.data?.session_id && (!authRequired || !!token),
    queryFn: async () => getSnapshot(token || null, openQuery.data!.session_id),
  });

  const snapshotMessages = snapshotQuery.data?.display_messages ?? snapshotQuery.data?.messages;
  const snapshotRunning = snapshotQuery.data?.running;
  const snapshotActiveTurn = snapshotQuery.data?.active_turn_id;
  useEffect(() => {
    if (snapshotRunning !== undefined) {
      syncSnapshot(snapshotMessages ?? [], snapshotRunning, snapshotActiveTurn);
    }
  }, [snapshotMessages, snapshotRunning, snapshotActiveTurn, syncSnapshot]);

  // Session switch in progress: the route key changed and the target session's
  // snapshot has not rendered yet. `openQuery.isPending` covers the slow
  // openSession POST (the multi-second wait), the guarded second clause covers
  // the first snapshot fetch for a session not in the query cache. The guard
  // `!!openQuery.data?.session_id` keeps the veil from sticking when
  // openSession itself failed (a disabled snapshot query reports pending but
  // must not hold the overlay). While true, the chat feed is veiled with a
  // spinner so switching sessions never looks frozen.
  const switchingSession =
    openQuery.isPending || (!!openQuery.data?.session_id && snapshotQuery.isPending);

  const timelineQuery = useQuery({
    queryKey: ["timeline", token, openQuery.data?.session_id],
    enabled: !!openQuery.data?.session_id && (!authRequired || !!token),
    // Fetch the full recorder window (1000, matching the backend's in-memory
    // timeline capacity) so the tool-log/text reconstruction in the feed sees
    // all turns' events on re-entry instead of only the most recent 200.
    queryFn: async () => getSessionTimeline(token || null, openQuery.data!.session_id, 1000),
  });

  // Compaction history is fetched from a dedicated endpoint (not the 80-item
  // timeline window) so early compactions that fell out of the recorder
  // rolling window are still visible.
  const compactionsQuery = useQuery({
    queryKey: ["compactions", token, openQuery.data?.session_id],
    enabled: !!openQuery.data?.session_id && (!authRequired || !!token),
    queryFn: async () => getSessionCompactions(token || null, openQuery.data!.session_id),
  });

  const currentTimelineTurnId = currentTurnId || snapshotQuery.data?.active_turn_id || "";
  const effectiveTimelineTurnId = timelineFilters.currentTurnOnly ? currentTimelineTurnId : timelineFilters.turnId;
  const timelinePageQuery = useQuery({
    queryKey: ["timeline-page", token, openQuery.data?.session_id, timelineFilters, effectiveTimelineTurnId, timelineCursor],
    enabled: !!openQuery.data?.session_id && (!authRequired || !!token),
    queryFn: async () =>
      getSessionTimelinePage(token || null, openQuery.data!.session_id, {
        limit: timelineFilters.limit,
        cursor: timelineCursor,
        types: timelineFilters.types,
        q: timelineFilters.q,
        jobId: timelineFilters.jobId,
        turnId: effectiveTimelineTurnId,
      }),
  });

  const subagentsQuery = useQuery({
    queryKey: ["subagents", token, openQuery.data?.session_id],
    enabled: !!openQuery.data?.session_id && (!authRequired || !!token),
    queryFn: async () => listSessionSubagents(token || null, openQuery.data!.session_id),
  });

  const longTasksQuery = useQuery({
    queryKey: ["longtasks", token, openQuery.data?.session_id],
    enabled: !!openQuery.data?.session_id && (!authRequired || !!token),
    queryFn: async () => listSessionLongTasks(token || null, openQuery.data!.session_id),
    // A2: while any longtask is still running/pending, poll every 3s so the
    // DAG diagram (node status/verdict) stays live without a page refresh.
    refetchInterval: (query) => {
      const items = query.state.data ?? [];
      const active = items.some((lt) => lt.running > 0 || lt.pending > 0 || lt.status === "running");
      return active ? 3000 : false;
    },
  });

  const packageCommandsQuery = useQuery({
    queryKey: ["package-commands", token],
    enabled: nativeSessionEnabled && (!authRequired || !!token),
    queryFn: async () => listPackageCommands(token || null, false),
  });

  const builtinCommandsQuery = useQuery({
    queryKey: ["builtin-commands", token],
    enabled: nativeSessionEnabled && (!authRequired || !!token),
    queryFn: async () => listCommands(token || null),
    staleTime: 5 * 60 * 1000,
  });

  const packageRolesQuery = useQuery({
    queryKey: ["package-roles", token],
    enabled: nativeSessionEnabled && (!authRequired || !!token),
    queryFn: async () => listPackageRoles(token || null, false),
  });

  const contextInspectorQuery = useQuery({
    queryKey: ["context-inspector", token, openQuery.data?.session_id],
    enabled: !!openQuery.data?.session_id && (!authRequired || !!token),
    queryFn: async () => getSessionContextInspector(token || null, openQuery.data!.session_id),
    // Rebuilding prompts and memory previews is expensive. Refresh this full
    // snapshot initially and after explicit invalidations, not during loops.
    staleTime: 30_000,
  });
  const contextUsageQuery = useQuery({
    queryKey: ["context-usage", token, openQuery.data?.session_id],
    enabled: !!openQuery.data?.session_id && (!authRequired || !!token),
    queryFn: async () => getSessionContextUsage(token || null, openQuery.data!.session_id),
    // Provider counters are cheap to read and remain live while a turn runs.
    refetchInterval: running || snapshotQuery.data?.running ? 5000 : false,
  });
  const activeSkillsQuery = useQuery({
    queryKey: ["skills-active", token, openQuery.data?.session_id],
    enabled: !!openQuery.data?.session_id && (!authRequired || !!token),
    queryFn: async () => getActiveSessionSkills(token || null, openQuery.data!.session_id),
  });
  const sessionSkillsQuery = useQuery({
    queryKey: ["skills-catalog", token, openQuery.data?.session_id],
    enabled: !!openQuery.data?.session_id && (!authRequired || !!token),
    queryFn: async () => listSessionSkills(token || null, openQuery.data!.session_id),
    staleTime: 30_000,
  });

  const modelsQuery = useQuery({
    queryKey: ["models", token, openQuery.data?.session_id],
    enabled: !!openQuery.data?.session_id && (!authRequired || !!token),
    queryFn: async () => getModels(token || null, openQuery.data!.session_id),
  });

  useEffect(() => {
    if (timelineQuery.data) {
      setTimelineItems(timelineQuery.data);
      return;
    }
    if (snapshotQuery.data?.timeline) {
      setTimelineItems(snapshotQuery.data.timeline);
    }
  }, [snapshotQuery.data?.timeline, timelineQuery.data]);

  const sessionsQuery = useQuery({
    queryKey: ["sessions", token, remoteNodeID],
    enabled: nativeSessionEnabled && (!authRequired || !!token),
    queryFn: async () => listSessions(token || null),
    // Retry twice on failure — especially important for remote nodes that
    // may be slow to become ready after a node switch or page load.
    retry: 2,
    // Session metadata changes far less often than chat snapshots. Keep the
    // assembled list warm across route/session switches; explicit mutations
    // and turn completion invalidate it when metadata can actually change.
    staleTime: 5 * 60 * 1000,
    gcTime: 30 * 60 * 1000,
  });

  // 修复 bug：从其它页面（如「任务看板」）切到「聊天」不应自动新建对话。
  // 裸 /chat（无 routeSessionKey）时，等会话列表加载完成后恢复到最近一次活跃会话；
  // 仅当确实没有任何历史会话时才新建。用 buildChatRouteForSession 走完整 locator
  // 身份编码，避免「跳转开成新会话」（此前 db1e687/ad9b722 修过同类根因）。
  useEffect(() => {
    if (!nativeSessionEnabled) return;
    if (routeSessionKey && routeChannel) {
      return;
    }
    if (sessionsQuery.isPending || sessionsQuery.isLoading) {
      // 列表还在拉取，先不决策，避免把「切回聊天」误判成「新建对话」。
      return;
    }
    if (authRequired && !token) {
      // 未认证时无法可靠恢复/创建会话，交给 openQuery 的 guard 处理。
      return;
    }
    const sessions = sessionsQuery.data ?? [];
    const mostRecent = [...sessions].sort(
      (left, right) => new Date(right.updated_at).getTime() - new Date(left.updated_at).getTime(),
    )[0];
    if (mostRecent) {
      // 复用最近一次活跃会话（完整 locator 身份编码跳转，避免开成新会话）。
      navigate(buildChatRouteForSession(mostRecent), { replace: true });
      return;
    }
    // 没有任何历史会话（首次使用）才新建一个。
    const next = makeSessionKey();
    setDefaultSessionKey(next);
    navigate(`/chat/web/${next}`, { replace: true });
  }, [
    nativeSessionEnabled,
    authRequired,
    navigate,
    routeChannel,
    routeSessionKey,
    setDefaultSessionKey,
    sessionsQuery.data,
    sessionsQuery.isLoading,
    sessionsQuery.isPending,
    token,
  ]);

  useEffect(() => {
    const opened = openQuery.data;
    if (!opened?.session_id) {
      return;
    }
    // Opening/switching a session must not refetch the whole rail. Upsert a
    // newly-created session locally; existing sessions keep their cached title
    // and timestamps until the next meaningful refresh.
    queryClient.setQueryData<ListedSession[]>(["sessions", token, remoteNodeID], (current) => {
      if (current?.some((item) => item.session_id === opened.session_id)) {
        return current;
      }
      const now = opened.updated_at || opened.created_at || new Date().toISOString();
      return [
        {
          session_id: opened.session_id,
          locator: opened.locator,
          title: "New chat",
          created_at: opened.created_at || now,
          updated_at: now,
          last_activity_at: now,
        },
        ...(current ?? []),
      ];
    });
  }, [openQuery.data, queryClient, remoteNodeID, token]);

  // Remote node switch: sessions are naturally isolated by remoteNodeID in
  // their query key. Models still need explicit invalidation because their
  // existing query keys are session-scoped rather than node-scoped.
  useEffect(() => {
    // The sessions query already includes remoteNodeID, so switching nodes
    // naturally selects/fetches the correct cache entry without invalidating
    // and rebuilding every previously cached session list.
    void queryClient.invalidateQueries({ queryKey: ["models", token] });
  }, [queryClient, remoteNodeID, token]);

  useEffect(() => {
    setPendingModelProfileID(null);
    setTimelineItems([]);
    setTimelineFilters(defaultTimelineFilters());
    setTimelineCursor("");
    setTimelineCursorStack([]);
  }, [openQuery.data?.session_id]);

  useEffect(() => {
    if (!nativeSessionEnabled || !sessionId || (!token && authRequired)) {
      setStreamConnected(false);
      return;
    }
    const controller = new AbortController();
    let reconnectTimer: number | undefined;
    let connectedOnce = false;
    const connect = async () => {
      try {
        setStreamConnected(false);
        await streamEvents(
          sessionId,
          token || null,
          controller.signal,
          (event) => {
            // Guard against stale events from a previous session's stream:
            // the closure `sessionId` can lag behind the store during a
            // session switch (cleanup is async), so read the authoritative
            // session id from the store instead.
            const currentSessionId = useChatStore.getState().sessionId;
            if (event.session_id && currentSessionId && event.session_id !== currentSessionId) {
              return;
            }
            if (event.type === "turn_capabilities_changed") {
              const turnId = event.turn_id;
              const capabilities = event.payload as TurnCapabilities | undefined;
              if (!turnId || !capabilities) return;
              const key = ["snapshot", token, sessionId];
              const current = queryClient.getQueryData<Snapshot>(key);
              const updated = applyTurnCapabilities(current, turnId, capabilities);
              if (updated !== current) {
                queryClient.setQueryData(key, updated);
              } else if (!current?.turns?.some((turn) => turn.id === turnId)) {
                void queryClient.invalidateQueries({ queryKey: key });
              }
              return;
            }
            if (event.type.startsWith("side_query_")) {
              // Side-question events are panel-only and return EARLY: the backend
              // refuses to journal them, so letting them reach appendTimelineEvent
              // would show a "conversation" entry that does not exist in history —
              // and the model would not remember it on the next turn. Same early
              // return shape as turn_capabilities_changed / browser.step.
              const payload = (event.payload ?? {}) as SideQueryPayload;
              const id = event.side_query_id || payload.side_query_id || "";
              if (id) {
                const store = useSideQuestionStore.getState();
                if (event.type === "side_query_started") {
                  store.begin(id, currentSessionId || sessionId, payload.question ?? "");
                } else if (event.type === "side_query_delta") {
                  if (payload.delta) store.applyDelta(id, currentSessionId || sessionId, payload.delta);
                } else if (event.type === "side_query_completed") {
                  store.complete(id, currentSessionId || sessionId, payload.answer ?? "", {
                    model: payload.model,
                    suppressedToolCalls: payload.suppressed_tool_calls,
                    durationMs: payload.duration_ms,
                  });
                } else {
                  store.fail(id, currentSessionId || sessionId, payload.error || "side query failed");
                }
              }
              return;
            }
            if (event.type === "browser.step") {
              // Action-log events are panel-only: they never enter the timeline.
              // A long script emits hundreds of steps and appendTimelineEvent keeps
              // a 1000-entry window, so letting them in would evict real
              // conversation events (tool calls, replies) instead of showing
              // progress. Same early-return shape as turn_capabilities_changed.
              const payload = (event.payload ?? {}) as {
                index?: number;
                op?: string;
                target?: string;
                ok?: boolean;
                ms?: number;
                error?: string;
              };
              useBrowserViewStore.getState().addStep({
                index: payload.index ?? 0,
                op: payload.op ?? "step",
                target: payload.target,
                ok: payload.ok !== false,
                ms: payload.ms ?? 0,
                error: payload.error,
              });
              return;
            }
            if (event.type === "tool_call_finished") {
              // The tool result is the authoritative end of a run; without this
              // the panel would keep claiming "Running" after the script
              // returned (steps arrive asynchronously and the last one is not a
              // terminator).
              const payload = (event.payload ?? {}) as { name?: string };
              if (payload.name === "browser") {
                useBrowserViewStore.getState().setRunning(false);
              }
            }
            handleEvent(event);
            setTimelineItems((current) => appendTimelineEvent(current, event));
            // Browser use 联动（后端 P1 事件）：Agent 操作 browser 工具时记录
            // 视图并自动激活 Browser dock 面板（follow 开启时）。
            if (event.type === "browser.view") {
              const payload = (event.payload ?? {}) as { sessionID?: string; pageID?: string; url?: string; title?: string };
              useBrowserViewStore.getState().setView({
                pageID: payload.pageID,
                url: payload.url,
                title: payload.title,
              });
              if (useBrowserViewStore.getState().follow) {
                useConversationLayoutStore.getState().activateDockTab("browser");
              }
            }
            if (event.type === "user_message_accepted") {
              queryClient.setQueryData<ListedSession[]>(["sessions", token, remoteNodeID], (current) =>
                current?.map((item) =>
                  item.session_id === sessionId
                    ? { ...item, running: true, updated_at: event.timestamp, last_activity_at: event.timestamp }
                    : item,
                ) ?? current,
              );
            }
            if (event.type === "snapshot_ready") {
              void queryClient.invalidateQueries({ queryKey: ["snapshot", token, sessionId] });
              void queryClient.invalidateQueries({ queryKey: ["timeline", token, sessionId] });
              void queryClient.invalidateQueries({ queryKey: ["timeline-page", token, sessionId] });
              void queryClient.invalidateQueries({ queryKey: ["compactions", token, sessionId] });
              void queryClient.invalidateQueries({ queryKey: ["subagents", token, sessionId] });
              void queryClient.invalidateQueries({ queryKey: ["context-inspector", token, sessionId] });
              void queryClient.invalidateQueries({ queryKey: ["context-usage", token, sessionId] });
              void queryClient.invalidateQueries({ queryKey: ["skills-active", token, sessionId] });
              void queryClient.invalidateQueries({ queryKey: ["skills-catalog", token, sessionId] });
            }
            // Refresh list metadata once per completed turn (title, activity,
            // running badge), not on every snapshot/tool checkpoint.
            if (event.type === "turn_completed") {
              const { delivery } = (event.payload ?? {}) as { delivery?: TurnDelivery };
              if (delivery?.id && event.turn_id) {
                queryClient.setQueryData<Snapshot>(["snapshot", token, sessionId], (current) => {
                  if (!current?.turns) return current;
                  return {
                    ...current,
                    turns: current.turns.map((turn) => turn.id === event.turn_id && Date.parse(turn.updated_at) <= Date.parse(event.timestamp)
                      ? { ...turn, delivery }
                      : turn),
                  };
                });
              }
              // Agent-maintained resources/plan/checkpoint live on the desktop,
              // not in the chat snapshot. Refresh the same node's active views.
              void queryClient.invalidateQueries({ queryKey: ["work-context", token ?? "", remoteNodeID ?? ""] });
              queryClient.setQueryData<ListedSession[]>(["sessions", token, remoteNodeID], (current) =>
                current?.map((item) => (item.session_id === sessionId ? { ...item, running: false } : item)) ?? current,
              );
              void queryClient.invalidateQueries({ queryKey: ["sessions", token, remoteNodeID] });
              void queryClient.invalidateQueries({ queryKey: ["context-usage", token, sessionId] });
            }
            if (event.type === "subagent_job_updated") {
              void queryClient.invalidateQueries({ queryKey: ["subagents", token, sessionId] });
              void queryClient.invalidateQueries({ queryKey: ["longtasks", token, sessionId] });
              void queryClient.invalidateQueries({ queryKey: ["timeline-page", token, sessionId] });
            }
          },
          () => {
            setStreamConnected(true);
            const recoveredConnection = connectedOnce;
            connectedOnce = true;
            if (!recoveredConnection) {
              // Initial connection (including a normal session switch): the
              // session-scoped queries are already loading and the warm rail
              // must not be invalidated.
              return;
            }
            // Actual service/network recovery: resync caches without a page
            // reload. This path runs only when this same stream reconnects.
            // Active replay rebuilds the current turn's streamed text.
            useChatStore.getState().clearActiveTurnStream();
            void queryClient.invalidateQueries({ queryKey: ["snapshot", token, sessionId] });
            void queryClient.invalidateQueries({ queryKey: ["timeline", token, sessionId] });
            void queryClient.invalidateQueries({ queryKey: ["timeline-page", token, sessionId] });
            void queryClient.invalidateQueries({ queryKey: ["context-inspector", token, sessionId] });
            void queryClient.invalidateQueries({ queryKey: ["context-usage", token, sessionId] });
            void queryClient.invalidateQueries({ queryKey: ["sessions", token, remoteNodeID] });
          },
        );
      } catch {
        // Both a failed request and a closed stream re-enter the reconnect loop.
      } finally {
        if (!controller.signal.aborted) {
          setStreamConnected(false);
          reconnectTimer = window.setTimeout(connect, 1500);
        }
      }
    };
    void connect();
    return () => {
      controller.abort();
      if (reconnectTimer) {
        window.clearTimeout(reconnectTimer);
      }
      setStreamConnected(false);
    };
  }, [nativeSessionEnabled, authRequired, handleEvent, queryClient, remoteNodeID, sessionId, setStreamConnected, token]);
  return {
    metaQuery,
    authRequired,
    routeUserId,
    noteContextId,
    workspaceDirParam,
    modeParam,
    templateParam,
    skillsParam,
    execModeParam,
    sessionKey,
    sessionLocator,
    openQuery,
    skillsCatalogQuery,
    mcpServersQuery,
    templatesQuery,
    nodesQuery,
    activeTemplate,
    sessionWorkspaceDir,
    terminalExecution,
    noteContextQuery,
    saveMessageToNoteMutation,
    snapshotQuery,
    switchingSession,
    timelineQuery,
    compactionsQuery,
    currentTimelineTurnId,
    effectiveTimelineTurnId,
    timelinePageQuery,
    subagentsQuery,
    longTasksQuery,
    packageCommandsQuery,
    builtinCommandsQuery,
    packageRolesQuery,
    contextInspectorQuery,
    contextUsageQuery,
    activeSkillsQuery,
    sessionSkillsQuery,
    modelsQuery,
    sessionsQuery,
  };
}

export type ChatSessionState = ReturnType<typeof useChatSessionState>;
