import { App as AntApp, Avatar, Grid, Space, Tooltip, Button, Divider, Typography, Alert, Select, Badge, Drawer, Spin, Tag } from "antd";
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
import { classifyChatLink } from "../../lib/chatLinks";
import { getMeta, openSession, getNote, saveNote, getSnapshot, getSessionTimeline, getSessionTimelinePage, getSessionCompactions, listSessionSubagents, listSessionLongTasks, listPackageCommands, listCommands, listPackageRoles, getSessionContextInspector, getActiveSessionSkills, getModels, listSessions, approveSessionPermission, denySessionPermission, deleteSession, renameSession, APIError, cancelSessionTurn, cancelQueuedTurn, steerQueuedTurn, retrySessionTurn, resumeSessionTurn, setSessionModel, unloadSessionSkill, forkSession, reviewSessionSubagent, cancelSessionSubagent, resumeSessionSubagent, mergeSessionSubagent, runSessionLongTask, cancelSessionLongTask, finalizeSessionLongTaskStory, executeCommand, uploadAttachments, submitMessage, listSkillsCatalog, listAgentTemplates } from "../../lib/api";
import type { SkillCatalogEntry } from "../../lib/types";
import type { TerminalExecutionConfig } from "../../lib/terminalClient";
import { streamEvents } from "../../lib/sse";
import { isLongTaskRefluxMessage, LongTaskRefluxBubble } from "./LongTaskRefluxBubble";
import { readPersistedRefluxDismissed, writePersistedRefluxDismissed } from "./refluxDismissPersistence";
import { buildTaskOutcomes } from "./taskCenterOutcome";
import { locatorMatchesRoute, buildChatRouteForSession } from "../../lib/chatRoutes";
import { writeClipboardText } from "../../lib/clipboard";
import { type ComposerSubmission, Composer, type ComposerHandle } from "../../components/Composer";
import { VoiceBar } from "../../components/VoiceBar";
import { TaskCenterPanel } from "./TaskCenterPanel";
import { ChatLeftRail } from "./layout/ChatLeftRail";
import { VerticalRightOutlined, VerticalLeftOutlined, StopOutlined, CloseOutlined, PlusOutlined, ReloadOutlined, LogoutOutlined, BellOutlined, EditOutlined, EnterOutlined } from "@ant-design/icons";
import { DOCK_TAB_META } from "./layout/DockRail";
import { MessageFeedV2 } from "../../components/MessageFeedV2";
import { FilesPanel } from "../files/FilesPanel";
import { WorkDesktopPanel } from "../workdesktop/WorkDesktopPanel";
import { TerminalPanel } from "../terminal/TerminalPanel";
import { PreviewPanel } from "../preview/PreviewPanel";
import { BrowserPanel } from "../browser/BrowserPanel";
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

import type { ChatPageController } from "./ChatPage";
import { isCodexChat } from "./sessionDriver";
import { CodexConversationPanel } from "./codex/CodexConversationPanel";

export function ChatPageView({ controller }: { controller: ChatPageController }) {
  const codex = isCodexChat(controller.routeChannel);
  // Used by the rail's "this workspace belongs to the operator" prompt: clearing the
  // credential returns to the gate, where the shared token can be chosen instead.
  const clearToken = useSettingsStore((state) => state.clearToken);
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
    canLoadEarlierHistory,
    isLoadingEarlierHistory,
    loadEarlierHistory,
    toggleFeedTool,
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
    previewAddress,
    setPreviewAddress,
    previewAddressRequestID,
    setPreviewAddressRequestID,
    v2ActivateDockTab,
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
    sessionSkillsQuery,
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
    contextUsage,
    activeSkillsQuery,
    modelsQuery,
    sessionsQuery,
    items,
    v2Items,
    v2ItemsWithPending,
    refluxBubbles,
    subagentJobs,
    reviewMergeSummary,
    pendingPermissions,
    turnRecords,
    queuedTurns,
    taskOutcomes,
    contextInspector,
    contextStatus,
    sortedSessions,
    channels,
    filteredSessions,
    currentSession,
    compactHeader,
    sessionTitle,
    modelName,
    selectedProfileID,
    selectedProfile,
    sessionReasoningEffort,
    selectedReasoningEffort,
    modelGroupOptions,
    activeModelLabel,
    modelScopeLabel,
    modelScopeColor,
    workspaceDir,
    headerWorkspace,
    headerSubtitle,
    copySessionInfo,
    approvePermissionMutation,
    denyPermissionMutation,
    deleteSessionMutation,
    renameSessionMutation,
    cancelTurnMutation,
    cancelQueuedMutation,
    steerQueuedMutation,
    retryTurnMutation,
    resumeTurnMutation,
    modelMutation,
    acpAgentID,
    acpModelOptions,
    acpModelsLoading,
    acpModelMutation,
    selectedACPAgentModel,
    acpReasoningEffortOptions,
    acpReasoningEffortMutation,
    selectedACPAgentReasoningEffort,
    unloadSkillMutation,
    forkMutation,
    refreshSubagentViews,
    refreshLongTaskViews,
    reviewSubagentMutation,
    cancelSubagentMutation,
    resumeSubagentMutation,
    mergeSubagentMutation,
    runLongTaskMutation,
    cancelLongTaskMutation,
    finalizeLongTaskMutation,
    reviewSubagentInDrawer,
    reviewSubagentInCenter,
    openReviewMergeCenter,
    onSend,
    createSession,
    clearNoteContext,
    authError,
    updateTimelineFilters,
    goToNextTimelinePage,
    goToPreviousTimelinePage,
  } = controller;
  const slashCommandCandidates = useMemo(
    () => ({
      skills: sessionSkillsQuery.data ?? [],
      activeSkills: activeSkillsQuery.data ?? [],
      mcpServers: mcpServersQuery.data?.servers ?? [],
    }),
    [activeSkillsQuery.data, mcpServersQuery.data, sessionSkillsQuery.data],
  );
  const requestEarlierHistory = useCallback(() => {
    stickToBottomRef.current = false;
    setStickToBottom(false);
    void loadEarlierHistory();
  }, [loadEarlierHistory, setStickToBottom, stickToBottomRef]);

  // Opening a link from the conversation must not TOGGLE the dock. A tab click
  // is a user toggling, a link click is an instruction to show something, so it
  // uses activateDockTab (which never collapses the tab it just opened).
  const openPreviewLink = useCallback(
    (url: string) => {
      setPreviewAddress(url);
      // Bump the request id even for a repeated url: the panel may have been
      // manually pointed elsewhere since the last click.
      setPreviewAddressRequestID((id) => id + 1);
      v2ActivateDockTab("preview");
    },
    [setPreviewAddress, setPreviewAddressRequestID, v2ActivateDockTab],
  );

  // Reuses the established Files focus channel (the same one the Changes card
  // uses), so the tree expands the ancestor chain and the file is previewed.
  // A path that turns out not to exist is NOT silently swallowed: FilesPanel
  // already renders its read error in place (previewError alert), which is the
  // error branch this hand-off relies on.
  const openFileInFiles = useCallback(
    (path: string) => {
      setFilesFocusPath(path);
      v2ActivateDockTab("files");
    },
    [setFilesFocusPath, v2ActivateDockTab],
  );

  /** Decide where one clicked conversation link goes. false = leave the default
   *  new-window behaviour alone (external scheme, or a path outside the workspace). */
  const handleOpenLink = useCallback(
    (href: string) => {
      const target = classifyChatLink(href, sessionWorkspaceDir);
      if (!target) {
        return false;
      }
      if (target.kind === "web") {
        openPreviewLink(target.url);
        return true;
      }
      openFileInFiles(target.path);
      return true;
    },
    [openFileInFiles, openPreviewLink, sessionWorkspaceDir],
  );
  const handleChatFeedScroll = useCallback(() => {
    handleFeedScroll();
    const scroller = scrollerRef.current;
    if (scroller && scroller.scrollTop <= 64 && canLoadEarlierHistory && !isLoadingEarlierHistory) {
      requestEarlierHistory();
    }
  }, [canLoadEarlierHistory, handleFeedScroll, isLoadingEarlierHistory, requestEarlierHistory, scrollerRef]);

  const inspectorPanel = (
    <InspectorTabs
      activeKey={inspectorActiveKey}
      subagentRecords={subagentsQuery.data ?? []}
      onActiveKeyChange={setInspectorActiveKey}
      onCollapseInspector={v2CloseRight}
      taskCenterPanel={(
        <TaskCenterPanel
          outcomes={taskOutcomes}
          collapsed={false}
          onCollapsedChange={() => {
            closeInspector();
            setInspectorOpen(false);
          }}
          reviewingJobId={reviewSubagentMutation.isPending ? reviewSubagentMutation.variables : undefined}
          mergingJobId={mergeSubagentMutation.isPending ? mergeSubagentMutation.variables : undefined}
          resumingJobId={resumeSubagentMutation.isPending ? resumeSubagentMutation.variables : undefined}
          cancelingJobId={cancelSubagentMutation.isPending ? cancelSubagentMutation.variables : undefined}
          runningWorkflowId={runLongTaskMutation.isPending ? runLongTaskMutation.variables : undefined}
          cancelingLongTask={cancelLongTaskMutation.isPending ? cancelLongTaskMutation.variables : undefined}
          finalizingLongTask={finalizeLongTaskMutation.isPending ? finalizeLongTaskMutation.variables : undefined}
          onReviewSubagent={reviewSubagentInDrawer}
          onMergeSubagent={(jobId) => mergeSubagentMutation.mutate(jobId)}
          onResumeSubagent={(jobId) => resumeSubagentMutation.mutate(jobId)}
          onCancelSubagent={(jobId) => cancelSubagentMutation.mutate(jobId)}
          onRunLongTask={(workflowId) => runLongTaskMutation.mutate(workflowId)}
          onCancelLongTask={(workflowId, nodeId) => cancelLongTaskMutation.mutate({ workflowId, nodeId })}
          onFinalizeLongTask={(workflowId, nodeId) => finalizeLongTaskMutation.mutate({ workflowId, nodeId })}
          onOpenReviewMergeCenter={openReviewMergeCenter}
        />
      )}
      pendingPermissions={pendingPermissions}
      longTasks={longTasksQuery.data ?? []}
      longTasksLoading={longTasksQuery.isLoading || longTasksQuery.isFetching}
      subagentJobs={subagentJobs}
      packageRoles={packageRolesQuery.data ?? []}
      packageRolesLoading={packageRolesQuery.isLoading}
      turnRecords={turnRecords}
      timelineItems={timelineItems}
      compactions={compactionsQuery.data}
      compactionsLoading={compactionsQuery.isLoading || compactionsQuery.isFetching}
      timelinePage={timelinePageQuery.data}
      timelinePageLoading={timelinePageQuery.isLoading || timelinePageQuery.isFetching}
      timelineFilters={timelineFilters}
      currentTurnId={currentTimelineTurnId}
      canPreviousTimelinePage={timelineCursorStack.length > 0}
      timelinePageIndex={timelineCursorStack.length}
      onTimelineFiltersChange={updateTimelineFilters}
      onNextTimelinePage={goToNextTimelinePage}
      onPreviousTimelinePage={goToPreviousTimelinePage}
      contextInspector={contextInspector}
      contextLoading={contextInspectorQuery.isLoading}
      sessionId={openQuery.data?.session_id ?? ""}
      token={token}
      sideQuestionEnabled={!codex}
      activeSkills={activeSkillsQuery.data ?? []}
      activeSkillsLoading={activeSkillsQuery.isLoading}
      unloadingSkill={unloadSkillMutation}
      approving={approvePermissionMutation}
      denying={denyPermissionMutation}
      reviewingSubagent={reviewSubagentMutation}
      cancelingSubagent={cancelSubagentMutation}
      resumingSubagent={resumeSubagentMutation}
      mergingSubagent={mergeSubagentMutation}
      onReviewSubagent={reviewSubagentInDrawer}
      onCancelSubagent={(jobId) => cancelSubagentMutation.mutate(jobId)}
      onResumeSubagent={(jobId) => resumeSubagentMutation.mutate(jobId)}
      onMergeSubagent={(jobId) => mergeSubagentMutation.mutate(jobId)}
      runningLongTask={runLongTaskMutation}
      cancelingLongTask={cancelLongTaskMutation}
      finalizingLongTask={finalizeLongTaskMutation}
      onRunLongTask={(workflowId) => runLongTaskMutation.mutate(workflowId)}
      onCancelLongTask={(workflowId, nodeId) => cancelLongTaskMutation.mutate({ workflowId, nodeId })}
      onFinalizeLongTask={(workflowId, nodeId) => finalizeLongTaskMutation.mutate({ workflowId, nodeId })}
      retrying={retryTurnMutation}
      resuming={resumeTurnMutation}
      onRetryTurn={(turnId) => {
        if (openQuery.data?.session_id) {
          retryTurnMutation.mutate({ sessionId: openQuery.data.session_id, turnId });
        }
      }}
      onResumeTurn={(turnId) => {
        if (openQuery.data?.session_id) {
          resumeTurnMutation.mutate({ sessionId: openQuery.data.session_id, turnId });
        }
      }}
      onUnloadSkill={(skillId) => unloadSkillMutation.mutate(skillId)}
    />
  );

  return (
    <>
        <div className="chat-v2-layout" style={{ "--chat-v2-left-width": v2LeftCollapsed ? "0px" : `${v2LeftWidth}px`, "--chat-v2-right-width": codex ? "0px" : v2RightCollapsed ? "48px" : `${v2RightWidth}px` } as CSSProperties}>
          {/* Left rail: the conversation directory or the work desktop, in the
              SAME column — only the list changes, the centre column stays the chat. */}
          <ChatLeftRail controller={controller} />
          {/* Center: topbar + feed + composer */}
          <div className="chat-v2-center-wrap">
            <div className="chat-v2-topbar">
              <Space size={4} className="chat-v2-topbar-session">
                <Tooltip title={v2LeftCollapsed ? "Expand sidebar" : "Collapse sidebar"}>
                  <Button type="text" size="small" icon={v2LeftCollapsed ? <VerticalRightOutlined /> : <VerticalLeftOutlined />} aria-label="Toggle sidebar" onClick={() => v2ToggleLeft()} />
                </Tooltip>
                <Divider type="vertical" />
                <Tooltip title={t("chat.copySessionInfo")}>
                  <Typography.Text className="chat-v2-topbar-title" strong ellipsis={{ tooltip: codex ? t("codex.title") : sessionTitle }} onClick={() => { if (codex) void writeClipboardText(window.location.href); else void copySessionInfo(); }} style={{ cursor: "pointer", maxWidth: 200 }}>
                    {codex ? t("codex.title") : sessionTitle}
                  </Typography.Text>
                </Tooltip>
                {!codex && activeTemplate ? (
                  <Tooltip title={activeTemplate.description || activeTemplate.id}>
                    <Tag style={{ marginInlineStart: 4 }}>
                      {activeTemplate.avatar?.trim() ? (
                        /^https?:\/\//.test(activeTemplate.avatar.trim()) ? (
                          <Avatar src={activeTemplate.avatar.trim()} size={16} style={{ marginInlineEnd: 4, verticalAlign: "middle" }} />
                        ) : (
                          <span style={{ marginInlineEnd: 4 }}>{activeTemplate.avatar.trim()}</span>
                        )
                      ) : null}
                      {activeTemplate.name || activeTemplate.id}
                    </Tag>
                  </Tooltip>
                ) : null}
                {activeTemplate?.engine && activeTemplate.engine !== "godex" ? (
                  <Tooltip title={t("chat.engineExternalTooltip")}>
                    <Tag color="gold" style={{ marginInlineStart: 4 }}>
                      {activeTemplate.engine}
                    </Tag>
                  </Tooltip>
                ) : null}
              </Space>
              <Space size={4} className="chat-v2-topbar-actions">
                {remoteNodeID ? (
                  <span className="chat-v2-topbar-remote">
                    <span className="chat-v2-topbar-remote-label">{remoteNodeName || remoteNodeID}</span>
                    <Button type="text" size="small" icon={<LogoutOutlined />} onClick={clearRemoteNode} aria-label={t("nodes.remoteExit")} title={t("nodes.remoteExit")} />
                  </span>
                ) : null}
                {!codex && <div className="chat-v2-topbar-tabs">
                  {/* The Tasks icon is deliberately not rendered in this strip, on request.
                      It was not the only way to the task list: the same TaskCenterPanel is
                      also a tab inside the Status inspector, so nothing became unreachable.

                      Excluded from the STRIP rather than from DOCK_TABS itself: a layout
                      persisted with this tab active still hydrates (isDockTab keeps
                      accepting "tasks") and its pane still renders. */}
                  {DOCK_TABS.filter((tab) => tab !== "tasks").map((tab: DockTab) => {
                    const meta = DOCK_TAB_META[tab];
                    const active = tab === v2ActiveDockTab && !v2RightCollapsed;
                    return (
                      <Tooltip key={tab} title={meta.label}>
                        <Button
                          type="text"
                          size="small"
                          icon={meta.icon}
                          aria-label={meta.label}
                          className={`chat-v2-topbar-tab${active ? " chat-v2-topbar-tab-active" : ""}`}
                          onClick={() => v2SetActiveDockTab(tab)}
                        />
                      </Tooltip>
                    );
                  })}
                </div>}
                {!codex && <Tooltip title={v2RightCollapsed ? "Expand panel" : "Collapse panel"}>
                  <Button type="text" size="small" icon={v2RightCollapsed ? <VerticalLeftOutlined /> : <VerticalRightOutlined />} aria-label="Toggle right panel" onClick={() => v2ToggleRight()} />
                </Tooltip>}
              </Space>
            </div>
            {authRequired && !token ? (
              <div style={{ padding: 16 }}>
                <Alert
                  type="warning"
                  showIcon
                  message={
                    <>
                      {t("chat.authRequiredPrefix")} <Link to="/settings">{t("app.nav.settings")}</Link> {t("chat.authRequiredSuffix")}
                    </>
                  }
                />
              </div>
            ) : !codex && authError ? (
              <div style={{ padding: 16 }}>
                <Alert type="error" showIcon message={authError} />
              </div>
            ) : codex ? (
              <CodexConversationPanel threadId={routeSessionKey} token={token || null} nodeId={remoteNodeID} boundNode={searchParams.get("codex_node")} />
            ) : (
              <div className="chat-v2-center-body">
                <div className="chat-feed-v2-scrollport">
                  <div className="chat-feed chat-feed-v2-scroll" ref={scrollerRef} onScroll={handleChatFeedScroll} style={{ minHeight: 0 }}>
                    <div className="chat-feed-inner chat-feed-v2-inner">
                      {canLoadEarlierHistory || isLoadingEarlierHistory ? (
                        <div className="chat-feed-v2-history-loader">
                          <Button
                            loading={isLoadingEarlierHistory}
                            onClick={requestEarlierHistory}
                            size="small"
                            type="text"
                          >
                            {t(isLoadingEarlierHistory ? "chat.loadingEarlierHistory" : "chat.loadEarlierHistory")}
                          </Button>
                        </div>
                      ) : null}
                      <MessageFeedV2
                        items={v2ItemsWithPending}
                        botName={activeTemplate?.name}
                        botAvatar={activeTemplate?.avatar}
                        botColor={activeTemplate?.color}
                        running={running}
                        activeTurnId={currentTimelineTurnId || undefined}
                        onToggleTool={toggleFeedTool}
                        onSaveToNote={(item) => saveMessageToNoteMutation.mutate(item)}
                        savingToNote={saveMessageToNoteMutation.isPending}
                        hasNoteContext={!!noteContextQuery.data}
                        workspaceDir={sessionWorkspaceDir}
                        token={token}
                        voiceEnabled={metaQuery.data?.voice_enabled ?? false}
                        onForkTurn={(item) =>
                          forkMutation.mutate({
                            // Historical turns carry a synthetic turnId (msg-N) that the
                            // backend can't resolve; use the tracked message index instead.
                            ...(item.forkMessageIndex !== undefined ? { messageIndex: item.forkMessageIndex } : item.turnId ? { turnId: item.turnId } : {}),
                          })
                        }
                        onEditMessage={(item) => {
                          composerRef.current?.setText(item.body);
                        }}
                        onOpenInFiles={(path) => {
                          setFilesFocusPath(path);
                          v2SetActiveDockTab("files");
                        }}
                        onOpenLink={handleOpenLink}
                        onSubmitCard={(value) => void onSend({ text: value, files: [] })}
                      />
                    </div>
                    {!stickToBottom ? (
                      <button
                        type="button"
                        className="chat-feed-jump-latest"
                        onClick={() => {
                          const scroller = scrollerRef.current;
                          if (scroller) {
                            scroller.scrollTop = scroller.scrollHeight;
                          }
                          stickToBottomRef.current = true;
                          setStickToBottom(true);
                        }}
                      >
                        Jump to latest
                      </button>
                    ) : null}
                  </div>
                  {switchingSession ? (
                    <div className="chat-feed-switching-overlay" role="status" aria-live="polite">
                      <Spin size="small" />
                      <span>{t("chat.switchingSession")}</span>
                    </div>
                  ) : null}
                </div>
                <NoteContextBanner
                  note={noteContextQuery.data}
                  loading={noteContextQuery.isLoading}
                  error={noteContextQuery.error}
                  onClear={clearNoteContext}
                />
                <ApprovalBanner
                  items={pendingPermissions}
                  approving={approvePermissionMutation}
                  denying={denyPermissionMutation}
                />
                <div style={{ borderTop: "1px solid var(--godex-border)", padding: "6px 12px" }}>
                  <Space style={{ width: "100%", justifyContent: "space-between" }} size={4} wrap>
                    <Space size={4}>
                      {acpAgentID ? (
                        <>
                          <Select
                            size="small"
                            value={selectedACPAgentModel || undefined}
                            style={{ minWidth: 120, maxWidth: 200 }}
                            loading={acpModelsLoading || acpModelMutation.isPending}
                            disabled={acpModelMutation.isPending}
                            placeholder={t("chat.acpModelPlaceholder")}
                            onChange={(value) => acpModelMutation.mutate({ model: value || "" })}
                            options={acpModelOptions}
                            showSearch
                            optionFilterProp="label"
                          />
                          <Select
                            size="small"
                            value={selectedACPAgentReasoningEffort || undefined}
                            style={{ minWidth: 84, maxWidth: 110 }}
                            loading={acpModelsLoading || acpReasoningEffortMutation.isPending}
                            disabled={acpReasoningEffortMutation.isPending}
                            placeholder={t("chat.acpReasoningEffortPlaceholder")}
                            onChange={(value) => acpReasoningEffortMutation.mutate({ effort: value || "" })}
                            options={acpReasoningEffortOptions}
                          />
                        </>
                      ) : modelsQuery.data?.profiles.length ? (
                        <Select
                          size="small"
                          value={selectedProfile?.id}
                          style={{ minWidth: 100, maxWidth: 140 }}
                          loading={modelsQuery.isLoading || modelMutation.isPending}
                          disabled={modelMutation.isPending}
                          onChange={(value) => modelMutation.mutate({ profileId: value, reasoningEffort: sessionReasoningEffort || undefined })}
                          options={modelGroupOptions}
                        />
                      ) : null}
                      {!acpAgentID && modelsQuery.data?.profiles.length && selectedProfile?.id ? (
                        <Select
                          allowClear
                          size="small"
                          placeholder="Think"
                          value={selectedReasoningEffort || undefined}
                          style={{ minWidth: 72, maxWidth: 96 }}
                          loading={modelsQuery.isLoading || modelMutation.isPending}
                          disabled={modelMutation.isPending}
                          onChange={(value) => modelMutation.mutate({ profileId: selectedProfile!.id, reasoningEffort: value || "" })}
                          options={reasoningEffortOptions}
                        />
                      ) : null}
                      <Tooltip title={streamConnected ? t("chat.streamConnected") : t("chat.streamReconnecting")}>
                        <Badge status={streamConnected ? "success" : "processing"} />
                      </Tooltip>
                      <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                        {modelMutation.isPending
                          ? t("chat.modelSwitching")
                          : uploading
                            ? `${t("chat.uploadingAttachments")} ${uploadProgress ?? 0}%`
                            : queuedTurns.length
                              ? `${status} · ${queuedTurns.length} queued`
                              : status}
                      </Typography.Text>
                    </Space>
                    <Space size={4}>
                      <ContextStatusInline summary={contextStatus} inspector={contextInspector} usage={contextUsage} />
                      <VoiceBar token={token} sessionId={openQuery.data?.session_id ?? null} enabled={metaQuery.data?.voice_enabled ?? false} disabled={!openQuery.data?.session_id || modelMutation.isPending} onResult={(text) => composerRef.current?.appendText(text)} />
                      {running ? (
                        <Tooltip title={notifyArmed ? t("chat.notifyArmed") : t("chat.notifyMeAfter")}>
                          <Button
                            size="small"
                            type={notifyArmed ? "primary" : "default"}
                            icon={<BellOutlined />}
                            aria-label={t("chat.notifyMeAfter")}
                            onClick={() => void toggleNotifyMe()}
                          />
                        </Tooltip>
                      ) : null}
                      {running && currentTurnId ? (
                        <Tooltip title={t("chat.cancelTurn")}>
                          <Button
                            danger
                            size="small"
                            icon={<StopOutlined />}
                            aria-label={t("chat.cancelTurn")}
                            loading={cancelTurnMutation.isPending}
                            onClick={() => cancelTurnMutation.mutate({ sessionId, turnId: currentTurnId })}
                          />
                        </Tooltip>
                      ) : null}
                    </Space>
                  </Space>
                </div>
                {queuedTurns.length > 0 ? (
                  <div className="chat-queued-strip">
                    {queuedTurns.map((queued) => (
                      <div className="chat-queued-item" key={queued.id}>
                        <Typography.Text ellipsis style={{ flex: 1, minWidth: 0 }}>
                          {queued.summary || t("chat.queuedMessage")}
                        </Typography.Text>
                        <Tooltip title={t("chat.editQueued")}>
                          <Button
                            type="text"
                            size="small"
                            icon={<EditOutlined />}
                            aria-label={t("chat.editQueued")}
                            disabled={cancelQueuedMutation.isPending || steerQueuedMutation.isPending}
                            onClick={() => cancelQueuedMutation.mutate({ sessionId, queueId: queued.id, edit: true })}
                          />
                        </Tooltip>
                        <Tooltip title={t("chat.steerQueued")}>
                          <Button
                            type="text"
                            size="small"
                            icon={<EnterOutlined />}
                            aria-label={t("chat.steerQueued")}
                            disabled={cancelQueuedMutation.isPending || steerQueuedMutation.isPending}
                            onClick={() => steerQueuedMutation.mutate({ sessionId, queueId: queued.id })}
                          />
                        </Tooltip>
                      </div>
                    ))}
                  </div>
                ) : null}
                <Composer
                  ref={composerRef}
                  disabled={!openQuery.data?.session_id || modelMutation.isPending}
                  uploading={uploading}
                  uploadProgress={uploadProgress}
                  packageCommands={packageCommandsQuery.data ?? []}
                  builtinCommands={builtinCommandsQuery.data ?? []}
                  slashCommandCandidates={slashCommandCandidates}
                  queuedFiles={queuedComposerFiles}
                  onQueuedFilesConsumed={() => setQueuedComposerFiles([])}
                  draftScope={openQuery.data?.session_id ? `session:${openQuery.data.session_id}` : ""}
                  onSubmit={controller.conversationDriver.submit}
                />
              </div>
            )}
          </div>
          {/* Right dock: content pane only (tabs are in topbar) */}
          {!codex && <div className="chat-v2-right" data-collapsed={v2RightCollapsed ? "true" : "false"} data-active-tab={v2ActiveDockTab}>
            <div className="chat-v2-right-resize" onPointerDown={beginV2RightResize} role="separator" aria-label="Resize right panel" />
            <div className="chat-v2-dock-pane">
              <div className="chat-v2-dock-pane-body" data-active-tab={v2ActiveDockTab}>
                {mountedDockTabs.has("files") ? (
                  <div className="chat-v2-dock-tab-pane" data-active={v2ActiveDockTab === "files" ? "true" : "false"}>
                    <FilesPanel mode="dock" cwd={sessionWorkspaceDir} relayNode={terminalExecution?.relayNode} fillContainer focusPath={filesFocusPath} onAttachFile={(file) => setQueuedComposerFiles((current) => [...current, file])} />
                  </div>
                ) : null}
                {mountedDockTabs.has("terminal") ? (
                  <div className="chat-v2-dock-tab-pane" data-active={v2ActiveDockTab === "terminal" ? "true" : "false"}>
                    <div className="chat-v2-terminal-tabs" data-testid="chat-v2-terminal-tabs">
                      {terminalTabs.map((id) => (
                        <button
                          key={id}
                          type="button"
                          className={`chat-v2-terminal-tab${activeTerminal === id ? " chat-v2-terminal-tab-active" : ""}`}
                          onClick={() => setActiveTerminal(id)}
                        >
                          <span className="chat-v2-terminal-tab-label">Terminal {id + 1}</span>
                          {terminalTabs.length > 1 ? (
                            <CloseOutlined
                              className="chat-v2-terminal-tab-close"
                              aria-label={`Close terminal ${id + 1}`}
                              onClick={(e) => {
                                e.stopPropagation();
                                closeTerminalTab(id);
                              }}
                            />
                          ) : null}
                        </button>
                      ))}
                      <button type="button" className="chat-v2-terminal-tab-add" aria-label="New terminal" onClick={addTerminalTab}>
                        <PlusOutlined />
                      </button>
                    </div>
                    <div className="chat-v2-terminal-panes">
                      {terminalTabs.map((id) => (
                        <div
                          key={id}
                          className="chat-v2-terminal-pane"
                          data-active={activeTerminal === id ? "true" : "false"}
                        >
                          <TerminalPanel workspaceDir={sessionWorkspaceDir} execution={terminalExecution} />
                        </div>
                      ))}
                    </div>
                  </div>
                ) : null}
                {mountedDockTabs.has("tasks") ? (
                  <div className="chat-v2-dock-tab-pane" data-active={v2ActiveDockTab === "tasks" ? "true" : "false"}>
                    <TaskCenterPanel
                      outcomes={taskOutcomes}
                      collapsed={false}
                      onCollapsedChange={() => v2SetActiveDockTab(v2ActiveDockTab)}
                      reviewingJobId={reviewSubagentMutation.isPending ? reviewSubagentMutation.variables : undefined}
                      mergingJobId={mergeSubagentMutation.isPending ? mergeSubagentMutation.variables : undefined}
                      resumingJobId={resumeSubagentMutation.isPending ? resumeSubagentMutation.variables : undefined}
                      cancelingJobId={cancelSubagentMutation.isPending ? cancelSubagentMutation.variables : undefined}
                      runningWorkflowId={runLongTaskMutation.isPending ? runLongTaskMutation.variables : undefined}
                      cancelingLongTask={cancelLongTaskMutation.isPending ? cancelLongTaskMutation.variables : undefined}
                      finalizingLongTask={finalizeLongTaskMutation.isPending ? finalizeLongTaskMutation.variables : undefined}
                      onReviewSubagent={reviewSubagentInDrawer}
                      onMergeSubagent={(jobId) => mergeSubagentMutation.mutate(jobId)}
                      onResumeSubagent={(jobId) => resumeSubagentMutation.mutate(jobId)}
                      onCancelSubagent={(jobId) => cancelSubagentMutation.mutate(jobId)}
                      onRunLongTask={(workflowId) => runLongTaskMutation.mutate(workflowId)}
                      onCancelLongTask={(workflowId, nodeId) => cancelLongTaskMutation.mutate({ workflowId, nodeId })}
                      onFinalizeLongTask={(workflowId, nodeId) => finalizeLongTaskMutation.mutate({ workflowId, nodeId })}
                      onOpenReviewMergeCenter={openReviewMergeCenter}
                    />
                  </div>
                ) : null}
                {mountedDockTabs.has("workdesk") ? (
                  <div className="chat-v2-dock-tab-pane" data-active={v2ActiveDockTab === "workdesk" ? "true" : "false"}>
                    <WorkDesktopPanel />
                  </div>
                ) : null}
                {mountedDockTabs.has("preview") ? (
                  <div className="chat-v2-dock-tab-pane" data-active={v2ActiveDockTab === "preview" ? "true" : "false"}>
                    <PreviewPanel
                      workspaceDir={sessionWorkspaceDir}
                      token={token}
                      address={previewAddress}
                      addressRequestId={previewAddressRequestID}
                      onAddressChange={setPreviewAddress}
                    />
                  </div>
                ) : null}
                {mountedDockTabs.has("browser") ? (
                  <div className="chat-v2-dock-tab-pane" data-active={v2ActiveDockTab === "browser" ? "true" : "false"}>
                    <BrowserPanel sessionId={openQuery.data?.session_id ?? ""} token={token} workspaceDir={sessionWorkspaceDir} />
                  </div>
                ) : null}
                {mountedDockTabs.has("status") ? (
                  <div className="chat-v2-dock-tab-pane" data-active={v2ActiveDockTab === "status" ? "true" : "false"}>
                    {inspectorPanel}
                  </div>
                ) : null}
              </div>
            </div>
          </div>}
        </div>
      <Drawer
        title={`Subagent review${subagentReview?.job_id ? ` · ${shortTurnId(subagentReview.job_id)}` : ""}`}
        placement="right"
        width={720}
        open={!codex && subagentReviewOpen}
        onClose={() => setSubagentReviewOpen(false)}
      >
        <SubagentReviewPanel review={subagentReview} loading={reviewSubagentMutation.isPending} />
      </Drawer>
      <ReviewMergeCenterPanel
        open={!codex && reviewMergeOpen}
        summary={reviewMergeSummary}
        filter={reviewMergeFilter}
        selectedJobId={reviewMergeSelectedJobId}
        outcomes={taskOutcomes}
        review={subagentReview}
        mergeResult={subagentMergeResult}
        reviewingJobId={reviewSubagentMutation.isPending ? reviewSubagentMutation.variables : undefined}
        mergingJobId={mergeSubagentMutation.isPending ? mergeSubagentMutation.variables : undefined}
        resumingJobId={resumeSubagentMutation.isPending ? resumeSubagentMutation.variables : undefined}
        cancelingJobId={cancelSubagentMutation.isPending ? cancelSubagentMutation.variables : undefined}
        onClose={() => setReviewMergeOpen(false)}
        onFilterChange={setReviewMergeFilter}
        onSelectJob={setReviewMergeSelectedJobId}
        onReview={reviewSubagentInCenter}
        onMerge={(jobId) => {
          setReviewMergeSelectedJobId(jobId);
          mergeSubagentMutation.mutate(jobId);
        }}
        onResume={(jobId) => resumeSubagentMutation.mutate(jobId)}
        onCancel={(jobId) => cancelSubagentMutation.mutate(jobId)}
      />
      {!codex && refluxBubbles.length > 0 ? (
        <>
          {refluxBubbles.map((b, i) => (
            <LongTaskRefluxBubble
              key={b.id}
              longtaskId={b.longtaskId}
              status={b.status}
              content={b.content}
              stackIndex={i}
              onDismiss={() => {
                if (refluxDismissed.has(b.dismissKey)) return;
                const next = new Set(refluxDismissed);
                next.add(b.dismissKey);
                setRefluxDismissed(next);
                writePersistedRefluxDismissed(next);
              }}
            />
          ))}
        </>
      ) : null}
    </>
  );
}
