import { useCallback, useEffect, useRef, useState } from "react";
import { Tree, Spin, message, Menu } from "antd";
import type { MenuProps } from "antd";
import { FolderOutlined, FolderOpenOutlined, FileOutlined, CopyOutlined, EditOutlined, DeleteOutlined, UploadOutlined } from "@ant-design/icons";
import type { DataNode } from "antd/es/tree";
import { useSettingsStore } from "../../store/settings";
import { listFiles, type FileEntry, type FileSearchResult } from "../../lib/api";
import { writeClipboardText } from "../../lib/clipboard";
import { useI18n } from "../../i18n";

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

function buildTreeNodes(entries: FileEntry[], parentPath: string): DataNode[] {
  const dirs: FileEntry[] = [];
  const files: FileEntry[] = [];
  for (const e of entries) {
    if (e.isDir) dirs.push(e);
    else files.push(e);
  }
  const nodes: DataNode[] = [];
  for (const d of dirs) {
    const fullPath = parentPath === "." ? d.name : `${parentPath}/${d.name}`;
    nodes.push({
      title: d.name,
      key: fullPath,
      icon: ({ expanded }) => (expanded ? <FolderOpenOutlined /> : <FolderOutlined />),
      isLeaf: false,
    });
  }
  for (const f of files) {
    const fullPath = parentPath === "." ? f.name : `${parentPath}/${f.name}`;
    nodes.push({
      title: f.name,
      key: fullPath,
      icon: <FileOutlined />,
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
  const { t } = useI18n();
  const [treeData, setTreeData] = useState<DataNode[]>([]);
  const [loading, setLoading] = useState(false);
  const [loadedDirs, setLoadedDirs] = useState<Set<string>>(new Set());
  const [expandedKeys, setExpandedKeys] = useState<React.Key[]>([]);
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
        setLoadedDirs((prev) => new Set(prev).add(dir));
        const nodes = buildTreeNodes(res.items, dir);
        setTreeData((prev) => {
          if (dir === ".") return nodes;
          return updateTreeNodes(prev, dir, nodes);
        });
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
    [token, workspaceRoot, relayNode, t],
  );

  useEffect(() => {
    // Invalidate every in-flight load from the previous tree, then start fresh.
    loadEpochRef.current += 1;
    inFlightDirsRef.current = new Set();
    setLoadedDirs(new Set());
    setTreeData([]);
    setExpandedKeys([]);
    loadDir(".");
  }, [workspaceRoot, refreshKey, loadDir]);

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
      setExpandedKeys((prev) => [...new Set([...prev, ...ancestors])]);
    })();
    return () => {
      cancelled = true;
    };
  }, [focusPath, revealPath, loadedDirs, loadDir]);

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
      title: info.node.title as string,
      isLeaf: info.node.isLeaf as boolean,
    });
  };

  const closeContextMenu = () => setContextMenu((prev) => ({ ...prev, open: false }));

  const targetDir = contextMenu.isLeaf ? (contextMenu.path.substring(0, contextMenu.path.lastIndexOf("/") || 0) || ".") : contextMenu.path;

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
    <div style={{ overflow: "auto", height: "100%", padding: 8 }}>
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
            onExpand={(keys) => setExpandedKeys(keys)}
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
    const title = String(node.title).toLowerCase();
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
          {r.isDir ? <FolderOutlined style={{ color: "#60a5fa" }} /> : <FileOutlined style={{ color: "#94a3b8" }} />}
          <span style={{ flex: 1, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{r.path}</span>
        </div>
      ))}
    </div>
  );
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
