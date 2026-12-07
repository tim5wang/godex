import { useCallback, useState, useRef, useEffect, useMemo, lazy, Suspense } from "react";
import { Input, Button, Modal, message, Tag, Select, Segmented, Spin } from "antd";
import { SaveOutlined, FolderOpenOutlined, MenuFoldOutlined, MenuUnfoldOutlined, ReloadOutlined, CloseOutlined } from "@ant-design/icons";
import { useSettingsStore } from "../../store/settings";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { readFile, writeFile, deleteFile, mkdirFile, renameFile } from "../../lib/api";
import FileTree from "./FileTree";
import CodeEditor from "./CodeEditor";
import { FilesGitChanges, GitDiffPane } from "./FilesGitChanges";
import { classifyGitChange, useGitStatus } from "./gitChanges";
import { useI18n } from "../../i18n";
import type { GitDiffBase } from "../../lib/api";
import type { MetaResponse } from "../../lib/types";
import { getMeta } from "../../lib/api";
import { useNodeContextStore } from "../../store/nodeContext";
import { filesViewKey, readFilesView, useRememberFilesView } from "./filesViewState";
import { NewEntryModal, type NewEntryRequest } from "./NewEntryModal";
import { isCreatedFile, type NewEntryKind } from "./newEntry";
import { MarkdownContent } from "../../components/MarkdownContent";
import { createPreviewImageResolver, previewStaticUrl } from "../../lib/previewUrl";
import { getSpreadsheetKind } from "./spreadsheetKind";
import { getOfficeKind, isRenderableOfficeKind } from "./officeKind";
import { FileTabStrip } from "./FileTabStrip";
import {
  activeTab,
  closeAllTabs,
  closeTab,
  applyDiskContent,
  findTab,
  isMarkdownPath,
  markTabSaved,
  openTab,
  renameTab,
  restoreTabs,
  setTabContent,
  setTabView,
  type TabsState,
} from "./fileTabs";

const MAX_FILE_SIZE = 500 * 1024;
const DEFAULT_SIDEBAR_WIDTH = 280;
const MIN_SIDEBAR_WIDTH = 150;
const MAX_SIDEBAR_WIDTH = 600;

// Lazy for the same reason as the dock panel: this page is its own deferred chunk, but the
// tokenizer and SheetJS must still not join it. Only the extension switch is eager.
const LazySpreadsheetPreview = lazy(async () => ({ default: (await import("./SpreadsheetPreview")).SpreadsheetPreview }));
// Office previews are lazy for the same reason: this page is its own deferred chunk, but
// docx-preview/pptx-preview (and JSZip) must still not join it until a document is opened.
const LazyOfficePreview = lazy(async () => ({ default: (await import("./OfficePreview")).OfficePreview }));

function parentDirOf(path: string): string {
  const idx = path.lastIndexOf("/");
  return idx === -1 ? "." : path.substring(0, idx);
}

/** Resolve workspace-relative image srcs in a Markdown preview to the static
 *  preview route. `<img>` cannot send an Authorization header, so the token rides in
 *  the query string — the same model the Files dock preview uses, built by the same
 *  helper so the `/api` prefix cannot go missing on one surface only.
 *
 *  The token is NOT required: a server without a web token serves that route as
 *  operator (fail-open), so bailing out here only broke images on tokenless setups. */
export function makeImageResolver(filePath: string | null, workspaceRoot: string, token: string | null) {
  if (!filePath) return undefined;
  return createPreviewImageResolver({
    baseDir: parentDirOf(filePath),
    root: workspaceRoot && workspaceRoot !== "." ? workspaceRoot : null,
    token,
  });
}

/** Raw-bytes URL for a table preview on this surface.
 *
 *  Same `/preview/static` route (and the same `previewStaticUrl` builder) the image
 *  resolver uses, because `<img>`/`fetch` cannot send an Authorization header and a
 *  spreadsheet is read as bytes, not as text. This page has no relay target, matching
 *  the rest of its API calls. */
export function makeSpreadsheetUrl(filePath: string | null, workspaceRoot: string, token: string | null): string {
  if (!filePath) return "";
  return previewStaticUrl({
    path: filePath,
    root: workspaceRoot && workspaceRoot !== "." ? workspaceRoot : null,
    token,
  });
}

/** Raw-bytes URL for an Office preview on this surface.
 *
 *  A .docx/.pptx is a zip container, so it must be fetched as bytes from the same
 *  `/preview/static` route — `readFile` decodes to text and corrupts it. Kept as its own
 *  named export (rather than reusing makeSpreadsheetUrl) so the two call sites stay
 *  individually greppable and the test can assert each one uses the raw route. */
export function makeOfficeUrl(filePath: string | null, workspaceRoot: string, token: string | null): string {
  if (!filePath) return "";
  return previewStaticUrl({
    path: filePath,
    root: workspaceRoot && workspaceRoot !== "." ? workspaceRoot : null,
    token,
  });
}

function useWorkspaceMeta(node: string | null) {
  return useQuery({
    queryKey: ["workspaceMeta", node],
    queryFn: () => getMeta(),
    staleTime: Infinity,
  });
}

function getRecentWorkspaces(): string[] {
  try {
    const raw = localStorage.getItem("godex-recent-workspaces");
    return raw ? JSON.parse(raw) : [];
  } catch {
    return [];
  }
}

function saveRecentWorkspace(root: string) {
  const recents = getRecentWorkspaces().filter((r) => r !== root);
  recents.unshift(root);
  localStorage.setItem("godex-recent-workspaces", JSON.stringify(recents.slice(0, 10)));
}

export default function FilesPage() {
  const node = useNodeContextStore((s) => s.nodeID);
  return <FilesPageHost key={node ?? "local"} node={node} />;
}

function FilesPageHost({ node }: { node: string | null }) {
  const { data: meta } = useWorkspaceMeta(node);
  const workspaceKey = filesViewKey("workspace", "", node);
  const [workspaceOverride, setWorkspaceRoot] = useState<string | null>(() => readFilesView(workspaceKey).workspaceRoot ?? null);
  // Async metadata remains the default until a workspace is explicitly chosen.
  const workspaceRoot = workspaceOverride ?? meta?.workspace_dir ?? "";
  useRememberFilesView(workspaceKey, { workspaceRoot: workspaceOverride ?? undefined });
  const viewKey = filesViewKey("page", workspaceRoot, node);
  // Do not expose a selectable tree for an unresolved root; its selection would
  // otherwise be lost when metadata remounts the actual workspace.
  if (!workspaceRoot) return <Spin />;
  return <FilesWorkspace key={viewKey} viewKey={viewKey} workspaceRoot={workspaceRoot} setWorkspaceRoot={setWorkspaceRoot} />;
}

function FilesWorkspace({ viewKey, workspaceRoot, setWorkspaceRoot }: {
  viewKey: string;
  workspaceRoot: string;
  setWorkspaceRoot: (root: string) => void;
}) {
  const token = useSettingsStore((s) => s.token);
  const queryClient = useQueryClient();
  const restored = useRef(readFilesView(viewKey)).current;
  const [rootInput, setRootInput] = useState("");
  // Multi-file tabs: every open file keeps its own buffer, so switching tabs (or
  // opening another file) no longer has to ask "save / discard / cancel" first.
  const [tabs, setTabs] = useState<TabsState>(() =>
    restoreTabs(
      restored.tabs ??
        (restored.selectedPath ? [{ path: restored.selectedPath, draft: restored.draft }] : undefined),
      restored.activePath ?? restored.selectedPath ?? null,
    ),
  );
  const tab = activeTab(tabs);
  const selectedFile = tabs.activePath;
  const editorContent = tab?.content ?? "";
  const isDirty = tab?.dirty ?? false;
  // Large-file flag is per path, not per session: one big file must not make every
  // other tab read-only.
  const [largeFiles, setLargeFiles] = useState<Record<string, boolean>>({});
  const isLargeFile = selectedFile ? !!largeFiles[selectedFile] : false;
  const [refreshKey, setRefreshKey] = useState(0);

  // Sidebar shows either the file tree or the Git change list; the editor area
  // shows either the editor or the changed file's Git diff. Both are explicit
  // so a Git diff is never confused with the unsaved-edits comparison.
  const { t } = useI18n();
  const [sidebarView, setSidebarView] = useState<"files" | "changes">(restored.sidebarView ?? "files");
  // The shared new-entry dialog (same component the dock panel uses), so the two Files
  // surfaces cannot drift into two different dialogs again.
  const [newEntry, setNewEntry] = useState<NewEntryRequest | null>(null);
  // A created folder has no content to open, so it is revealed (ancestors expanded) instead of
  // selected; the tree resets on refresh, so without this the folder would appear nowhere.
  const [revealPath, setRevealPath] = useState<string | null>(null);
  const [editorView, setEditorView] = useState<"editor" | "git">(restored.editorView ?? "editor");
  const [gitBase, setGitBase] = useState<GitDiffBase>(restored.gitBase ?? "head");
  useRememberFilesView(viewKey, {
    selectedPath: tabs.activePath ?? undefined,
    tabs: tabs.tabs.map((tab) => ({ path: tab.path, draft: tab.dirty ? tab.content : undefined, view: tab.view })),
    activePath: tabs.activePath ?? undefined,
    sidebarView, editorView, gitBase,
  });
  // FilesPage has no relay target, so an empty root only means meta has not
  // loaded yet; skip the request rather than reading the default workspace's
  // status and showing its changes for a path the user has not opened.
  const gitStatus = useGitStatus({ token, root: workspaceRoot, refreshKey, enabled: !!workspaceRoot });
  const changedPaths = useMemo(() => {
    const map = new Map<string, ReturnType<typeof classifyGitChange>>();
    for (const file of gitStatus.data?.files ?? []) {
      map.set(file.path, classifyGitChange(file));
    }
    return map;
  }, [gitStatus.data]);
  const selectedChangeKind = selectedFile ? changedPaths.get(selectedFile) : undefined;
  // A deleted file has no content to read: opening it must show its Git diff
  // instead of a 404 from /files/read.
  const isDeletedSelection = selectedChangeKind === "deleted";

  // Sidebar layout state
  const [sidebarWidth, setSidebarWidth] = useState(DEFAULT_SIDEBAR_WIDTH);
  const [sidebarCollapsed, setSidebarCollapsed] = useState(false);
  const dragRef = useRef<{ startX: number; startWidth: number } | null>(null);
  const prevWidthRef = useRef(DEFAULT_SIDEBAR_WIDTH);

  const readFileQuery = useQuery({
    queryKey: ["readFile", viewKey, selectedFile],
    queryFn: async () => {
      if (!selectedFile) return null;
      const res = await readFile(token, selectedFile, workspaceRoot);
      const isLarge = res.size > MAX_FILE_SIZE;
      setLargeFiles((prev) => (prev[res.path] === isLarge ? prev : { ...prev, [res.path]: isLarge }));
      return res;
    },
    // Only fetch while this tab still has nothing from disk. A tab that was already
    // loaded is served from its own buffer, so switching back is instant.
    enabled: !!selectedFile && !!workspaceRoot && !isDeletedSelection && !tab?.loaded,
  });

  // Adopt the file read from disk into ITS tab (never into whichever tab is active
  // when the response lands). A dirty buffer is preserved by applyDiskContent.
  const readData = readFileQuery.data;
  useEffect(() => {
    if (readData?.path) {
      setTabs((prev) => applyDiskContent(prev, readData.path, readData.content));
    }
  }, [readData]);

  const writeMutation = useMutation({
    mutationFn: async ({ path, content }: { path: string; content: string }) => {
      await writeFile(token, path, content, workspaceRoot);
    },
    onSuccess: (_data, variables) => {
      setTabs((prev) => markTabSaved(prev, variables.path, variables.content));
      message.success("File saved");
      setRefreshKey((k) => k + 1);
    },
    onError: (err: Error) => {
      message.error(`Save failed: ${err.message}`);
    },
  });

  const deleteMutation = useMutation({
    mutationFn: async (path: string) => {
      await deleteFile(token, path, workspaceRoot);
    },
    onSuccess: (_data, path) => {
      message.success("Deleted");
      // Close the tab of the deleted file; its buffer cannot be saved anyway.
      setTabs((prev) => closeTab(prev, path));
      setRefreshKey((k) => k + 1);
    },
    onError: (err: Error) => {
      message.error(`Delete failed: ${err.message}`);
    },
  });

  const renameMutation = useMutation({
    mutationFn: async ({ from, to }: { from: string; to: string }) => {
      await renameFile(token, from, to, workspaceRoot);
    },
    onSuccess: (_data, { from, to }) => {
      message.success("Renamed");
      // Follow the rename so the open buffer is not orphaned under the old path.
      setTabs((prev) => renameTab(prev, from, to));
      setRefreshKey((k) => k + 1);
    },
    onError: (err: Error) => {
      message.error(`Rename failed: ${err.message}`);
    },
  });

  const handleSelectFile = useCallback((path: string) => {
    // Tree selection means source, even if this same file was open as a diff.
    setEditorView("editor");
    // Opening an already-open path only focuses it: buffers live in the tab, so this
    // can never discard what the user typed.
    setTabs((prev) => openTab(prev, path));
  }, []);

  /** Tabs keep every buffer, so a switch never needs to ask about unsaved edits. The
   *  prompt moved to CLOSING a dirty tab, which is the point where edits are lost. */
  const handleUnsavedPrompt = useCallback(async (_nextPath: string): Promise<"save" | "discard" | "cancel"> => {
    return "discard";
  }, []);

  const handleSave = useCallback(() => {
    if (tab?.dirty && selectedFile) {
      writeMutation.mutate({ path: selectedFile, content: tab.content });
    }
  }, [tab, selectedFile, writeMutation]);

  const handleEditorChange = useCallback((content: string) => {
    if (!selectedFile) return;
    setTabs((prev) => setTabContent(prev, selectedFile, content));
  }, [selectedFile]);

  /** Closing a dirty tab is where edits are actually lost, so that is what confirms. */
  const handleCloseTab = useCallback((path: string) => {
    const target = findTab(tabs, path);
    if (!target?.dirty) {
      setTabs((prev) => closeTab(prev, path));
      return;
    }
    Modal.confirm({
      title: t("files.unsavedSwitchTitle") || "Unsaved changes",
      content: t("files.closeTabConfirm", { path }) || `"${path}" has unsaved changes. Close it and discard them?`,
      okText: t("files.closeTab") || "Close",
      okType: "danger",
      cancelText: t("files.cancel") || "Cancel",
      onOk: () => setTabs((prev) => closeTab(prev, path)),
    });
  }, [tabs, t]);

  const handleCloseAllTabs = useCallback(() => {
    const dirty = tabs.tabs.filter((tab) => tab.dirty).length;
    if (dirty === 0) {
      setTabs(closeAllTabs());
      return;
    }
    Modal.confirm({
      title: t("files.unsavedSwitchTitle") || "Unsaved changes",
      content: t("files.closeAllConfirm", { count: dirty }) || `${dirty} tab(s) have unsaved changes. Close all and discard their edits?`,
      okText: t("files.closeAllTabs") || "Close all",
      okType: "danger",
      cancelText: t("files.cancel") || "Cancel",
      onOk: () => setTabs(closeAllTabs()),
    });
  }, [tabs, t]);

  const handleNewFile = useCallback(
    (parentPath: string) => {
      setNewEntry({ kind: "file", parentDir: parentPath });
    },
    [],
  );

  const handleNewFolder = useCallback(
    (parentPath: string) => {
      setNewEntry({ kind: "folder", parentDir: parentPath });
    },
    [],
  );

  /** Performs the create for the open dialog. A rejection propagates to the modal, which stays
   *  open and shows the message, so a failed create can never look like a success. */
  const createEntry = useCallback(
    async (kind: NewEntryKind, path: string) => {
      if (kind === "folder") {
        await mkdirFile(token, path, workspaceRoot);
        message.success(t("files.folderCreated"));
        return;
      }
      await writeFile(token, path, "", workspaceRoot);
      message.success(t("files.fileCreated"));
    },
    [token, workspaceRoot, t],
  );

  const handleEntryCreated = useCallback((path: string, kind: NewEntryKind) => {
    setNewEntry(null);
    setRefreshKey((k) => k + 1);
    // Only a file can be opened in the editor; a folder would make the reader request fail.
    if (isCreatedFile(kind)) {
      setRevealPath(null);
      setTabs((prev) => openTab(prev, path));
      setEditorView("editor");
    } else {
      setRevealPath(path);
    }
  }, []);

  const handleDelete = useCallback(
    (path: string) => {
      Modal.confirm({
        title: "Delete",
        content: `Are you sure you want to delete "${path}"?`,
        okText: "Delete",
        okType: "danger",
        onOk: () => { deleteMutation.mutate(path); },
      });
    },
    [deleteMutation],
  );

  const handleRename = useCallback(
    (path: string) => {
      let newName = "";
      const parentDir = path.includes("/") ? path.substring(0, path.lastIndexOf("/")) : ".";
      Modal.confirm({
        title: "Rename",
        content: (
          <Input
            placeholder="new-name"
            defaultValue={path.split("/").pop()}
            onChange={(e) => { newName = e.target.value; }}
          />
        ),
        onOk: () => {
          if (!newName.trim()) return;
          const to = parentDir === "." ? newName.trim() : `${parentDir}/${newName.trim()}`;
          renameMutation.mutate({ from: path, to });
        },
      });
    },
    [renameMutation],
  );

  const handleSwitchWorkspace = useCallback(() => {
    const trimmed = rootInput.trim();
    if (!trimmed) return;
    setWorkspaceRoot(trimmed);
    saveRecentWorkspace(trimmed);
    setRootInput("");
  }, [rootInput, setWorkspaceRoot]);

  // Sidebar resize via drag
  const handleDragStart = useCallback((e: React.MouseEvent) => {
    e.preventDefault();
    dragRef.current = { startX: e.clientX, startWidth: sidebarWidth };
    const handleMouseMove = (ev: MouseEvent) => {
      if (!dragRef.current) return;
      const delta = ev.clientX - dragRef.current.startX;
      const newWidth = Math.max(MIN_SIDEBAR_WIDTH, Math.min(MAX_SIDEBAR_WIDTH, dragRef.current.startWidth + delta));
      setSidebarWidth(newWidth);
    };
    const handleMouseUp = () => {
      dragRef.current = null;
      document.removeEventListener("mousemove", handleMouseMove);
      document.removeEventListener("mouseup", handleMouseUp);
      document.body.style.cursor = "";
      document.body.style.userSelect = "";
    };
    document.addEventListener("mousemove", handleMouseMove);
    document.addEventListener("mouseup", handleMouseUp);
    document.body.style.cursor = "col-resize";
    document.body.style.userSelect = "none";
  }, [sidebarWidth]);

  const toggleSidebar = useCallback(() => {
    setSidebarCollapsed((prev) => {
      if (!prev) {
        prevWidthRef.current = sidebarWidth;
        return true;
      }
      setSidebarWidth(prevWidthRef.current);
      return false;
    });
  }, [sidebarWidth]);

  const recentWorkspaces = getRecentWorkspaces();

  return (
    <div style={{ display: "flex", flexDirection: "column", height: "100%", overflow: "hidden" }}>
      {/* Workspace Selector */}
      <div style={{ padding: "8px 12px", borderBottom: "1px solid #30363d", display: "flex", gap: 8, alignItems: "center", flexShrink: 0 }}>
        <Button
          type="text"
          size="small"
          icon={sidebarCollapsed ? <MenuUnfoldOutlined /> : <MenuFoldOutlined />}
          onClick={toggleSidebar}
          title={sidebarCollapsed ? "Expand sidebar" : "Collapse sidebar"}
          style={{ color: "#8b949e" }}
        />
        <FolderOpenOutlined style={{ color: "#8b949e" }} />
        <Input
          size="small"
          placeholder="Workspace path..."
          value={rootInput || workspaceRoot}
          onChange={(e) => setRootInput(e.target.value)}
          onPressEnter={handleSwitchWorkspace}
          style={{ flex: 1, maxWidth: 400 }}
        />
        <Button size="small" onClick={handleSwitchWorkspace} disabled={!rootInput.trim()}>
          Switch
        </Button>
        <Button
          size="small"
          icon={<ReloadOutlined />}
          title="Refresh file tree"
          aria-label="Refresh file tree"
          onClick={() => setRefreshKey((k) => k + 1)}
        />
        {recentWorkspaces.length > 0 && (
          <Select
            size="small"
            placeholder="Recent..."
            value={undefined}
            onChange={(v) => {
              if (!v) return;
              setWorkspaceRoot(v);
              saveRecentWorkspace(v);
            }}
            options={recentWorkspaces.map((r) => ({ value: r, label: r }))}
            style={{ minWidth: 120 }}
            allowClear
          />
        )}
      </div>

      {/* File header */}
      {selectedFile && (
        <div style={{ padding: "4px 12px", borderBottom: "1px solid #30363d", display: "flex", alignItems: "center", gap: 8, flexShrink: 0, fontSize: 13, flexWrap: "wrap" }}>
          <span style={{ color: "#e6edf3", flex: 1, minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{selectedFile}</span>
          {selectedChangeKind && (
            <Tag color={selectedChangeKind === "deleted" ? "red" : selectedChangeKind === "untracked" ? "default" : "gold"}>
              {selectedChangeKind}
            </Tag>
          )}
          {isDirty && <Tag color="warning">Unsaved</Tag>}
          {isLargeFile && <Tag color="warning">Large File (Read Only)</Tag>}
          {/* Markdown opens rendered; source is one click away. The choice is stored per
              tab, so flipping one file does not change the default for the next. */}
          {isMarkdownPath(selectedFile) || getSpreadsheetKind(selectedFile) || isRenderableOfficeKind(getOfficeKind(selectedFile)) ? (
            <Segmented
              size="small"
              value={tab?.view ?? "preview"}
              onChange={(value) => setTabs((prev) => setTabView(prev, selectedFile, value as "preview" | "source"))}
              options={[
                { value: "preview", label: t("files.viewPreview") || "Preview" },
                { value: "source", label: t("files.viewSource") || "Source" },
              ]}
              data-testid="files-page-markdown-mode"
            />
          ) : null}
          {/* Switching to the Git diff must not lose unsaved edits: the editor
              stays mounted with its content, this only changes what is shown. */}
          <Segmented
            size="small"
            value={editorView}
            onChange={(value) => setEditorView(value as "editor" | "git")}
            options={[
              { value: "editor", label: t("files.viewEditor") || "Editor" },
              { value: "git", label: t("files.viewGitDiff") || "Git diff" },
            ]}
            data-testid="files-page-view-mode"
          />
          {!isLargeFile && !isDeletedSelection && (
            <Button size="small" icon={<SaveOutlined />} disabled={!isDirty} onClick={handleSave}>
              Save
            </Button>
          )}
        </div>
      )}

      {/* Open file tabs. Switching never prompts: each tab owns its buffer, so nothing
          is lost by looking at another file. Closing a DIRTY tab is what confirms.
          "Close all" lives in the tab's context menu, not as a strip button: the strip
          is the scarcest horizontal space here and a permanent button competes with the
          file names. */}
      <FileTabStrip
        state={tabs}
        stripTestId="files-page-tabs"
        tabTestIdPrefix="files-tab"
        onSelect={(path) => setTabs((prev) => openTab(prev, path))}
        onClose={handleCloseTab}
        onCloseAll={handleCloseAllTabs}
        labels={{
          close: t("files.closeTab") || "Close",
          closeAll: t("files.closeAllTabs") || "Close all",
        }}
      />

      {/* Main content */}
      <div style={{ flex: 1, display: "flex", overflow: "hidden" }}>
        {/* Sidebar */}
        {!sidebarCollapsed && (
          <div style={{ width: sidebarWidth, minWidth: MIN_SIDEBAR_WIDTH, maxWidth: MAX_SIDEBAR_WIDTH, borderRight: "1px solid #30363d", overflow: "hidden", display: "flex", flexShrink: 0 }}>
            <div style={{ flex: 1, overflow: "hidden", display: "flex", flexDirection: "column", minWidth: 0 }}>
              {/* File tree ↔ Git changes. The change list is the discoverable
                  entry point for Git state; the tree stays the file browser. */}
              <Segmented
                size="small"
                block
                value={sidebarView}
                onChange={(value) => setSidebarView(value as "files" | "changes")}
                options={[
                  { value: "files", label: t("files.fileTree") || "Files" },
                  { value: "changes", label: `${t("files.gitChanges") || "Changes"}${changedPaths.size ? ` (${changedPaths.size})` : ""}` },
                ]}
                data-testid="files-page-sidebar-mode"
                style={{ margin: "4px 6px" }}
              />
              <div style={{ flex: 1, minHeight: 0, overflow: "auto" }}>
                {sidebarView === "changes" ? (
                  <FilesGitChanges
                    token={token}
                    cwd={workspaceRoot}
                    refreshKey={refreshKey}
                    selectedPath={selectedFile ?? undefined}
                    onSelectPath={async (path) => {
                      // Same guard as the tree: opening a change must not silently
                      // discard the edited buffer.
                      const action = await handleUnsavedPrompt(path);
                      if (action === "cancel") return;
                      handleSelectFile(path);
                      setEditorView("git");
                    }}
                    onRefresh={() => setRefreshKey((k) => k + 1)}
                    t={t}
                  />
                ) : (
                  <FileTree
                    workspaceRoot={workspaceRoot}
                    selectedPath={selectedFile}
                    focusPath={selectedFile}
                    revealPath={revealPath}
                    onSelectFile={handleSelectFile}
                    onUnsavedPrompt={handleUnsavedPrompt}
                    onNewFile={handleNewFile}
                    onNewFolder={handleNewFolder}
                    onDelete={handleDelete}
                    onRename={handleRename}
                    refreshKey={refreshKey}
                    searchQuery=""
                  />
                )}
              </div>
            </div>
            {/* Drag handle */}
            <div
              onMouseDown={handleDragStart}
              style={{
                width: 5,
                cursor: "col-resize",
                background: "transparent",
                flexShrink: 0,
                position: "relative",
                zIndex: 10,
              }}
              onMouseEnter={(e) => { (e.currentTarget as HTMLElement).style.background = "#1f6feb"; }}
              onMouseLeave={(e) => { (e.currentTarget as HTMLElement).style.background = "transparent"; }}
            />
          </div>
        )}

        {/* Editor / Git diff */}
        <div style={{ flex: 1, overflow: "hidden", minWidth: 0 }}>
          {selectedFile ? (
            editorView === "git" || isDeletedSelection ? (
              <GitDiffPane
                token={token}
                path={selectedFile}
                cwd={workspaceRoot}
                base={gitBase}
                onBaseChange={setGitBase}
                refreshKey={refreshKey}
                t={t}
              />
            ) : tab?.view === "preview" && isMarkdownPath(selectedFile) ? (
              /* Rendered Markdown. Relative image srcs resolve through the
                 authenticated static route, same model as the Files dock preview. */
              <div
                className="files-markdown-render"
                data-testid="files-page-markdown-preview"
                style={{ height: "100%", overflow: "auto", padding: "12px 16px" }}
              >
                <MarkdownContent
                  content={editorContent}
                  forceMarkdown
                  resolveImageUrl={makeImageResolver(selectedFile, workspaceRoot, token)}
                />
              </div>
            ) : tab?.view === "preview" && getSpreadsheetKind(selectedFile) ? (
              /* CSV / TSV / XLSX as a real table, read from the raw-bytes route. The
                 source view stays one click away (the Preview/Source toggle below), so
                 inline text editing of a CSV is not lost. */
              <Suspense
                fallback={
                  <div style={{ display: "grid", height: "100%", placeItems: "center" }}>
                    <Spin size="small" />
                  </div>
                }
              >
                <LazySpreadsheetPreview
                  path={selectedFile}
                  url={makeSpreadsheetUrl(selectedFile, workspaceRoot, token)}
                  t={t}
                  reloadKey={refreshKey}
                />
              </Suspense>
            ) : tab?.view === "preview" && getOfficeKind(selectedFile) ? (
              /* DOCX / PPTX rendered as a real document, from the raw-bytes route. Legacy
                 .doc/.ppt also land here and get an explicit "unsupported" notice instead
                 of their bytes rendered as text. */
              <Suspense
                fallback={
                  <div style={{ display: "grid", height: "100%", placeItems: "center" }}>
                    <Spin size="small" />
                  </div>
                }
              >
                <LazyOfficePreview
                  path={selectedFile}
                  url={makeOfficeUrl(selectedFile, workspaceRoot, token)}
                  t={t}
                  reloadKey={refreshKey}
                />
              </Suspense>
            ) : (
              <CodeEditor
                content={editorContent}
                filePath={selectedFile}
                readOnly={isLargeFile}
                onSave={handleSave}
                onChange={handleEditorChange}
                root={workspaceRoot}
                token={token}
              />
            )
          ) : (
            <div style={{ display: "flex", alignItems: "center", justifyContent: "center", height: "100%", color: "#8b949e" }}>
              Select a file from the tree to edit
            </div>
          )}
        </div>
      </div>
      <NewEntryModal
        request={newEntry}
        create={createEntry}
        onCreated={handleEntryCreated}
        onCancel={() => setNewEntry(null)}
        t={t}
      />
    </div>
  );
}
