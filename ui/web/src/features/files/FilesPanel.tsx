import React, { lazy, Suspense, useEffect, useMemo, useRef, useState } from "react";
import { Alert, Button, Dropdown, Input, Segmented, Space, Spin, Typography, message, Modal, Select } from "antd";
import { MenuFoldOutlined, MenuUnfoldOutlined, PlusOutlined, UploadOutlined, FolderOpenOutlined, SaveOutlined, ReloadOutlined, FileAddOutlined, FolderAddOutlined } from "@ant-design/icons";
import FileTree from "./FileTree";
import CodeEditor from "./CodeEditor";
import BinaryPreview, { type BinaryPreviewKind } from "./BinaryPreview";
import { useNodeContextStore } from "../../store/nodeContext";
import { filesViewKey, readFilesView, useRememberFilesView } from "./filesViewState";
import { FilesGitChanges, GitDiffPane } from "./FilesGitChanges";
import { classifyGitChange, useGitStatus } from "./gitChanges";
import type { GitDiffBase } from "../../lib/api";
import { DiffView } from "../../components/DiffView";
import { computeLineDiff } from "./diffLines";
import { MarkdownContent } from "../../components/MarkdownContent";
import { getSpreadsheetKind } from "./spreadsheetKind";
import { getOfficeKind, isRenderableOfficeKind } from "./officeKind";
import { useLayoutStore } from "../../store/layout";
import { useSettingsStore } from "../../store/settings";
import { useI18n } from "../../i18n";
import { mkdirFile, readFile, writeFile, deleteFile, renameFile, searchFiles, type FileSearchResult } from "../../lib/api";
import { NewEntryModal, type NewEntryRequest } from "./NewEntryModal";
import { apiUrl, createPreviewImageResolver, previewStaticUrl } from "../../lib/previewUrl";
import { isCreatedFile, type NewEntryKind } from "./newEntry";
import { FileTabStrip } from "./FileTabStrip";
import {
  activeTab,
  applyDiskContent,
  closeAllTabs,
  closeTab,
  findTab,
  markTabSaved,
  openTab,
  renameTab,
  restoreTabs,
  setTabContent,
  type TabsState,
} from "./fileTabs";

// The spreadsheet wrapper is itself a lazy chunk. Its own weight is small, but it is
// statically reachable from this panel, which is part of the ChatPage chunk — so an
// eager import would put spreadsheet JSX into the chunk every chat session downloads.
// Only `getSpreadsheetKind` (a pure extension switch) is imported eagerly: the panel must
// be able to decide whether a file is a table without loading anything.
const LazySpreadsheetPreview = lazy(async () => ({ default: (await import("./SpreadsheetPreview")).SpreadsheetPreview }));

// Same reasoning for the Office previews: the wrapper is tiny, but it is statically
// reachable from this panel (which the ChatPage chunk owns), so importing it eagerly
// would put its JSX — and its eager `getOfficeKind` — into every chat session. Only the
// pure extension switch is imported eagerly, because the panel must decide whether a
// file is a Word/PowerPoint document without loading a renderer.
const LazyOfficePreview = lazy(async () => ({ default: (await import("./OfficePreview")).OfficePreview }));

// P2 / T6 (SPEC §4.3): the files panel is now mountable in two
// surfaces:
//
//   * mode="page" — a transparent host for the existing <FilesPage>
//     route. A2 does not wire the route itself; the page is unchanged
//     and continues to render its own header + body. We export the
//     container so a follow-up commit can wrap the page in <FilesPanel
//     mode="page"> without touching the page's internal layout.
//
//   * mode="dock" — a self-contained IDE-style panel:
//       - top toolbar (new folder / upload / search / breadcrumb)
//       - left tree (FileTree, collapsible to icon)
//       - right code preview (CodeEditor, read-only)
//
// Data flow:
//   * selectFilesLayoutState(state) → { collapsed, width, iconOnlyWidth }
//   * The store flag panels.files.width (default 320) drives the
//     dock column's expanded width; the collapsed strip is the fixed
//     40px bookmark per SPEC §4.5.
//   * Files list and tree come from features/files/FileTree.tsx via
//     the existing listFiles API; preview comes from CodeEditor.
//
// A2 deliberately does NOT mount this component into CenterGrid; that
// integration is P2-b and lives in its own commit.

export type FilesPanelProps = {
  mode: "dock" | "page";
  /** Initial directory to show in the tree. Defaults to "." */
  cwd?: string;
  /** Session-scoped relay target (exec_mode=relay:<node>); file ops go
   * through the center proxy to that node. Empty = local center. */
  relayNode?: string;
  /** Optional currently-selected file path (highlights in tree + shows in preview). */
  selectedPath?: string;
  /** Notify parent when the user picks a different file in the tree. */
  onSelect?: (path: string) => void;
  /** Attach a selected workspace file to the active chat composer. */
  onAttachFile?: (file: File) => void;
  /** Fill the parent grid cell and ignore the dock collapsed strip state. */
  fillContainer?: boolean;
  /** Transparent wrapper children for mode="page". */
  children?: React.ReactNode;
  /** When set (changed), select + preview this file and auto-expand the tree chain. */
  focusPath?: string | null;
};

/** How the preview pane renders the active tab.
 *  "diff" is the UNSAVED-edits comparison and "git" the real Git diff: they stay
 *  separate modes so an unsaved buffer can never be read as repository history. */
export type PreviewViewMode = "source" | "render" | "diff" | "git";

export function FilesPanel(props: FilesPanelProps) {
  const { mode } = props;
  if (mode === "page") {
    return <FilesPanelPageHost>{props.children}</FilesPanelPageHost>;
  }
  return <FilesPanelDock {...props} />;
}

function FilesPanelPageHost({ children }: { children?: React.ReactNode }) {
  // mode="page" is a transparent container. The <FilesPage> route
  // owns its own header / body and is mounted by the router.
  return <div data-testid="files-panel-page-host">{children}</div>;
}

function FilesPanelDock(props: FilesPanelProps) {
  const node = useNodeContextStore((s) => s.nodeID);
  const viewKey = filesViewKey("dock", props.relayNode ? "" : (props.cwd ?? "."), node, props.relayNode);
  return <FilesPanelDockWorkspace key={viewKey} {...props} viewKey={viewKey} />;
}

function FilesPanelDockWorkspace(props: FilesPanelProps & { viewKey: string }) {
  const restored = useRef(readFilesView(props.viewKey)).current;
  const initialPath = props.focusPath || props.selectedPath || restored.selectedPath;
  const { t } = useI18n();
  const token = useSettingsStore((state) => state.token);
  const relayNode = props.relayNode;
  // Relay sessions run tools on the remote node: the A-side cwd (a local
  // path) does not exist there, so pass an empty root and let the node
  // resolve its own workspace (resolveFileRootFromParam falls back to the
  // node's workspace_dir). Non-relay sessions keep the caller's cwd.
  const cwd = relayNode ? "" : (props.cwd ?? ".");
  const layoutCollapsed = useLayoutStore((state) => state.panels.files.collapsed);
  const layoutWidth = useLayoutStore((state) => state.panels.files.width ?? 320);
  const setWidth = useLayoutStore((state) => state.setWidth);
  const togglePanel = useLayoutStore((state) => state.toggle);
  const [search, setSearch] = useState("");
  const [searchMode, setSearchMode] = useState<"name" | "content">("name");
  const [searchResults, setSearchResults] = useState<FileSearchResult[] | null>(null);
  const [searchLoading, setSearchLoading] = useState(false);
  const searchTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  // Multi-file tabs, same module the /files page uses. Each tab owns its buffer, so
  // switching files in the dock no longer has to discard (or prompt about) edits.
  const [tabs, setTabs] = useState<TabsState>(() =>
    restoreTabs(
      restored.tabs ?? (initialPath ? [{ path: initialPath, draft: restored.draft }] : undefined),
      restored.activePath ?? initialPath ?? null,
    ),
  );
  // Mirrors the tab state for effects that must read the CURRENT tabs without
  // listing `tabs` as a dependency (that would re-run the reader on every keystroke).
  const tabsRef = useRef(tabs);
  tabsRef.current = tabs;
  // Derived from the tab strip. The preview machinery below is unchanged: it keeps
  // operating on "the active tab", exposed through the same three values it always used.
  const currentTab = activeTab(tabs);
  const selectedPath = tabs.activePath ?? undefined;
  const previewContent = currentTab?.original ?? "";
  const editedContent = currentTab?.dirty ? currentTab.content : null;
  const setSelectedPath = (path: string | undefined) => {
    if (!path) {
      // "Nothing selected" now means "close the active tab".
      setTabs((prev) => (prev.activePath ? closeTab(prev, prev.activePath) : prev));
      return;
    }
    setTabs((prev) => openTab(prev, path));
  };
  const setEditedContent = (content: string | null) => {
    const path = tabsRef.current.activePath;
    if (!path) return;
    if (content === null) {
      // Dropping the draft puts the buffer back to the on-disk text.
      setTabs((prev) => markTabSaved(prev, path, findTab(prev, path)?.original ?? ""));
      return;
    }
    setTabs((prev) => setTabContent(prev, path, content));
  };
  const [previewLoading, setPreviewLoading] = useState(false);
  const [previewError, setPreviewError] = useState("");
  const [treeCollapsed, setTreeCollapsed] = useState(false);
  const [treeWidth, setTreeWidth] = useState(() => Math.max(180, Math.round((layoutWidth ?? 320) * 0.28)));
  const [saving, setSaving] = useState(false);
  const [refreshKey, setRefreshKey] = useState(0);
  const [previewReloadKey, setPreviewReloadKey] = useState(0);
  // The new-entry dialog's request (null = closed) and the directory the tree last selected.
  // A folder selection has no file to preview, so it is tracked separately from
  // selectedPath; without it the top "+" button could only ever create beside the last file.
  const [newEntry, setNewEntry] = useState<NewEntryRequest | null>(null);
  const [selectedDir, setSelectedDir] = useState<string | null>(null);
  // A newly created folder has no content to open, so it is revealed (ancestors expanded)
  // rather than selected. Without this the tree resets on refresh and a folder created deep
  // in the tree would be invisible — the action would look like it failed.
  const [revealPath, setRevealPath] = useState<string | null>(null);
  // Sidebar surface: the file tree or the Git change list. Both dock and page
  // expose the same pair so the experience matches in either place.
  const [sidebarView, setSidebarView] = useState<"files" | "changes">(restored.sidebarView ?? "files");
  const [gitBase, setGitBase] = useState<GitDiffBase>(restored.gitBase ?? "head");
  useRememberFilesView(props.viewKey, {
    selectedPath,
    tabs: tabs.tabs.map((tab) => ({ path: tab.path, draft: tab.dirty ? tab.content : undefined, view: "source" as const })),
    activePath: tabs.activePath ?? undefined,
    sidebarView, gitBase,
  });
  const uploadRef = useRef<HTMLInputElement | null>(null);
  const resizeRef = useRef<{ startX: number; startWidth: number } | null>(null);

  const collapsed = !props.fillContainer && layoutCollapsed;
  const columnWidth = props.fillContainer ? "100%" : collapsed ? 40 : layoutWidth;
  const iconOnlyWidth = 40;

  const hasUnsavedChanges = editedContent !== null && editedContent !== previewContent;

  // Read-only Git state for this workspace root. `cwd` is "" in relay sessions,
  // which is exactly what /git/status wants there (the node resolves its own
  // workspace), so the relay boundary needs no special case.
  const gitStatus = useGitStatus({ token, root: cwd, relayNode, refreshKey });
  const changedPaths = useMemo(() => {
    const map = new Map<string, ReturnType<typeof classifyGitChange>>();
    for (const file of gitStatus.data?.files ?? []) {
      map.set(file.path, classifyGitChange(file));
    }
    return map;
  }, [gitStatus.data]);
  const selectedChangeKind = selectedPath ? changedPaths.get(selectedPath) : undefined;
  // A deleted file cannot be read; the diff is the only thing left to show.
  const selectedIsDeleted = selectedChangeKind === "deleted";

  // View mode is owned HERE, not by FilePreview: its toggle now lives in the toolbar row
  // next to the (narrowed) search box, so both the toolbar and the pane need it.
  // Markdown still opens rendered, everything else as source.
  const [viewMode, setViewMode] = useState<PreviewViewMode>("source");
  const isActiveMarkdown = isMarkdownPath(selectedPath);
  const isActiveSpreadsheet = getSpreadsheetKind(selectedPath) !== null;
  // Only renderable Office kinds advertise a Render mode: legacy .doc/.ppt has no
  // renderer, so a Render/Source toggle for them would offer a mode that only shows an
  // "unsupported" notice.
  const isActiveOffice = isRenderableOfficeKind(getOfficeKind(selectedPath));
  useEffect(() => {
    // Spreadsheets open as the rendered table, exactly as markdown opens rendered: the
    // table is what the file IS. "Source" stays one click away in the toolbar, so the
    // raw text view (and, for CSV/TSV, inline editing) that existed before this preview
    // is still reachable rather than removed.
    setViewMode(
      selectedIsDeleted ? "git" : isActiveMarkdown || isActiveSpreadsheet || isActiveOffice ? "render" : "source",
    );
  }, [selectedPath, selectedIsDeleted, isActiveMarkdown, isActiveSpreadsheet, isActiveOffice]);

  // Half-controlled selection: external focusPath (e.g. “open in Files” from a
  // Changes card) drives the internal selectedPath when it changes.
  useEffect(() => {
    if (props.focusPath && props.focusPath !== selectedPath) {
      setSelectedPath(props.focusPath);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [props.focusPath]);

  // Debounced backend search.
  useEffect(() => {
    if (searchTimerRef.current) clearTimeout(searchTimerRef.current);
    if (!search.trim()) {
      setSearchResults(null);
      return;
    }
    searchTimerRef.current = setTimeout(async () => {
      setSearchLoading(true);
      try {
        const res = await searchFiles(token || null, search, searchMode, cwd, relayNode);
        if (!cancelled) setSearchResults(res.items);
      } catch {
        if (!cancelled) setSearchResults([]);
      } finally {
        if (!cancelled) setSearchLoading(false);
      }
    }, 300);
    let cancelled = false;
    return () => { cancelled = true; if (searchTimerRef.current) { clearTimeout(searchTimerRef.current); searchTimerRef.current = null; } };
  }, [search, searchMode, token, cwd, relayNode]);

  useEffect(() => {
    if (!selectedPath) {
      setPreviewError("");
      setPreviewLoading(false);
      return;
    }
    // A file git reports as deleted no longer exists on disk, so reading it
    // would only produce a 404. Its diff is the content left to show.
    if (selectedIsDeleted) {
      setPreviewLoading(false);
      setPreviewError("");
      return;
    }
    // Each tab carries its own buffer: only fetch while the ACTIVE tab still has
    // nothing from disk, so switching back to an open file is instant and cannot
    // clobber an unsaved draft.
    const target = findTab(tabsRef.current, selectedPath);
    if (target?.loaded) {
      setPreviewLoading(false);
      setPreviewError("");
      return;
    }
    let cancelled = false;
    setPreviewLoading(true);
    setPreviewError("");
    readFile(token || null, selectedPath, cwd, relayNode)
      .then((result) => {
        if (cancelled) return;
        setTabs((prev) => applyDiskContent(prev, selectedPath, result.content));
      })
      .catch((error) => {
        if (cancelled) return;
        setPreviewError(error instanceof Error ? error.message : "Failed to read file");
      })
      .finally(() => {
        if (!cancelled) setPreviewLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [cwd, selectedPath, token, previewReloadKey, relayNode, selectedIsDeleted]);

  const attachSelected = () => {
    if (!selectedPath || !props.onAttachFile) return;
    const fileName = selectedPath.split("/").pop() || selectedPath;
    props.onAttachFile(new File([previewContent], fileName, { type: "text/plain" }));
  };

  const handleNewFolder = (targetDir: string) => {
    setNewEntry({ kind: "folder", parentDir: targetDir });
  };

  const handleNewFile = (targetDir: string) => {
    setNewEntry({ kind: "file", parentDir: targetDir });
  };

  /** Performs the create for the open dialog. A rejection propagates to the modal, which
   *  keeps itself open and shows the message — so a failure can never look like a success. */
  const createEntry = async (kind: NewEntryKind, path: string) => {
    if (kind === "folder") {
      await mkdirFile(token || null, path, cwd, relayNode);
      message.success(t("files.folderCreated"));
      return;
    }
    await writeFile(token || null, path, "", cwd, relayNode);
    message.success(t("files.fileCreated"));
  };

  const handleEntryCreated = (path: string, kind: NewEntryKind) => {
    setNewEntry(null);
    setRefreshKey((k) => k + 1);
    // A folder has no content to preview, so only a file becomes the selection; selecting a
    // folder would make the preview pane try to read it as text. Selecting the new file also
    // drives FileTree's focusPath, which expands its ancestor chain and highlights it.
    if (isCreatedFile(kind)) {
      setRevealPath(null);
      setSelectedPath(path);
    } else {
      setRevealPath(path);
      // The new folder is the most useful target for the next create.
      setSelectedDir(path);
    }
  };

  /** Where a toolbar-created entry goes: the folder the user selected, else the folder of the
   *  selected file, else the workspace root. */
  const newEntryTargetDir = (): string => {
    if (selectedDir) return selectedDir;
    return selectedPath ? parentDir(selectedPath) : ".";
  };

  const handleUploadTo = (targetDir: string) => {
    // Store target dir temporarily, then trigger the hidden file input.
    (window as any).__godex_upload_dir = targetDir;
    uploadRef.current?.click();
  };

  const handleUpload = () => {
    uploadRef.current?.click();
  };

  const handleFileSelected = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (!file) return;
    const storedDir = (window as any).__godex_upload_dir as string | undefined;
    delete (window as any).__godex_upload_dir;
    try {
      const dir = storedDir ?? (selectedPath && !selectedPath.endsWith("/") ? parentDir(selectedPath) : (selectedPath || "."));
      const form = new FormData();
      form.append("file", file);
      // Prefix comes from the shared helper: local needs /api (only /api/* reaches
      // the API mux), relay needs the center-proxy prefix. A hand-written
      // "/files/upload" would be served index.html by the SPA fallback.
      const url = `${apiUrl({ path: "/files/upload", relayNode })}?token=${encodeURIComponent(token || "")}&path=${encodeURIComponent(dir)}&root=${encodeURIComponent(cwd)}`;
      const resp = await fetch(url, { method: "POST", body: form });
      if (!resp.ok) throw new Error(await resp.text());
      setRefreshKey((k) => k + 1);
      message.success(t("files.uploaded") || "File uploaded");
    } catch (e: any) {
      message.error(e?.message || "Upload failed");
    }
    // Reset input so same file can be re-uploaded.
    e.target.value = "";
  };

  const handleSave = async () => {
    if (!selectedPath || editedContent === null) return;
    setSaving(true);
    try {
      await writeFile(token || null, selectedPath, editedContent, cwd, relayNode);
      setTabs((prev) => markTabSaved(prev, selectedPath, editedContent));
      message.success(t("files.saved") || "Saved");
      // The file's Git state just changed on disk, so the change list and any
      // open diff would otherwise keep showing the pre-save tree.
      setRefreshKey((k) => k + 1);
    } catch (e: any) {
      message.error(e?.message || "Failed to save");
    } finally {
      setSaving(false);
    }
  };

  /** Closing a DIRTY tab is where edits are actually lost, so that is what confirms.
   *  Switching tabs never prompts: each tab keeps its own buffer. */
  const handleCloseTab = (path: string) => {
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
  };

  const handleCloseAllTabs = () => {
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
  };

  const handleDelete = async (path: string) => {
    Modal.confirm({
      title: t("files.confirmDelete") || "Delete file?",
      content: path,
      okText: t("files.delete") || "Delete",
      okType: "danger",
      cancelText: t("files.cancel") || "Cancel",
      onOk: async () => {
        try {
          await deleteFile(token || null, path, cwd, relayNode);
          // Close the tab: a deleted file's buffer cannot be saved anywhere.
          setTabs((prev) => closeTab(prev, path));
          setRefreshKey((k) => k + 1);
        } catch (e: any) {
          message.error(e?.message || "Delete failed");
        }
      },
    });
  };

  const handleRename = async (path: string) => {
    const newName = window.prompt(t("files.renamePrompt") || "New name:", path.split("/").pop());
    if (!newName || newName === path.split("/").pop()) return;
    const to = parentDir(path) + "/" + newName;
    try {
      await renameFile(token || null, path, to, cwd, relayNode);
      if (selectedPath === path) setSelectedPath(to);
      setRefreshKey((k) => k + 1);
    } catch (e: any) {
      message.error(e?.message || "Rename failed");
    }
  };

  // Refresh control: reload the file tree and, when there are no unsaved
  // edits, re-read the currently selected file from disk. Unsaved edits are
  // never discarded by a refresh.
  const handleRefresh = () => {
    setRefreshKey((k) => k + 1);
    if (!hasUnsavedChanges) setPreviewReloadKey((k) => k + 1);
  };

  // The 40px collapsed strip shows the bare expand affordance.
  if (collapsed) {
    return (
      <div
        data-testid="files-panel-dock-collapsed"
        data-collapsed="true"
        style={{
          width: columnWidth,
          display: "flex",
          flexDirection: "column",
          alignItems: "center",
          paddingTop: 12,
          gap: 8,
        }}
      >
        <Button
          type="text"
          size="small"
          aria-label={t("files.expand") || "Expand files"}
          title={t("files.expand") || "Expand files"}
          onClick={() => {
            setWidth("files", Math.max(320, layoutWidth));
            togglePanel("files");
          }}
        >
          <FolderOpenOutlined />
        </Button>
      </div>
    );
  }

  return (
    <div
      data-testid="files-panel-dock"
      data-collapsed="false"
      style={{
        width: columnWidth,
        display: "flex",
        flexDirection: "column",
        height: "100%",
        background: "var(--panel)",
        borderRight: props.fillContainer ? 0 : "1px solid var(--border)",
      }}
    >
      <div
        style={{
          padding: "4px 8px",
          borderBottom: "1px solid var(--border)",
          display: "flex",
          alignItems: "center",
          gap: 4,
          flexWrap: "wrap",
        }}
      >
        <Dropdown
          trigger={["click"]}
          menu={{
            items: [
              {
                key: "new-file",
                label: t("files.newFile"),
                icon: <FileAddOutlined />,
                onClick: () => handleNewFile(newEntryTargetDir()),
              },
              {
                key: "new-folder",
                label: t("files.newFolder"),
                icon: <FolderAddOutlined />,
                onClick: () => handleNewFolder(newEntryTargetDir()),
              },
            ],
          }}
        >
          <Button size="small" type="text" icon={<PlusOutlined />} aria-label={t("files.new")} title={t("files.new")} data-testid="files-panel-new" />
        </Dropdown>
        <Button size="small" type="text" icon={<UploadOutlined />} aria-label={t("files.upload") || "Upload"} title={t("files.upload") || "Upload"} onClick={handleUpload} />
        <input ref={uploadRef} type="file" style={{ display: "none" }} onChange={handleFileSelected} />
        <Button size="small" type="text" icon={treeCollapsed ? <MenuUnfoldOutlined /> : <MenuFoldOutlined />}
          aria-label={treeCollapsed ? "Expand file tree" : "Collapse file tree"}
          title={treeCollapsed ? "Expand file tree" : "Collapse file tree"}
          onClick={() => setTreeCollapsed((v) => !v)}
          data-testid={treeCollapsed ? "files-panel-tree-expand" : "files-panel-tree-collapse"}
        />
        {/* Search is deliberately narrow: it shares this row with the preview actions
            (render / source / attach), which are used far more often than search in a
            dock panel. A wide search box used to push them onto a second line. */}
        <Space.Compact style={{ flex: "0 1 auto", minWidth: 0, maxWidth: 200 }}>
          <Select
            size="small"
            value={searchMode}
            onChange={(v) => setSearchMode(v)}
            options={[
              { value: "name", label: "Name" },
              { value: "content", label: "Content" },
            ]}
            style={{ width: 84 }}
          />
          <Input
            allowClear
            size="small"
            placeholder={t("files.searchPlaceholder") || "Search files"}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            style={{ minWidth: 80 }}
            data-testid="files-panel-search"
          />
        </Space.Compact>
        {/* Preview actions live here rather than in the preview header: that header only
            has room for the path, so the toggles wrapped and cost a whole line. */}
        {selectedPath ? (
          <>
            {isActiveMarkdown || isActiveSpreadsheet || isActiveOffice || viewMode === "git" || viewMode === "diff" ? (
              <Segmented
                size="small"
                value={viewMode}
                onChange={(value) => setViewMode(value as PreviewViewMode)}
                options={[
                  ...(isActiveMarkdown || isActiveSpreadsheet || isActiveOffice
                    ? [
                        { value: "source", label: t("files.viewSource") || "Source" },
                        { value: "render", label: t("files.viewRender") || "Render" },
                      ]
                    : []),
                  ...(selectedChangeKind
                    ? [{ value: "git", label: t("files.viewGitDiff") || "Git diff" }]
                    : []),
                  ...(hasUnsavedChanges
                    ? [{ value: "diff", label: t("files.unsavedDiff") || "Unsaved" }]
                    : []),
                ]}
                data-testid="files-panel-preview-mode"
              />
            ) : null}
            {props.onAttachFile ? (
              <Button
                size="small"
                icon={<UploadOutlined />}
                disabled={previewLoading || !!previewError}
                onClick={attachSelected}
                title={t("files.attachToChat") || "Attach"}
                aria-label={t("files.attachToChat") || "Attach"}
                data-testid="files-panel-attach-selected"
              />
            ) : null}
          </>
        ) : null}
        <Button
          size="small"
          type="text"
          icon={<ReloadOutlined />}
          aria-label={t("files.refresh") || "Refresh"}
          title={t("files.refresh") || "Refresh"}
          onClick={handleRefresh}
          data-testid="files-panel-refresh"
        />
      </div>
      {/* Open file tabs, same strip component the /files page uses. "Close all" is in
          the tab context menu: a permanent button here would eat the width the file
          names need in a narrow dock. */}
      <FileTabStrip
        state={tabs}
        stripTestId="files-panel-tabs"
        tabTestIdPrefix="files-dock-tab"
        onSelect={(path) => setTabs((prev) => openTab(prev, path))}
        onClose={handleCloseTab}
        onCloseAll={handleCloseAllTabs}
        labels={{
          close: t("files.closeTab") || "Close",
          closeAll: t("files.closeAllTabs") || "Close all",
        }}
      />
      <div style={{ flex: 1, minHeight: 0, minWidth: 0 }}>
        {treeCollapsed ? (
          /* No collapsed rail. It reserved a full-height 40px column that held ONE button
             at the top, so every line of code started 40px to the right of an empty
             strip (reported as "a blank column left of the line numbers"). The toolbar
             above already toggles the tree — when collapsed its button switches to
             `files-panel-tree-expand` — so the rail duplicated an existing control and
             only cost width. */
          <FilePreview
            selectedPath={selectedPath}
            previewContent={previewContent}
            editedContent={editedContent}
            previewLoading={previewLoading}
            previewError={previewError}
            onAttachFile={props.onAttachFile ? attachSelected : undefined}
            hasUnsavedChanges={hasUnsavedChanges}
            onSave={handleSave}
            saving={saving}
            onContentChange={setEditedContent}
            token={token}
            cwd={cwd}
            relayNode={relayNode}
            gitBase={gitBase}
            onGitBaseChange={setGitBase}
            viewMode={viewMode}
            refreshKey={refreshKey}
            t={t}
          />
        ) : (
          <div
            data-testid="files-panel-workbench"
            style={{
              display: "flex",
              height: "100%",
              minHeight: 0,
              minWidth: 0,
            }}
          >
            <div
              data-testid="files-panel-tree"
              style={{ height: "100%", width: treeWidth, minWidth: 80, borderRight: "1px solid var(--border)", flexShrink: 0, display: "flex", flexDirection: "column", minHeight: 0 }}
            >
              {/* Files ↔ Changes, same pair as FilesPage so the two surfaces match. */}
              <Segmented
                size="small"
                block
                value={sidebarView}
                onChange={(value) => setSidebarView(value as "files" | "changes")}
                options={[
                  { value: "files", label: t("files.fileTree") || "Files" },
                  { value: "changes", label: `${t("files.gitChanges") || "Changes"}${changedPaths.size ? ` (${changedPaths.size})` : ""}` },
                ]}
                data-testid="files-panel-sidebar-mode"
                style={{ margin: 4 }}
              />
              <div style={{ flex: 1, minHeight: 0, overflow: "auto" }}>
                {sidebarView === "changes" ? (
                  <FilesGitChanges
                    token={token}
                    cwd={cwd}
                    relayNode={relayNode}
                    refreshKey={refreshKey}
                    selectedPath={selectedPath}
                    onSelectPath={async (path) => {
                      // Tabs keep every buffer, so switching cannot lose edits — no prompt.
                      // The confirm moved to closing a DIRTY tab, which is where edits are
                      // actually lost (handleCloseTab).
                      setSelectedPath(path);
                      props.onSelect?.(path);
                    }}
                    onRefresh={handleRefresh}
                    t={t}
                  />
                ) : (
                  <FileTree
                    workspaceRoot={cwd}
                    relayNode={relayNode}
                    selectedPath={selectedPath ?? null}
                    searchQuery={search}
                    searchResults={searchResults}
                    searchLoading={searchLoading}
                    refreshKey={refreshKey}
                    focusPath={selectedPath ?? null}
                    revealPath={revealPath}
                    onSelectFile={(path) => {
                      // Tabs keep every buffer: opening another file parks the edit in its
                      // own tab, so this must not prompt (and must not clear the buffer).
                      setSelectedPath(path);
                      props.onSelect?.(path);
                      // Clear search when selecting from results.
                      if (searchResults) { setSearch(""); setSearchResults(null); }
                    }}
                    onUnsavedPrompt={async () => "discard" as const}
                    onSelectDir={setSelectedDir}
                    onNewFile={handleNewFile}
                    onNewFolder={handleNewFolder}
                    onUploadTo={handleUploadTo}
                    onDelete={handleDelete}
                    onRename={handleRename}
                  />
                )}
              </div>
            </div>
            {/* Resize handle */}
            <div
              data-testid="files-panel-tree-resize"
              onMouseDown={(e) => {
                e.preventDefault();
                resizeRef.current = { startX: e.clientX, startWidth: treeWidth };
                const onMove = (ev: MouseEvent) => {
                  if (!resizeRef.current) return;
                  const delta = ev.clientX - resizeRef.current.startX;
                  setTreeWidth(Math.max(80, resizeRef.current.startWidth + delta));
                };
                const onUp = () => {
                  resizeRef.current = null;
                  window.removeEventListener("mousemove", onMove);
                  window.removeEventListener("mouseup", onUp);
                  document.body.style.cursor = "";
                  document.body.style.userSelect = "";
                };
                document.body.style.cursor = "col-resize";
                document.body.style.userSelect = "none";
                window.addEventListener("mousemove", onMove);
                window.addEventListener("mouseup", onUp);
              }}
              style={{
                width: 4,
                cursor: "col-resize",
                flexShrink: 0,
                background: "transparent",
                transition: "background 0.15s",
              }}
              onMouseEnter={(e) => { (e.target as HTMLElement).style.background = "var(--godex-accent)"; }}
              onMouseLeave={(e) => { (e.target as HTMLElement).style.background = "transparent"; }}
            />
            <div style={{ flex: "1 1 auto", minWidth: 0 }}>
            <FilePreview
              selectedPath={selectedPath}
              previewContent={previewContent}
              editedContent={editedContent}
              previewLoading={previewLoading}
              previewError={previewError}
              onAttachFile={props.onAttachFile ? attachSelected : undefined}
              hasUnsavedChanges={hasUnsavedChanges}
              onSave={handleSave}
              saving={saving}
              onContentChange={setEditedContent}
              token={token}
              cwd={cwd}
              relayNode={relayNode}
              gitBase={gitBase}
              onGitBaseChange={setGitBase}
              viewMode={viewMode}
              refreshKey={refreshKey}
              t={t}
            />
            </div>
          </div>
        )}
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

function parentDir(path: string): string {
  const idx = path.lastIndexOf("/");
  return idx === -1 ? "." : path.substring(0, idx);
}

function FilePreview(props: {
  selectedPath?: string;
  previewContent: string;
  editedContent?: string | null;
  previewLoading: boolean;
  previewError: string;
  onAttachFile?: () => void;
  hasUnsavedChanges?: boolean;
  onSave?: () => void;
  saving?: boolean;
  onContentChange?: (content: string) => void;
  token?: string | null;
  cwd?: string;
  relayNode?: string;
  gitBase: GitDiffBase;
  onGitBaseChange: (base: GitDiffBase) => void;
  refreshKey: number;
  t: (key: string, vars?: Record<string, string | number>) => string;
  /** View mode is owned by the panel, not this component: its toggle now lives in the
   *  toolbar row next to the search box, so the pane only reads it. */
  viewMode: PreviewViewMode;
}) {
  const isMarkdown = isMarkdownPath(props.selectedPath);
  const viewMode = props.viewMode;
  // Rewrite relative image srcs to the preview static route so workspace
  // images render with auth (img tags cannot attach an Authorization header,
  // so the token is passed as a query param). Relay sessions route through
  // the center proxy to the remote node.
  //
  // No token required: a deployment without a web token serves the preview
  // route as operator (fail-open), so skipping the resolver there used to break
  // every relative image for no security gain. The token is simply left out.
  const resolveImageUrl = useMemo(() => {
    if (!props.selectedPath) return undefined;
    return createPreviewImageResolver({
      baseDir: parentDir(props.selectedPath),
      // Unchanged from the original hand-written resolver: this surface always sent
      // a root (`props.cwd || "."`), and `root=.` (process cwd) is not the same as
      // omitting the parameter (server's configured workspace).
      root: props.cwd || ".",
      token: props.token,
      relayNode: props.relayNode,
    });
  }, [props.token, props.selectedPath, props.cwd, props.relayNode]);
  const diffText =
    props.editedContent != null && props.editedContent !== props.previewContent
      ? computeLineDiff(props.previewContent, props.editedContent)
      : "";

  // Non-text previews (image/video/audio/pdf) are served by the preview
  // static route with the token forwarded as a query param (same auth model
  // as the markdown image resolver above).
  const binaryKind = getBinaryPreviewKind(props.selectedPath);
  const binaryUrl = useMemo(() => {
    if (!binaryKind || !props.selectedPath) return "";
    return buildPreviewStaticUrl(props.selectedPath, props.cwd ?? ".", props.token, props.relayNode);
  }, [binaryKind, props.selectedPath, props.cwd, props.token, props.relayNode]);
  const [binaryFailed, setBinaryFailed] = useState(false);
  useEffect(() => {
    setBinaryFailed(false);
  }, [binaryUrl]);

  // Spreadsheet previews (CSV / TSV / XLSX) read the RAW bytes through the same static
  // route as images and PDFs, not through `readFile`: readFile is a TEXT read, so an
  // xlsx would arrive as a mangled string and a large CSV would hit the text editor's
  // 500 KiB read-only threshold. The URL shape is shared with the binary preview above
  // so the `/api` prefix (or the relay proxy prefix) cannot go missing on one surface.
  const spreadsheetKind = getSpreadsheetKind(props.selectedPath);
  const spreadsheetUrl = useMemo(() => {
    if (!spreadsheetKind || !props.selectedPath) return "";
    return buildPreviewStaticUrl(props.selectedPath, props.cwd ?? ".", props.token, props.relayNode);
  }, [spreadsheetKind, props.selectedPath, props.cwd, props.token, props.relayNode]);

  // Office previews (DOCX / PPTX) follow the same raw-bytes rule and the same URL builder
  // as the spreadsheets above: `readFile` decodes, and a zip container cannot survive
  // decoding. `officeKind` stays eager (a pure extension switch) so the branch can be
  // chosen without loading a renderer.
  const officeKind = getOfficeKind(props.selectedPath);
  const officeUrl = useMemo(() => {
    if (!officeKind || !props.selectedPath) return "";
    return buildPreviewStaticUrl(props.selectedPath, props.cwd ?? ".", props.token, props.relayNode);
  }, [officeKind, props.selectedPath, props.cwd, props.token, props.relayNode]);

  return (
    <div data-testid="files-panel-preview-pane" style={{ display: "flex", height: "100%", minWidth: 0, minHeight: 0, flexDirection: "column" }}>
      <div
        style={{
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          gap: 8,
          borderBottom: "1px solid var(--border)",
          padding: "4px 8px",
        }}
      >
        <Typography.Text data-testid="files-panel-preview-path" type="secondary" ellipsis>
          {props.selectedPath ?? (props.t("files.noFileSelected") || "Select a file")}
        </Typography.Text>
        {props.hasUnsavedChanges ? (
          <Button
            size="small" type="primary"
            icon={<SaveOutlined />}
            loading={props.saving}
            onClick={props.onSave}
            data-testid="files-panel-save"
          >
            {props.t("files.save") || "Save"}
          </Button>
        ) : null}
      </div>
      <div data-testid="files-panel-preview" style={{ flex: 1, minHeight: 0, overflow: "auto" }}>
        {viewMode === "git" ? (
          // The real Git diff: fetched from /git/diff, baseline stated in the pane.
          <GitDiffPane
            token={props.token ?? null}
            path={props.selectedPath ?? ""}
            cwd={props.cwd ?? "."}
            relayNode={props.relayNode}
            base={props.gitBase}
            onBaseChange={props.onGitBaseChange}
            refreshKey={props.refreshKey}
            t={props.t}
          />
        ) : props.previewLoading ? (
          <div style={{ display: "grid", height: "100%", placeItems: "center" }}>
            <Spin size="small" />
          </div>
        ) : props.previewError ? (
          <Alert type="error" showIcon message={props.previewError} />
        ) : viewMode === "diff" ? (
          // Unsaved-edits comparison against the on-disk file. Labelled so it is
          // never mistaken for repository history.
          <div data-testid="files-panel-unsaved-diff">
            <div className="diff-view-baseline">
              {props.t("files.unsavedDiffBaseline") || "Unsaved edits vs file on disk (not a Git diff)"}
            </div>
            <DiffView diff={diffText} />
          </div>
        ) : isMarkdown && viewMode === "render" ? (
          <div className="files-markdown-render">
            <MarkdownContent content={props.previewContent} forceMarkdown resolveImageUrl={resolveImageUrl} />
          </div>
        ) : binaryKind && binaryUrl ? (
          <BinaryPreview
            kind={binaryKind}
            url={binaryUrl}
            fileName={props.selectedPath?.split("/").pop() ?? ""}
            failed={binaryFailed}
            onFailed={() => setBinaryFailed(true)}
            t={props.t}
          />
        ) : spreadsheetKind && viewMode === "render" ? (
          // CSV / TSV / XLSX become a real table instead of the source view. The branch
          // sits after the Git/diff/markdown/binary cases and before the code editor, so
          // every existing preview keeps its precedence: a markdown file containing
          // comma-separated text still renders as markdown.
          <Suspense fallback={<div style={{ display: "grid", height: "100%", placeItems: "center" }}><Spin size="small" /></div>}>
            <LazySpreadsheetPreview
              path={props.selectedPath ?? ""}
              url={spreadsheetUrl}
              t={props.t}
              reloadKey={props.refreshKey}
            />
          </Suspense>
        ) : officeKind && viewMode === "render" ? (
          // DOCX / PPTX as a real rendered document. Placed AFTER the spreadsheet branch so
          // the two extension lists stay siblings rather than one shadowing the other
          // (they are disjoint by construction, but the order is what makes that visible).
          // Legacy .doc/.ppt reach this branch too and render an "unsupported" message
          // rather than falling through to the code editor, where their bytes are mojibake.
          <Suspense fallback={<div style={{ display: "grid", height: "100%", placeItems: "center" }}><Spin size="small" /></div>}>
            <LazyOfficePreview
              path={props.selectedPath ?? ""}
              url={officeUrl}
              t={props.t}
              reloadKey={props.refreshKey}
            />
          </Suspense>
        ) : (
          <CodeEditor
            content={props.editedContent ?? props.previewContent}
            filePath={props.selectedPath ?? "(no file)"}
            readOnly={false}
            onChange={props.onContentChange}
            root={props.cwd}
            token={props.token ?? null}
            relayNode={props.relayNode}
          />
        )}
      </div>
    </div>
  );
}

function isMarkdownPath(path?: string): boolean {
  if (!path) return false;
  const ext = path.split(".").pop()?.toLowerCase() ?? "";
  return ext === "md" || ext === "mdx" || ext === "markdown";
}

// File extensions that map to a browser-native preview element. Text-like
// formats are intentionally absent: they keep using the CodeEditor path.
const BINARY_PREVIEW_EXTENSIONS: Record<string, BinaryPreviewKind> = {
  png: "image",
  jpg: "image",
  jpeg: "image",
  gif: "image",
  webp: "image",
  svg: "image",
  bmp: "image",
  ico: "image",
  avif: "image",
  mp4: "video",
  webm: "video",
  mov: "video",
  m4v: "video",
  mp3: "audio",
  wav: "audio",
  m4a: "audio",
  aac: "audio",
  flac: "audio",
  opus: "audio",
  pdf: "pdf",
};

function getBinaryPreviewKind(path?: string): BinaryPreviewKind | null {
  if (!path) return null;
  const ext = path.split(".").pop()?.toLowerCase() ?? "";
  return BINARY_PREVIEW_EXTENSIONS[ext] ?? null;
}

/** Build a token-authenticated URL for the preview static route.
 *  The prefix shape (local `/api` vs center-proxy) lives in lib/previewUrl. */
export function buildPreviewStaticUrl(path: string, cwd: string, token?: string | null, relayNode?: string): string {
  return previewStaticUrl({ path, root: cwd && cwd !== "." ? cwd : null, token, relayNode });
}
