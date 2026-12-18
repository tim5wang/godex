import { AutoComplete, Avatar, Badge, Button, Drawer, Empty, Input, Popconfirm, Popover, Select, Skeleton, Space, Tooltip, Typography } from "antd";
import {
  ApiOutlined,
  ClockCircleOutlined,
  DeleteOutlined,
  EditOutlined,
  FolderOpenOutlined,
  FolderOutlined,
  MessageOutlined,
  NodeCollapseOutlined,
  NodeExpandOutlined,
  PlusOutlined,
  QuestionCircleOutlined,
  ReloadOutlined,
  SearchOutlined,
  SwapOutlined,
  VerticalRightOutlined,
} from "@ant-design/icons";
import { useEffect, useMemo, useRef, useState } from "react";
import type { ControlNode, ListedSession, SkillCatalogEntry } from "../../../lib/types";
import type { AgentTemplate } from "../../../lib/api";
import { useI18n } from "../../../i18n";
import { filterSessions, groupSessionsByWorkspace, isTempDir } from "./sessionGroups";
import { isNarrowViewport } from "./layoutStore";
import type { WorkspaceGroup, WorkspaceGroupType } from "./sessionGroups";
import {
  INITIAL_COLLAPSE_STATE,
  isGroupCollapsed,
  isSearching,
  toggleAllCollapsed,
  toggleGroupCollapsed,
  type CollapseState,
} from "./sessionCollapse";

interface SessionsRailProps {
  collapsed: boolean;
  /** The directory/desktop view switch, rendered in the rail header so it is
   *  reachable in both views and from the collapsed rail. */
  viewSwitcher?: React.ReactNode;
  sessions: ListedSession[];
  loading?: boolean;
  error?: boolean;
  /** onRetry reloads the session list. */
  onRetry?: () => void;
  /** refusedShows why the list was refused when it is not a transient failure.
   *
   *  A 403 here means the caller may not use this instance's own workspace (a
   *  relay-identity account), which is a stable fact rather than a hiccup — so the
   *  rail explains it and offers the two ways out instead of showing "retry",
   *  which would fail identically forever. */
  refused?: boolean;
  onPickNode?: () => void;
  onUseSharedToken?: () => void;
  activeSessionId: string;
  searchQuery: string;
  deletingSessionId?: string;
  renamingSessionId?: string;
  onSearchChange: (query: string) => void;
  /** Installed-skill catalog for the new-chat skill picker (global, session-independent). */
  skillsCatalog?: SkillCatalogEntry[];
  skillsLoading?: boolean;
  templates?: AgentTemplate[];
  templatesLoading?: boolean;
  /** Center-reachable nodes for the new-chat execution-node picker (optional; empty hides the picker). */
  nodes?: ControlNode[];
  nodesLoading?: boolean;
  /** workspaceDir 为空/undefined 时使用服务默认运行目录；template 为新建会话选择的 agent 模板 ID（缺省 default）；skills 为新建会话要加载的已安装 skill 名；execMode 为合一执行模式（可选：local/docker/ssh/relay:<node_id>，空 = 本地）。 */
  onCreate: (workspaceDir?: string, template?: string, skills?: string[], execMode?: string) => void;
  onSelect: (session: ListedSession) => void;
  onDelete: (session: ListedSession) => void;
  onRename: (session: ListedSession, title: string) => void;
  onToggleCollapsed: () => void;
  /**
   * Session-switch warm-up: called when the mouse hovers a session row.
   * ChatPageView prefetches the open (POST /sessions) + snapshot requests so
   * the multi-second cold-session load happens before the click instead of
   * after it, making session switches feel instant.
   */
  onPrefetch?: (session: ListedSession) => void;
}

const GROUP_ICONS: Record<WorkspaceGroupType, React.ReactNode> = {
  directory: <FolderOutlined />,
  acp: <ApiOutlined />,
  cron: <ClockCircleOutlined />,
  channel: <SwapOutlined />,
  other: <QuestionCircleOutlined />,
};

const GROUP_ICONS_OPEN: Record<WorkspaceGroupType, React.ReactNode> = {
  directory: <FolderOpenOutlined />,
  acp: <ApiOutlined />,
  cron: <ClockCircleOutlined />,
  channel: <SwapOutlined />,
  other: <QuestionCircleOutlined />,
};

/** Shorten a long absolute path for the new-chat workspace picker by cutting
 *  the head and keeping the trailing segments (the distinguishable part).
 *  Falls back to a character-based tail when the kept segments are still too
 *  long.  The full path is always available via the option's title tooltip. */
function shortenDirPath(path: string, maxLen = 44): string {
  if (path.length <= maxLen) {
    return path;
  }
  const tail = path.split("/").filter(Boolean).slice(-2).join("/");
  const candidate = `…/${tail}`;
  if (candidate.length <= maxLen) {
    return candidate;
  }
  return `…${path.slice(-(maxLen - 1))}`;
}

function formatTime(iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? "" : d.toLocaleString();
}

/** 渲染模板选项的头像：URL 头像显示为小图，emoji 头像直接显示，空则省略。 */
function renderTemplateOptionLabel(tpl: AgentTemplate): React.ReactNode {
  const avatar = tpl.avatar?.trim() ?? "";
  const name = tpl.name || tpl.id;
  if (!avatar) {
    return name;
  }
  if (/^https?:\/\//.test(avatar)) {
    return (
      <Space size={4}>
        <Avatar src={avatar} size={16} style={{ verticalAlign: "middle" }} />
        <span>{name}</span>
      </Space>
    );
  }
  return `${avatar} ${name}`;
}

function WorkspacePopover({ w, t }: { w: WorkspaceGroup; t: ReturnType<typeof useI18n>["t"] }) {
  return (
    <div className="ctx-popover">
      <div className="ctx-popover-group">
        <div className="ctx-popover-group-title">{t("chat.chatV2Rail.popoverWorkspace")}</div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.chatV2Rail.popoverPath")}</span>
          <span className="ctx-popover-value">{w.path || "—"}</span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.chatV2Rail.groupSessions")}</span>
          <span className="ctx-popover-value">{w.count}</span>
        </div>
      </div>
    </div>
  );
}

function SessionPopover({ s, onDelete, isDeleting, onRename, renaming, t }: { s: ListedSession; onDelete: (s: ListedSession) => void; isDeleting?: boolean; onRename: (s: ListedSession, title: string) => void; renaming?: boolean; t: ReturnType<typeof useI18n>["t"] }) {
  const [editing, setEditing] = useState(false);
  const [title, setTitle] = useState(s.title || s.locator?.key || s.session_id);
  const commit = () => {
    const next = title.trim();
    if (next && next !== s.title) {
      onRename(s, next);
    }
    setEditing(false);
  };
  return (
    <div className="ctx-popover" style={{ minWidth: 240 }}>
      <div className="ctx-popover-group">
        <div className="ctx-popover-group-title">{t("chat.chatV2Rail.popoverSession")}</div>
        {editing ? (
          <div className="ctx-popover-row">
            <span className="ctx-popover-label">{t("chat.chatV2Rail.popoverTitle")}</span>
            <Input
              size="small"
              value={title}
              autoFocus
              placeholder={t("chat.chatV2Rail.renamePlaceholder")}
              onChange={(event) => setTitle(event.target.value)}
              onPressEnter={commit}
              onBlur={commit}
              onKeyDown={(event) => {
                if (event.key === "Escape") {
                  setTitle(s.title || s.locator?.key || s.session_id);
                  setEditing(false);
                }
              }}
            />
          </div>
        ) : (
          <div className="ctx-popover-row">
            <span className="ctx-popover-label">{t("chat.chatV2Rail.popoverTitle")}</span>
            <span className="ctx-popover-value" style={{ flex: 1 }}>{s.title || s.locator?.key || s.session_id}</span>
            <Button
              type="text"
              size="small"
              icon={<EditOutlined />}
              aria-label={t("chat.chatV2Rail.renameSession")}
              loading={renaming}
              onClick={() => setEditing(true)}
            />
          </div>
        )}
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.chatV2Rail.popoverId")}</span>
          <span className="ctx-popover-value" style={{ fontSize: 10 }}>{s.session_id.slice(0, 12)}…</span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.chatV2Rail.popoverCreated")}</span>
          <span className="ctx-popover-value">{formatTime(s.created_at)}</span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.chatV2Rail.popoverLastActive")}</span>
          <span className="ctx-popover-value">{formatTime(s.last_activity_at)}</span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.chatV2Rail.popoverSource")}</span>
          <span className="ctx-popover-value">{s.locator?.channel ?? "web"}</span>
        </div>
        {s.locator?.key ? (
          <div className="ctx-popover-row">
            <span className="ctx-popover-label">{t("chat.chatV2Rail.popoverKey")}</span>
            <span className="ctx-popover-value">{s.locator.key}</span>
          </div>
        ) : null}
        {s.locator?.metadata?.template ? (
          <div className="ctx-popover-row">
            <span className="ctx-popover-label">{t("chat.chatV2Rail.popoverTemplate")}</span>
            <span className="ctx-popover-value">{s.locator.metadata.template}</span>
          </div>
        ) : null}
        {s.locator?.metadata?.project_dir ? (
          <div className="ctx-popover-row">
            <span className="ctx-popover-label">{t("chat.chatV2Rail.popoverWorkspaceDir")}</span>
            <span className="ctx-popover-value">{s.locator.metadata.project_dir}</span>
          </div>
        ) : null}
        {s.locator?.metadata?.exec_mode ? (
          <div className="ctx-popover-row">
            <span className="ctx-popover-label">{t("chat.chatV2Rail.popoverExecMode")}</span>
            <span className="ctx-popover-value">{s.locator.metadata.exec_mode}</span>
          </div>
        ) : null}
      </div>
      <div className="ctx-popover-group" style={{ paddingTop: 6 }}>
        <Popconfirm title={t("chat.chatV2Rail.popoverDeleteConfirm")} onConfirm={() => onDelete(s)}>
          <Button block danger size="small" icon={<DeleteOutlined />} loading={isDeleting}>
            {t("chat.chatV2Rail.popoverDelete")}
          </Button>
        </Popconfirm>
      </div>
    </div>
  );
}

/** Popover form letting the user optionally pin a new chat to an explicit
 *  working directory, pick a creation mode, and choose which installed skills
 *  the fresh session starts with.  Empty directory keeps the service default;
 *  empty skills fall back to the global team.default_skills. */
function NewChatWorkspacePopover(props: {
  sessions: ListedSession[];
  skillsCatalog?: SkillCatalogEntry[];
  skillsLoading?: boolean;
  templates?: AgentTemplate[];
  templatesLoading?: boolean;
  nodes?: ControlNode[];
  nodesLoading?: boolean;
  onCreate: (workspaceDir?: string, template?: string, skills?: string[], execMode?: string) => void;
  children: React.ReactNode;
}) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [dir, setDir] = useState("");
  const [template, setTemplate] = useState("default");
  const [skills, setSkills] = useState<string[]>([]);
  const [execMode, setExecMode] = useState("");
  // ACP agent templates route whole turns to an external engine over stdio:
  // tool calls happen inside that external process, so the local execution
  // mode picker (local/docker/ssh/relay:<node>) does not apply — disable it
  // and drop any stale selection when such a template is chosen.
  const selectedTemplate = (props.templates ?? []).find((tpl) => tpl.id === template);
  const isACPTemplate = !!selectedTemplate?.engine?.trim().toLowerCase().startsWith("acp:");
  // Distinct non-temp working directories seen in existing sessions, newest
  // first, so the picker offers real history instead of free-text only.
  const historyDirs = useMemo(() => {
    const seen = new Set<string>();
    const out: string[] = [];
    for (const session of props.sessions) {
      const projectDir = session.locator?.metadata?.project_dir?.trim() ?? "";
      if (projectDir !== "" && !seen.has(projectDir) && !isTempDir(projectDir)) {
        seen.add(projectDir);
        out.push(projectDir);
      }
    }
    return out;
  }, [props.sessions]);
  const skillOptions = useMemo(
    () =>
      (props.skillsCatalog ?? [])
        .filter((skill) => skill.name?.trim())
        .map((skill) => ({
          value: skill.name.trim(),
          label: skill.name.trim(),
          description: skill.description?.trim() || "",
        })),
    [props.skillsCatalog],
  );
  const submit = () => {
    props.onCreate(
      dir.trim() || undefined,
      template === "default" ? undefined : template,
      skills.length > 0 ? [...skills] : undefined,
      isACPTemplate ? undefined : execMode.trim() || undefined,
    );
    setDir("");
    setTemplate("default");
    setSkills([]);
    setExecMode("");
    setOpen(false);
  };
  // The panel was a fixed 320px popover anchored to the rail's 48px icon strip,
  // so on a phone it hung off the right edge of the screen with its labels cut
  // away. Narrow viewports get a bottom sheet instead: it is anchored to the
  // screen rather than to the icon, spans the full width, and drops the panel's
  // 12px type and small controls in favour of tap-sized ones.
  const [isPhone, setIsPhone] = useState(() => isNarrowViewport());
  useEffect(() => {
    const onResize = () => setIsPhone(isNarrowViewport());
    window.addEventListener("resize", onResize);
    window.addEventListener("orientationchange", onResize);
    return () => {
      window.removeEventListener("resize", onResize);
      window.removeEventListener("orientationchange", onResize);
    };
  }, []);
  const formBody = (
    <div
      className="chat-v2-new-chat-form"
      data-phone={isPhone ? "true" : "false"}
      style={{ display: "flex", flexDirection: "column", gap: isPhone ? 12 : 8, width: isPhone ? "100%" : 320 }}
    >
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            {t("chat.chatV2Rail.workspaceDirHint")}
          </Typography.Text>
          <AutoComplete
            autoFocus={!isPhone}
            allowClear
            options={historyDirs.map((dir) => ({
              value: dir,
              label: (
                <span className="chat-v2-dir-option" title={dir}>
                  {shortenDirPath(dir)}
                </span>
              ),
            }))}
            placeholder={t("chat.chatV2Rail.workspaceDirPlaceholder")}
            value={dir}
            onChange={(value) => setDir(value)}
            onSelect={(value) => setDir(value)}
          />
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <Typography.Text type="secondary" style={{ fontSize: 12, whiteSpace: "nowrap" }}>
              {t("chat.chatV2Rail.templateLabel")}
            </Typography.Text>
            <Select
              size={isPhone ? "middle" : "small"}
              style={{ flex: 1 }}
              value={template}
              onChange={(value) => {
                setTemplate(value);
                // Switching to an ACP template clears any selected exec mode
                // (external engine owns tool execution; picker is disabled).
                const tpl = (props.templates ?? []).find((t) => t.id === value);
                if (tpl?.engine?.trim().toLowerCase().startsWith("acp:")) {
                  setExecMode("");
                }
              }}
              loading={props.templatesLoading}
              showSearch
              optionFilterProp="label"
              options={[
                { value: "default", label: t("chat.chatV2Rail.templateDefault") },
                ...(props.templates ?? [])
                  .filter((tpl) => tpl.id?.trim() && tpl.id !== "default")
                  .map((tpl) => ({
                    value: tpl.id,
                    label: renderTemplateOptionLabel(tpl),
                  })),
              ]}
            />
          </div>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            {t("chat.chatV2Rail.templateHint")}
          </Typography.Text>
          <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {t("chat.chatV2Rail.skillsLabel")}
            </Typography.Text>
            <Select
              mode="multiple"
              size={isPhone ? "middle" : "small"}
              allowClear
              loading={props.skillsLoading}
              placeholder={t("chat.chatV2Rail.skillsPlaceholder")}
              value={skills}
              onChange={setSkills}
              options={skillOptions}
              optionRender={(option) => (
                <div style={{ display: "flex", flexDirection: "column" }}>
                  <span>{option.label}</span>
                  {option.data?.description ? (
                    <span style={{ fontSize: 11, color: "rgba(0,0,0,0.45)" }}>{option.data.description}</span>
                  ) : null}
                </div>
              )}
            />
            <Typography.Text type="secondary" style={{ fontSize: 11 }}>
              {t("chat.chatV2Rail.skillsHint")}
            </Typography.Text>
          </div>
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <Typography.Text type="secondary" style={{ fontSize: 12, whiteSpace: "nowrap" }}>
              {t("chat.chatV2Rail.execModeLabel")}
            </Typography.Text>
            <Select
              size={isPhone ? "middle" : "small"}
              allowClear
              disabled={isACPTemplate}
              style={{ flex: 1 }}
              value={execMode || undefined}
              onChange={(value) => setExecMode(value ?? "")}
              loading={props.nodesLoading}
              showSearch
              optionFilterProp="label"
              placeholder={t("chat.chatV2Rail.execModePlaceholder")}
              options={[
                { value: "local", label: t("chat.chatV2Rail.execModeLocal") },
                { value: "docker", label: t("chat.chatV2Rail.execModeDocker") },
                { value: "ssh", label: t("chat.chatV2Rail.execModeSSH") },
                // Only nodes with a live relay channel are usable as sandbox
                // execution targets; offline nodes would fail every tool call.
                ...(props.nodes ?? [])
                  .filter((node) => node.relay_status === "connected")
                  .map((node) => ({
                    value: `relay:${node.id}`,
                    label: node.name?.trim() ? `${node.name} (${node.id})` : node.id,
                  })),
              ]}
            />
          </div>
          <Typography.Text type="secondary" style={{ fontSize: 11 }}>
            {isACPTemplate ? t("chat.chatV2Rail.execModeHintACP") : t("chat.chatV2Rail.execModeHint")}
          </Typography.Text>
          <Button type="primary" size={isPhone ? "middle" : "small"} block={isPhone} onClick={submit}>
            {t("chat.chatV2Rail.newChat")}
          </Button>
    </div>
  );
  if (isPhone) {
    return (
      <>
        <span className="chat-v2-new-chat-trigger" style={{ display: "inline-flex" }} onClick={() => setOpen(true)}>
          {props.children}
        </span>
        <Drawer
          open={open}
          onClose={() => setOpen(false)}
          placement="bottom"
          height="auto"
          title={t("chat.chatV2Rail.newChat")}
          styles={{ body: { paddingBottom: "max(16px, env(safe-area-inset-bottom))" } }}
        >
          {formBody}
        </Drawer>
      </>
    );
  }
  return (
    <Popover open={open} onOpenChange={setOpen} trigger="click" placement="bottomLeft" content={formBody}>
      {props.children}
    </Popover>
  );
}

/** Chat session left rail: brand-adjacent session list with New chat, search and
 *  workspace-grouped conversations. Collapses to a 48px icon strip. */
export function SessionsRail(props: SessionsRailProps) {
  const { t } = useI18n();
  // ChatPage rerenders for every stream delta. Assemble the expensive
  // workspace/date hierarchy only when the list or search changes, and do it
  // while the mobile rail is collapsed so opening the drawer is immediate.
  const workspaceGroups = useMemo(
    () => groupSessionsByWorkspace(filterSessions(props.sessions, props.searchQuery)),
    [props.searchQuery, props.sessions],
  );

  // Collapse-all. A long history is navigated by scanning directories, but each
  // group used to be folded one at a time, which made finding an old chat a
  // click-per-directory hunt. One control now folds every group at once.
  //
  // The rules live in sessionCollapse.ts as pure functions so the interaction
  // (search vs. hand-fold, global vs. per-group) can be tested without a DOM.
  const [collapse, setCollapse] = useState<CollapseState>(INITIAL_COLLAPSE_STATE);
  const searching = isSearching(props.searchQuery);
  const isCollapsed = (key: string) => isGroupCollapsed(collapse, key, searching);
  const toggleGroup = (key: string) => setCollapse((prev) => toggleGroupCollapsed(prev, key, searching));
  const toggleAll = () => setCollapse(toggleAllCollapsed);
  const allCollapsed = collapse.allCollapsed;

  if (props.collapsed) {
    return (
      <div className="chat-v2-rail chat-v2-rail-collapsed" data-testid="chat-v2-sessions-collapsed">
        {props.error ? (
          <Tooltip title="Retry loading sessions">
            <Button type="text" icon={<ReloadOutlined />} aria-label="Reload sessions" onClick={props.onRetry} danger />
          </Tooltip>
        ) : (
          <>
            <Popover content={t("chat.chatV2Rail.expandSidebar")} trigger="hover" placement="right">
              <Button type="text" icon={<VerticalRightOutlined />} aria-label={t("chat.chatV2Rail.expandSidebar")} onClick={props.onToggleCollapsed} />
            </Popover>
            {/* The view switch is not repeated in the collapsed rail: 48px cannot fit
                it. Expanding restores it, so neither view is a dead end. */}
            <NewChatWorkspacePopover sessions={props.sessions} skillsCatalog={props.skillsCatalog} skillsLoading={props.skillsLoading} templates={props.templates} templatesLoading={props.templatesLoading} nodes={props.nodes} nodesLoading={props.nodesLoading} onCreate={props.onCreate}>
              <Button type="text" icon={<PlusOutlined />} aria-label={t("chat.chatV2Rail.newChat")} />
            </NewChatWorkspacePopover>
          </>
        )}
      </div>
    );
  }

  return (
    <div className="chat-v2-rail" data-testid="chat-v2-sessions">
      <div className="chat-v2-rail-top">
        {props.viewSwitcher}
        <div className="chat-v2-rail-actions">
          {/* Icon-only, matching the work-desktop "+": the rail header is shared
              by both views, so the two create buttons read as one control. The
              full label lives in aria-label/title instead of taking a whole row
              of the 48px-wide rail. */}
          <NewChatWorkspacePopover sessions={props.sessions} skillsCatalog={props.skillsCatalog} skillsLoading={props.skillsLoading} templates={props.templates} templatesLoading={props.templatesLoading} nodes={props.nodes} nodesLoading={props.nodesLoading} onCreate={props.onCreate}>
            <Button
              size="small"
              type="primary"
              icon={<PlusOutlined />}
              className="chat-v2-new-chat"
              aria-label={t("chat.chatV2Rail.newChat")}
              title={t("chat.chatV2Rail.newChat")}
            />
          </NewChatWorkspacePopover>
          <Tooltip title={allCollapsed ? t("chat.chatV2Rail.expandAll") : t("chat.chatV2Rail.collapseAll")}>
            <Button
              size="small"
              type="text"
              className="chat-v2-collapse-all"
              data-collapsed={allCollapsed ? "true" : "false"}
              icon={allCollapsed ? <NodeExpandOutlined /> : <NodeCollapseOutlined />}
              aria-label={allCollapsed ? t("chat.chatV2Rail.expandAll") : t("chat.chatV2Rail.collapseAll")}
              onClick={toggleAll}
            />
          </Tooltip>
        </div>
      </div>
      <Input
        className="chat-v2-search"
        allowClear
        prefix={<SearchOutlined />}
        placeholder={t("chat.chatV2Rail.searchPlaceholder")}
        aria-label={t("chat.chatV2Rail.searchPlaceholder")}
        value={props.searchQuery}
        onChange={(event) => props.onSearchChange(event.target.value)}
      />
      <div className="chat-v2-session-scroll">
        {props.error ? (
          <div style={{ display: "flex", flexDirection: "column", alignItems: "center", gap: 12, padding: 24 }}>
            {props.refused ? (
              // Not a transient error: the credential is valid but this workspace is
              // not its own, so retrying cannot help. Explain and offer the exits.
              <>
                <Typography.Text strong>{t("sessionGate.title")}</Typography.Text>
                <Typography.Text type="secondary" style={{ textAlign: "center" }}>
                  {t("sessionGate.body")}
                </Typography.Text>
                {props.onPickNode ? (
                  <Button size="small" onClick={props.onPickNode}>
                    {t("sessionGate.pickNode")}
                  </Button>
                ) : null}
                {props.onUseSharedToken ? (
                  <Button size="small" type="primary" onClick={props.onUseSharedToken}>
                    {t("sessionGate.useSharedToken")}
                  </Button>
                ) : null}
              </>
            ) : (
              <>
                <Typography.Text type="danger">{t("chat.chatV2Rail.loadError")}</Typography.Text>
                <Button icon={<ReloadOutlined />} onClick={props.onRetry} size="small">
                  {t("chat.chatV2Rail.retry")}
                </Button>
              </>
            )}
          </div>
        ) : props.loading ? (
          <div className="chat-v2-rail-loading" data-testid="chat-v2-sessions-loading">
            <Skeleton active paragraph={{ rows: 5 }} title={false} />
          </div>
        ) : workspaceGroups.length === 0 ? (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description={props.searchQuery ? t("chat.chatV2Rail.searchNoMatch") : t("chat.chatV2Rail.empty")}
          />
        ) : (
          workspaceGroups.map((w) => (
            <WorkspaceSection
              {...props}
              key={w.key}
              workspace={w}
              t={t}
              // After the spread: SessionsRailProps also carries a `collapsed`
              // (the whole rail), which would otherwise clobber this group's
              // fold state.
              collapsed={isCollapsed(w.key)}
              onToggle={() => toggleGroup(w.key)}
            />
          ))
        )}
      </div>
    </div>
  );
}

function WorkspaceSection(props: {
  workspace: WorkspaceGroup;
  t: ReturnType<typeof useI18n>["t"];
  /** Folded state is owned by the rail so one control can fold every group. */
  collapsed: boolean;
  onToggle: () => void;
} & Omit<SessionsRailProps, "collapsed" | "sessions" | "searchQuery" | "onSearchChange" | "onToggleCollapsed">) {
  const { workspace, t } = props;
  const collapsed = props.collapsed;
  const setCollapsed = props.onToggle;
  const icon = collapsed ? GROUP_ICONS[workspace.type] : GROUP_ICONS_OPEN[workspace.type];

  return (
    <div className="chat-v2-workspace-group">
      <Popover content={<WorkspacePopover w={workspace} t={t} />} trigger="hover" placement="right" mouseEnterDelay={0.5}>
        <div
          className="chat-v2-workspace-header"
          role="button"
          tabIndex={0}
          onClick={setCollapsed}
          onKeyDown={(e) => {
            if (e.key === "Enter" || e.key === " ") {
              e.preventDefault();
              setCollapsed();
            }
          }}
          aria-expanded={!collapsed}
        >
          <span className="chat-v2-workspace-icon">{icon}</span>
          <span className="chat-v2-workspace-label">{workspace.label}</span>
          <span className="chat-v2-workspace-count">{workspace.count}</span>
        </div>
      </Popover>
      {!collapsed && (
        <div className="chat-v2-workspace-body">
          {workspace.dateGroups.map((group) => (
            <div key={group.label} className="chat-v2-session-group">
              <Typography.Text className="chat-v2-session-group-label">{group.label}</Typography.Text>
              {group.sessions.map((session) => {
                const active = session.session_id === props.activeSessionId;
                const isDeleting = props.deletingSessionId === session.session_id;
                return (
                  <Popover
                    key={session.session_id}
                    content={<SessionPopover s={session} onDelete={props.onDelete} onRename={props.onRename} isDeleting={isDeleting} renaming={props.renamingSessionId === session.session_id} t={t} />}
                    trigger="hover"
                    placement="right"
                    mouseEnterDelay={0.5}
                  >
                    <div
                      role="button"
                      tabIndex={0}
                      data-testid={`chat-v2-session-${session.session_id}`}
                      className={`chat-v2-session-item${active ? " chat-v2-session-item-active" : ""}`}
                      onClick={() => props.onSelect(session)}
                      onMouseEnter={() => props.onPrefetch?.(session)}
                      onKeyDown={(event) => {
                        if (event.key === "Enter" || event.key === " ") {
                          event.preventDefault();
                          props.onSelect(session);
                        }
                      }}
                    >
                      <MessageOutlined className="chat-v2-session-icon" />
                      <span className="chat-v2-session-title">
                        {session.title || session.locator.key || session.session_id}
                      </span>
                      {session.running ? <Badge status="processing" /> : null}
                      {active ? (
                        <Popconfirm title={t("chat.chatV2Rail.deleteConfirm")} onConfirm={() => props.onDelete(session)}>
                          <Button
                            type="text"
                            size="small"
                            icon={<DeleteOutlined />}
                            aria-label={t("chat.chatV2Rail.popoverDelete")}
                            loading={isDeleting}
                            className="chat-v2-session-delete"
                            onClick={(event) => event.stopPropagation()}
                          />
                        </Popconfirm>
                      ) : null}
                    </div>
                  </Popover>
                );
              })}
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
