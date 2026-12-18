import { useCallback, useEffect, useRef, useState } from "react";
import { Tree, Spin, Tooltip, message, Menu } from "antd";
import type { MenuProps } from "antd";
import { FolderOutlined, FolderOpenOutlined, FileOutlined, CopyOutlined, EditOutlined, DeleteOutlined, UploadOutlined, DownloadOutlined } from "@ant-design/icons";
import type { DataNode } from "antd/es/tree";
import { useSettingsStore } from "../../store/settings";
import { listFiles, statFile, type FileEntry, type FileSearchResult, type FileStat } from "../../lib/api";
import { writeClipboardText } from "../../lib/clipboard";
import { useI18n } from "../../i18n";
import type { Locale } from "../../store/locale";
import { fileIcon } from "./fileIcon";
import { DownloadError, downloadFailureMessageKey, downloadLeafName, downloadWorkspaceFile } from "./fileDownload";
import { formatBytes } from "../../lib/byteSize";
import {
  FileTooltipBody,
  fileStatCacheFor,
  handleTooltipOpenChange,
  type FileStatCache,
  type FileTooltipLabels,
} from "./fileStatTooltip";
import "./fileTree.css";

interface FileTreeProps {
  workspaceRoot: string;
  /** Session-scoped relay target (exec_mode=relay:<node>); file ops go through
   * the center proxy to that node. Empty = local center. */
  relayNode?: string;
  selectedPath: string | null;
  onSelectFile: (path: string) => void;
  onUnsavedPrompt: (path: string) => Promise<"save" | "discard" | "cancel">;
  onNewFile: (targetDir: string) => void;
  onNewFolder: (targetDir: string) => void;
  /** Reports a directory selection (or null when a file is picked) so a toolbar action can
   *  target the folder the user is looking at instead of the folder of the last file. */
  onSelectDir?: (dir: string | null) => void;
  onUploadTo?: (targetDir: string) => void;
  onDelete: (path: string) => void;
  onRename: (path: string) => void;
  refreshKey: number;
  searchQuery: string;
  searchResults?: FileSearchResult[] | null;
  searchLoading?: boolean;
  /** When set, the tree auto-expands the ancestor chain and highlights the file. */
  focusPath?: string | null;
  /** Like focusPath, but for an entry that must only be REVEALED (its ancestors expanded)
   *  without being selected — a newly created folder has no content to open. */
  revealPath?: string | null;
}

/** Tree node with the two extra fields the hover tooltip needs. `name` is kept
 *  separately from `title` because `title` is now a React element: rc-tree copies a
 *  STRING title onto the row's native `title` attribute, which would show a second,
 *  name-only browser tooltip next to ours. */
type FileTreeNode = DataNode & { name?: string; path?: string };

interface TreeTitleContext {
  cache: FileStatCache;
  locale: Locale;
  labels: FileTooltipLabels;
  workspaceRoot: string;
}

function buildTreeNodes(entries: FileEntry[], parentPath: string, ctx: TreeTitleContext): FileTreeNode[] {
  const dirs: FileEntry[] = [];
  const files: FileEntry[] = [];
  for (const e of entries) {
    if (e.isDir) dirs.push(e);
    else files.push(e);
  }
  const nodes: FileTreeNode[] = [];
  for (const d of dirs) {
    const fullPath = parentPath === "." ? d.name : `${parentPath}/${d.name}`;
    nodes.push({
      title: <FileTreeTitle key={fullPath} name={d.name} path={fullPath} isDir ctx={ctx} />,
      name: d.name,
      path: fullPath,
      key: fullPath,
      icon: ({ expanded }) =>
        expanded ? (
          <FolderOpenOutlined className="files-tree-icon files-tree-icon--dir" />
        ) : (
          <FolderOutlined className="files-tree-icon files-tree-icon--dir" />
        ),
      isLeaf: false,
    });
  }
  for (const f of files) {
    const fullPath = parentPath === "." ? f.name : `${parentPath}/${f.name}`;
    const { Icon, className } = fileIcon(f.name);
    nodes.push({
      title: <FileTreeTitle key={fullPath} name={f.name} path={fullPath} isDir={false} ctx={ctx} />,
      name: f.name,
      path: fullPath,
      key: fullPath,
      icon: <Icon className={className} />,
      isLeaf: true,
    });
  }
  return nodes;
}

export default function FileTree({
  workspaceRoot,
  relayNode,
  selectedPath,
  onSelectFile,
  onUnsavedPrompt,
  onNewFile,
  onNewFolder,
  onSelectDir,
  onUploadTo,
  onDelete,
  onRename,
  refreshKey,
  searchQuery,
  searchResults,
  searchLoading,
  focusPath,
  revealPath,
}: FileTreeProps) {
  const token = useSettingsStore((s) => s.token);
  const { t, locale } = useI18n();
  // The hover tooltip's metadata is fetched lazily, one path at a time, and cached
  // per (token, workspace, relay node) so hovering the same row twice is free while
  // a workspace or node switch cannot serve another workspace's numbers.
  const statCache = fileStatCacheFor(
    `${token ?? ""}\u0000${workspaceRoot}\u0000${relayNode ?? ""}`,
    (path) => statFile(token, path, workspaceRoot, relayNode),
  );
  const titleContext: TreeTitleContext = {
    cache: statCache,
    locale,
    labels: { size: t("files.tooltipSize"), modified: t("files.tooltipModified") },
    workspaceRoot,
  };
  const titleContextRef = useRef(titleContext);
  titleContextRef.current = titleContext;
  const [treeData, setTreeData] = useState<DataNode[]>([]);
  const [loading, setLoading] = useState(false);
  const [loadedDirs, setLoadedDirs] = useState<Set<string>>(new Set());
  const [expandedKeys, setExpandedKeys] = useState<React.Key[]>([]);
  // `treeData` is mirrored in a ref because a load has to merge into the tree it
  // actually has RIGHT NOW, not the one captured when the request started.
  const treeDataRef = useRef<DataNode[]>([]);
  const commitTree = useCallback((next: DataNode[]) => {
    treeDataRef.current = next;
    setTreeData(next);
  }, []);
  // Mirrors expandedKeys for the reset effect below. That effect must know which
  // folders were open WITHOUT listing expandedKeys as a dependency: a dependency would
  // re-run the reset on every single expand and reload the whole tree.
  const expandedKeysRef = useRef<React.Key[]>([]);
  const applyExpandedKeys = useCallback((next: React.Key[]) => {
    expandedKeysRef.current = next;
    setExpandedKeys(next);
  }, []);
  // The workspace the tree was last loaded for, so a REFRESH can keep the user's open
  // folders while a workspace SWITCH starts clean.
  const loadedWorkspaceRef = useRef<string | null>(null);
  const [contextMenu, setContextMenu] = useState<{ open: boolean; x: number; y: number; path: string; title: string; isLeaf: boolean }>({ open: false, x: 0, y: 0, path: "", title: "", isLeaf: true });

  // Staleness + concurrency guards for lazy dir loads:
  // - loadEpochRef bumps whenever the tree is reset (refreshKey / workspace
  //   change). A response captured under an older epoch is dropped, so a stale
  //   response can never mark a dir "loaded" without children in the new tree
  //   (that race left folders expandable but permanently empty after refresh).
  // - inFlightDirsRef dedupes concurrent loads of the same dir.
  // - pendingLoadsRef keeps the spinner on until the last in-flight load settles.
  const loadEpochRef = useRef(0);
  const inFlightDirsRef = useRef<Set<string>>(new Set());
  const pendingLoadsRef = useRef(0);

  const loadDir = useCallback(
    async (dir: string) => {
      const inflight = inFlightDirsRef.current;
      if (inflight.has(dir)) return;
      inflight.add(dir);
      const epoch = loadEpochRef.current;
      pendingLoadsRef.current += 1;
      setLoading(true);
      try {
        const res = await listFiles(token, dir, workspaceRoot, relayNode);
        if (epoch !== loadEpochRef.current) return; // tree was reset since this load started
        const nodes = buildTreeNodes(res.items, dir, titleContextRef.current);
        const prev = treeDataRef.current;
        // A child's nodes only exist INSIDE their parent's node, so a response that
        // lands before its parent is in the tree has nowhere to be merged.
        // Dropping it is safe only if the dir stays UNLOADED: marking it loaded would
        // leave the folder expanded-but-permanently-empty, which is exactly the
        // "created entries never show up and refreshing does not help" bug.
        if (dir !== "." && !findNode(prev, dir)) return;
        commitTree(dir === "." ? nodes : updateTreeNodes(prev, dir, nodes));
        setLoadedDirs((prevLoaded) => new Set(prevLoaded).add(dir));
      } catch {
        if (epoch === loadEpochRef.current) message.error(t("files.loadDirFailed"));
      } finally {
        inflight.delete(dir);
        pendingLoadsRef.current -= 1;
        if (pendingLoadsRef.current <= 0) {
          pendingLoadsRef.current = 0;
          setLoading(false);
        }
      }
    },
    [token, workspaceRoot, relayNode, t, commitTree],
  );

  useEffect(() => {
    const workspaceChanged = loadedWorkspaceRef.current !== workspaceRoot;
    loadedWorkspaceRef.current = workspaceRoot;
    // Invalidate every in-flight load from the previous generation, then start fresh.
    loadEpochRef.current += 1;
    inFlightDirsRef.current = new Set();
    const epoch = loadEpochRef.current;
    setLoadedDirs(new Set());
    commitTree([]);
    // A refresh keeps the folders the user already had open; switching workspace
    // starts clean. Clearing expansion on every refresh was why "expanded state is not
    // kept" and why created entries appeared to vanish.
    const keep = workspaceChanged ? [] : expandedKeysRef.current.map(String);
    applyExpandedKeys(keep);
    void (async () => {
      // Root FIRST, then the open folders shallowest-first. Their nodes are merged into
      // their parent node, so this ordering guarantees the parent is already in the
      // tree when a child response arrives (the old code fired them all at once and
      // could drop the child, leaving the folder empty).
      await loadDir(".");
      if (epoch !== loadEpochRef.current) return;
      for (const dir of [...keep].sort((a, b) => a.split("/").length - b.split("/").length)) {
        if (epoch !== loadEpochRef.current) return;
        await loadDir(dir);
      }
    })();
  }, [workspaceRoot, refreshKey, loadDir, commitTree, applyExpandedKeys]);

  // Auto-expand the ancestor chain when the parent asks us to focus a file, or to reveal a
  // newly created entry that has no content to open (a folder).
  useEffect(() => {
    const target = focusPath ?? revealPath;
    // Restored selections may live in a nested folder. Wait for the root before
    // loading ancestors, otherwise a fast child response is lost in an empty tree.
    if (!target || !loadedDirs.has(".")) return;
    const ancestors = ancestorDirs(target);
    if (ancestors.length === 0) return;
    let cancelled = false;
    (async () => {
      // Ensure each ancestor dir is loaded (lazy tree), then expand them.
      for (const dir of ancestors) {
        if (cancelled) return;
        if (!loadedDirs.has(dir)) {
          await loadDir(dir);
        }
      }
      if (cancelled) return;
      applyExpandedKeys([...new Set([...expandedKeysRef.current, ...ancestors])]);
    })();
    return () => {
      cancelled = true;
    };
  }, [focusPath, revealPath, loadedDirs, loadDir, applyExpandedKeys]);

  const onLoadData = async (node: DataNode) => {
    const key = node.key as string;
    if (loadedDirs.has(key)) return;
    await loadDir(key);
  };

  // One switch path for every entry point (tree node and search result), so a
  // file picked from the search list cannot skip the unsaved-edits prompt.
  const selectFileWithPrompt = async (path: string) => {
    if (selectedPath && selectedPath !== path) {
      const action = await onUnsavedPrompt(path);
      if (action === "cancel") return;
    }
    onSelectFile(path);
  };

  const handleSelect = async (keys: React.Key[]) => {
    if (keys.length === 0) return;
    const path = keys[0] as string;
    const node = findNode(treeData, path);
    if (node?.isLeaf) {
      onSelectDir?.(null);
      await selectFileWithPrompt(path);
    } else {
      // A folder is not a file: report it as the creation target but leave the open file
      // (and its unsaved buffer) alone — selecting a folder must not close the preview.
      onSelectDir?.(path);
    }
  };

  const handleRightClick = (info: any) => {
    setContextMenu({
      open: true,
      x: info.event.clientX,
      y: info.event.clientY,
      path: info.node.key as string,
      title: (info.node as FileTreeNode).name ?? String(info.node.key),
      isLeaf: info.node.isLeaf as boolean,
    });
  };

  const closeContextMenu = () => setContextMenu((prev) => ({ ...prev, open: false }));

  const targetDir = contextMenu.isLeaf ? (contextMenu.path.substring(0, contextMenu.path.lastIndexOf("/") || 0) || ".") : contextMenu.path;

  // Download runs for the entry the menu was opened on. The result is reported for the
  // path captured HERE, not for whatever is selected by the time the transfer ends.
  const handleDownload = async (path: string) => {
    closeContextMenu();
    const hide = message.loading(t("files.downloading", { name: downloadLeafName(path) }), 0);
    try {
      const result = await downloadWorkspaceFile({ token, path, root: workspaceRoot, relayNode });
      hide();
      // streamed=false means the browser lacked the File System Access API and the file
      // was handed to the browser's own download flow instead of a save dialog.
      message.success(
        t("files.downloaded", { name: result.fileName, size: formatBytes(result.bytes) }),
      );
    } catch (err) {
      hide();
      if (err instanceof DownloadError) {
        // Cancellation is the user's own choice: say nothing rather than an error toast.
        if (err.kind === "cancelled") return;
        message.error(t(downloadFailureMessageKey(err.kind), undefined, err.message));
        return;
      }
      message.error(t("files.downloadFailed_failed", undefined, err instanceof Error ? err.message : String(err)));
    }
  };

  const contextMenuItems: MenuProps["items"] = [
    {
      key: "new-file",
      label: t("files.newFile"),
      icon: <FileOutlined />,
      onClick: () => { closeContextMenu(); onNewFile(targetDir); },
    },
    {
      key: "new-folder",
      label: t("files.newFolder"),
      icon: <FolderOutlined />,
      onClick: () => { closeContextMenu(); onNewFolder(targetDir); },
    },
    ...(onUploadTo ? [{
      key: "upload",
      label: t("files.upload"),
      icon: <UploadOutlined />,
      onClick: () => { closeContextMenu(); onUploadTo(targetDir); },
    }] : []),
    // A folder cannot be downloaded: the label says so and the item is disabled, which is
    // clearer than hiding it (a missing entry looks like a missing feature) or letting the
    // request fail after the click.
    {
      key: "download",
      label: contextMenu.isLeaf ? t("files.download") : t("files.downloadFolderUnavailable"),
      icon: <DownloadOutlined />,
      disabled: !contextMenu.isLeaf,
      onClick: () => { void handleDownload(contextMenu.path); },
    },
    { type: "divider" },
    {
      key: "copy-relative",
      label: t("files.copyRelativePath"),
      icon: <CopyOutlined />,
      onClick: () => { closeContextMenu(); copyToClipboard(contextMenu.path); message.success(t("files.relativePathCopied")); },
    },
    {
      key: "copy-absolute",
      label: t("files.copyAbsolutePath"),
      icon: <CopyOutlined />,
      onClick: () => { closeContextMenu(); copyToClipboard(workspaceRoot + "/" + contextMenu.path); message.success(t("files.absolutePathCopied")); },
    },
    { type: "divider" },
    {
      key: "rename",
      label: t("files.renameFile"),
      icon: <EditOutlined />,
      onClick: () => { closeContextMenu(); onRename(contextMenu.path); },
    },
    {
      key: "delete",
      label: t("files.delete"),
      icon: <DeleteOutlined />,
      danger: true,
      onClick: () => { closeContextMenu(); onDelete(contextMenu.path); },
    },
  ];

  const isSearching = searchQuery.trim().length > 0;

  return (
    <div className="files-tree" style={{ overflow: "auto", height: "100%", padding: 8 }}>
      {searchResults != null ? (
        <SearchResultsView
          results={searchResults}
          loading={searchLoading ?? false}
          selectedPath={selectedPath}
          onSelect={(path) => { onSelectDir?.(null); void selectFileWithPrompt(path); }}
          workspaceRoot={workspaceRoot}
          onContextMenu={(path, title, isLeaf, x, y) => setContextMenu({ open: true, x, y, path, title, isLeaf })}
          noResultsLabel={t("files.noResults")}
        />
      ) : (
        <Spin spinning={loading}>
          <Tree.DirectoryTree
            treeData={searchQuery ? filterTree(treeData, searchQuery) : treeData}
            loadData={onLoadData}
            onSelect={handleSelect}
            onRightClick={handleRightClick}
            selectedKeys={selectedPath ? [selectedPath] : []}
            expandedKeys={expandedKeys}
            onExpand={(keys) => applyExpandedKeys(keys)}
            // No expand/collapse caret: FolderOpen/FolderOutlined already carry the
            // open/closed state, so the caret was pure decoration costing 24px per row.
            // Returning the literal `false` (not null/undefined) is what makes rc-tree
            // skip the <span class="ant-tree-switcher"> entirely — anything else still
            // renders the empty box. This only affects DIRECTORIES: antd's
            // SwitcherIconCom short-circuits leaves to null before calling us, so a
            // leaf's empty box is hidden in fileTree.css instead. The lazy-load
            // spinner is untouched — SwitcherIconCom checks `loading` before consulting
            // this function, so it still renders its own LoadingOutlined.
            switcherIcon={() => false}
            style={{ fontSize: 13 }}
          />
        </Spin>
      )}
      {contextMenu.open ? (
        <>
          {/* Backdrop to close menu on any click */}
          <div
            onClick={closeContextMenu}
            onContextMenu={(e) => { e.preventDefault(); closeContextMenu(); }}
            style={{ position: "fixed", inset: 0, zIndex: 999 }}
          />
          <div style={{ position: "fixed", left: contextMenu.x, top: contextMenu.y, zIndex: 1000 }}>
            <Menu
              items={contextMenuItems}
              style={{ minWidth: 200 }}
            />
          </div>
        </>
      ) : null}
    </div>
  );
}

/** One tree row's label plus its hover tooltip.
 *
 *  The stat is requested on the tooltip's OPEN transition only (see
 *  handleTooltipOpenChange), so a tree with hundreds of rows costs nothing until the
 *  user actually hovers one. The row keeps rendering its name immediately; the
 *  metadata lines simply appear when they arrive, and stay absent if the request
 *  fails — the tooltip degrades to "path only" instead of breaking.
 *
 *  The element carries `key={path}`: without it React reuses the instance for a
 *  DIFFERENT row that lands in the same position after a rename or refresh, and the
 *  tooltip would show the previous file's size for the cache TTL. */
function FileTreeTitle(props: { name: string; path: string; isDir: boolean; ctx: TreeTitleContext }) {
  const { name, path, isDir, ctx } = props;
  const [stat, setStat] = useState<FileStat | null>(null);
  return (
    <Tooltip
      mouseEnterDelay={0.4}
      title={
        <FileTooltipBody
          path={path}
          isDir={isDir}
          stat={stat}
          locale={ctx.locale}
          labels={ctx.labels}
          workspaceRoot={ctx.workspaceRoot}
        />
      }
      onOpenChange={(open) =>
        handleTooltipOpenChange({
          open,
          path,
          cache: ctx.cache,
          // Each row owns its own state, so a late response can only ever update the
          // row that asked for it — a sibling's tooltip cannot inherit this size.
          onStat: setStat,
        })
      }
    >
      <span>{name}</span>
    </Tooltip>
  );
}

function parentPath(path: string): string {
  const idx = path.lastIndexOf("/");
  return idx === -1 ? "." : path.substring(0, idx);
}

/** Ancestor directories of a file path, nearest-to-root order (e.g. "a/b/c.go" → ["a", "a/b"]). */
function ancestorDirs(path: string): string[] {
  const dirs: string[] = [];
  let cur = parentPath(path);
  while (cur && cur !== ".") {
    dirs.unshift(cur);
    const next = parentPath(cur);
    if (next === cur) break;
    cur = next;
  }
  return dirs;
}

async function copyToClipboard(text: string) {
  try {
    await writeClipboardText(text);
  } catch {
    // Fallback: use execCommand
    const el = document.createElement("textarea");
    el.value = text;
    el.style.position = "fixed";
    el.style.opacity = "0";
    document.body.appendChild(el);
    el.select();
    document.execCommand("copy");
    document.body.removeChild(el);
  }
}

function filterTree(nodes: DataNode[], query: string): DataNode[] {
  if (!query) return nodes;
  const q = query.toLowerCase();
  return nodes.reduce<DataNode[]>((acc, node) => {
    // The node NAME, not `title`: title is a React element now, and String(element)
    // is "[object Object]", which made in-tree search stop matching anything.
    const title = String((node as FileTreeNode).name ?? "").toLowerCase();
    const children = node.children ? filterTree(node.children, query) : [];
    if (title.includes(q) || children.length > 0) {
      acc.push({ ...node, children: children.length > 0 ? children : node.children });
    }
    return acc;
  }, []);
}

function SearchResultsView(props: {
  results: FileSearchResult[];
  loading: boolean;
  selectedPath: string | null;
  onSelect: (path: string) => void;
  workspaceRoot: string;
  onContextMenu: (path: string, title: string, isLeaf: boolean, x: number, y: number) => void;
  noResultsLabel: string;
}) {
  if (props.loading) {
    return <div style={{ padding: 16, textAlign: "center" }}><Spin size="small" /></div>;
  }
  if (props.results.length === 0) {
    return <div style={{ padding: 16, color: "var(--godex-muted)", fontSize: 13 }}>{props.noResultsLabel}</div>;
  }
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 1 }}>
      {props.results.map((r) => (
        <div
          key={r.path}
          onClick={() => props.onSelect(r.path)}
          onContextMenu={(e) => {
            e.preventDefault();
            props.onContextMenu(r.path, r.path.split("/").pop() || r.path, !r.isDir, e.clientX, e.clientY);
          }}
          style={{
            padding: "3px 8px",
            cursor: "pointer",
            borderRadius: 4,
            fontSize: 13,
            background: props.selectedPath === r.path ? "var(--godex-accent-muted)" : "transparent",
            display: "flex",
            alignItems: "center",
            gap: 6,
          }}
          onMouseEnter={(e) => {
            if (props.selectedPath !== r.path) (e.target as HTMLElement).style.background = "var(--godex-hover)";
          }}
          onMouseLeave={(e) => {
            if (props.selectedPath !== r.path) (e.target as HTMLElement).style.background = "transparent";
          }}
        >
          {r.isDir ? (
            <FolderOutlined className="files-tree-icon files-tree-icon--dir" />
          ) : (
            <SearchResultFileIcon path={r.path} />
          )}
          <span style={{ flex: 1, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{r.path}</span>
        </div>
      ))}
    </div>
  );
}

function SearchResultFileIcon({ path }: { path: string }) {
  // Same extension → icon mapping as the tree. Search rows used to hard-code a grey
  // FileOutlined, so a `.png` looked identical to a `.ts` on both surfaces.
  const { Icon, className } = fileIcon(path);
  return <Icon className={className} />;
}

function findNode(nodes: DataNode[], key: string): DataNode | null {
  for (const node of nodes) {
    if (node.key === key) return node;
    if (node.children) {
      const found = findNode(node.children, key);
      if (found) return found;
    }
  }
  return null;
}

function updateTreeNodes(nodes: DataNode[], parentPath: string, children: DataNode[]): DataNode[] {
  return nodes.map((node) => {
    if (node.key === parentPath) {
      return { ...node, children };
    }
    if (node.children) {
      return { ...node, children: updateTreeNodes(node.children, parentPath, children) };
    }
    return node;
  });
}
