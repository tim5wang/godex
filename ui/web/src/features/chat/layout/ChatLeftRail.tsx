import { CodeOutlined } from "@ant-design/icons";
import { Button, Segmented, Tooltip } from "antd";
import { useI18n } from "../../../i18n";
import { APIError, getSnapshot, openSession } from "../../../lib/api";
import { buildChatRouteForSession, sessionOpenQueryKey } from "../../../lib/chatRoutes";
import { useSettingsStore } from "../../../store/settings";
import { SessionsRail } from "./SessionsRail";
import { WorkDesktopRail } from "../../workdesktop/WorkDesktopRail";
import type { ChatPageController } from "../ChatPage";
import { codexChatRoute, isCodexChat } from "../sessionDriver";
import { CodexSessionsRail } from "../codex/CodexSessionsRail";

/**
 * The chat page's left column, which has TWO views:
 *
 *  - "directory": the conversation list (SessionsRail), grouped by workspace.
 *  - "desktop":   the work desktop list (WorkDesktopRail), i.e. the long-running
 *                 work streams. This is the fusion: the standalone desktop page
 *                 became one view of the rail instead of its own page, so the
 *                 desktop inherits the chat's layout and its mobile handling
 *                 rather than maintaining a parallel set of layout rules.
 *
 * Only the left column changes between views. The centre column is always the
 * chat, which is the point — the aircraft-carrier chat stays untouched.
 *
 * Extracted from ChatPageView because that file is at its line budget: anything
 * that grows there must live outside it.
 */
export function ChatLeftRail({ controller }: { controller: ChatPageController }) {
  const { t } = useI18n();
  // Read directly rather than off the controller: clearing the credential is a
  // settings-store action that only this rail's 403 message needs.
  const clearToken = useSettingsStore((state) => state.clearToken);
  const collapsed = controller.v2LeftCollapsed;
  const view = controller.v2LeftView;
  const codex = isCodexChat(controller.routeChannel);

  const viewSwitcher = (
    <Segmented
      size="small"
      value={view}
      onChange={(value) => controller.v2SetLeftView(value as "directory" | "desktop")}
      options={[
        { value: "directory", label: t("workDesktop.viewDirectory") },
        { value: "desktop", label: t("workDesktop.viewDesktop") },
      ]}
      data-testid="chat-v2-left-view"
    />
  );

  return (
    <div className="chat-v2-left chat-v2-left-with-sources" data-collapsed={collapsed ? "true" : "false"} data-left-view={view}>
      {!collapsed ? (
        <div className="chat-v2-left-resize" onPointerDown={controller.beginV2LeftResize} role="separator" aria-label="Resize left panel" />
      ) : null}
      <div className="chat-source-switch" aria-label={t("codex.source")}>
        <Tooltip title="Godex">
          <Button className="chat-source-button" size="small" type="text" data-active={!codex} aria-label={t("codex.openGodex")} onClick={() => controller.navigate("/chat")}>
            <img className="chat-source-logo" src="/brand/godex-icon.jpg" alt="" />
          </Button>
        </Tooltip>
        <Tooltip title={t("codex.native")}>
          <Button className="chat-source-button" size="small" type="text" data-active={codex} aria-label={t("codex.openNative")} onClick={() => controller.navigate(codexChatRoute("connect", controller.remoteNodeID))}>
            <span className="chat-source-logo chat-source-logo-codex" aria-hidden="true"><CodeOutlined /></span>
          </Button>
        </Tooltip>
      </div>
      {codex ? <CodexSessionsRail controller={controller} /> : view === "desktop" ? (
        <WorkDesktopRail collapsed={collapsed} viewSwitcher={viewSwitcher} onToggleCollapsed={() => controller.v2ToggleLeft()} activeSessionId={controller.openQuery.data?.session_id ?? ""} />
      ) : (
        <SessionsRail
          collapsed={collapsed}
          viewSwitcher={viewSwitcher}
          sessions={controller.filteredSessions}
          loading={controller.sessionsQuery.isLoading}
          error={controller.sessionsQuery.isError}
          // A 403 here is a stable fact, not a hiccup: this credential may not use
          // this instance's own workspace. Distinguished from a transient load
          // failure so the rail can explain it instead of offering a retry that
          // would fail identically forever.
          refused={controller.sessionsQuery.error instanceof APIError && controller.sessionsQuery.error.status === 403}
          onPickNode={() => controller.navigate("/nodes")}
          onUseSharedToken={() => clearToken()}
          onRetry={() => void controller.queryClient.invalidateQueries({ queryKey: ["sessions", controller.token, controller.remoteNodeID] })}
          activeSessionId={controller.openQuery.data?.session_id ?? ""}
          searchQuery={controller.v2SessionSearch ?? ""}
          deletingSessionId={controller.deleteSessionMutation.variables?.session_id ?? ""}
          onSearchChange={controller.setV2SessionSearch}
          skillsCatalog={controller.skillsCatalogQuery.data ?? []}
          skillsLoading={controller.skillsCatalogQuery.isLoading}
          templates={controller.templatesQuery.data ?? []}
          templatesLoading={controller.templatesQuery.isLoading}
          nodes={controller.nodesQuery.data ?? []}
          nodesLoading={controller.nodesQuery.isLoading}
          onCreate={(workspaceDir, template, skills, execMode) => controller.createSession(false, workspaceDir, template, skills, execMode)}
          onPrefetch={(session) => {
            // Warm the target session before the click so a cold-session load (the
            // open POST reads session files from disk, multi-second) happens on
            // hover instead of after navigation. Fire-and-forget: a failed prefetch
            // is harmless — the real click path retries.
            //
            // The locator is passed VERBATIM, and that is load-bearing. The backend derives
            // the session id from channel+key+user_id+project_dir, so a lossy copy warms a
            // DIFFERENT session than the click opens — and, because the open query is then
            // served from this warm cache, the click "opened" a session that had just been
            // CREATED for the wrong directory (a fresh "New chat" in the default one) instead
            // of the conversation that was clicked. An earlier revision rebuilt the metadata
            // from URL-style names (workspace_dir/skills); the backend reads project_dir and
            // requested_skills, so those keys were silently ignored.
            const locator = session.locator;
            const warm = async () => {
              const opened = await controller.queryClient.fetchQuery({
                queryKey: sessionOpenQueryKey(controller.token, locator),
                queryFn: () => openSession(controller.token || null, locator),
                staleTime: 30 * 1000,
              });
              if (opened?.session_id) {
                await controller.queryClient.prefetchQuery({
                  queryKey: ["snapshot", controller.token, opened.session_id],
                  queryFn: () => getSnapshot(controller.token || null, opened.session_id),
                  staleTime: 10 * 1000,
                });
              }
            };
            void warm().catch(() => {});
          }}
          onSelect={(session) => {
            controller.navigate(buildChatRouteForSession(session));
          }}
          onDelete={(session) => controller.deleteSessionMutation.mutate(session)}
          renamingSessionId={controller.renameSessionMutation.variables?.sessionId ?? ""}
          onRename={(session, title) => controller.renameSessionMutation.mutate({ sessionId: session.session_id, title })}
          onToggleCollapsed={() => controller.v2ToggleLeft()}
        />
      )}
    </div>
  );
}
