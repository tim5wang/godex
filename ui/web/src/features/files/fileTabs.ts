/** Multi-file tabs for the Files editor.
 *
 *  Why this is its own module: the tab rules (which tab becomes active after a close,
 *  whether opening an already-open path duplicates it, when a buffer counts as dirty)
 *  are the part that goes wrong, and they were previously spread over component state.
 *  Everything here is a pure function over an immutable value, so the rules are
 *  asserted directly instead of through a rendered antd tree.
 *
 *  A tab owns its own buffer. That is the whole point of tabs here: switching away
 *  must NOT discard what the user typed, which is why opening a second file no longer
 *  has to ask "save / discard / cancel" before it can proceed.
 */

import { getSpreadsheetKind } from "./spreadsheetKind";
import { getOfficeKind, isRenderableOfficeKind } from "./officeKind";

export interface FileTab {
  /** Workspace-relative path; also the tab's identity (a file is open at most once). */
  path: string;
  /** Current buffer. */
  content: string;
  /** Content as last read from or written to disk; diffing this against `content` is
   *  what makes a tab dirty. Kept per tab so switching tabs cannot lose it. */
  original: string;
  /** True once the user edited the buffer and has not saved. */
  dirty: boolean;
  /** True once content was read from (or written to) disk. A new tab starts false so
   *  the reader knows it still has to fetch; an empty file must not look "unloaded". */
  loaded: boolean;
  /** Preview (rendered) or source (raw text). Remembered per tab, so flipping a
   *  Markdown file to source and coming back to it keeps that choice. */
  view: FileViewMode;
}

export interface TabsState {
  tabs: FileTab[];
  activePath: string | null;
}

export const emptyTabs: TabsState = { tabs: [], activePath: null };

/** The tab for `path`, or null. */
export function findTab(state: TabsState, path: string): FileTab | null {
  return state.tabs.find((t) => t.path === path) ?? null;
}

/** The active tab, or null when nothing is open. */
export function activeTab(state: TabsState): FileTab | null {
  return state.activePath ? findTab(state, state.activePath) : null;
}

/**
 * Open (or focus) `path`.
 *
 * Opening an already-open file only moves the active marker — it must never reset the
 * buffer, which is how "click the same file again" used to be able to discard edits.
 * `content`/`original` are used only when the tab is new.
 */
export function openTab(state: TabsState, path: string, content = ""): TabsState {
  if (!path) return state;
  if (findTab(state, path)) {
    return state.activePath === path ? state : { ...state, activePath: path };
  }
  const tab: FileTab = {
    path,
    content,
    original: content,
    dirty: false,
    loaded: false,
    view: defaultViewMode(path),
  };
  return { tabs: [...state.tabs, tab], activePath: path };
}

/**
 * Close `path` and decide what is active afterwards.
 *
 * The neighbour to the right becomes active (falling back to the left), which is what
 * every editor with tab strips does: closing a tab keeps the user near where they were
 * instead of jumping to the far end of the strip.
 */
export function closeTab(state: TabsState, path: string): TabsState {
  const index = state.tabs.findIndex((t) => t.path === path);
  if (index === -1) return state;
  const tabs = state.tabs.filter((t) => t.path !== path);
  if (state.activePath !== path) {
    return { ...state, tabs };
  }
  const next = tabs[index] ?? tabs[index - 1] ?? null;
  return { tabs, activePath: next ? next.path : null };
}

/** Close every tab. */
export function closeAllTabs(): TabsState {
  return emptyTabs;
}

/** The paths of tabs with unsaved edits, in strip order (used by "close all"). */
export function dirtyTabPaths(state: TabsState): string[] {
  return state.tabs.filter((t) => t.dirty).map((t) => t.path);
}

/** Replace a tab's buffer, recomputing `dirty` against its own `original`. */
export function setTabContent(state: TabsState, path: string, content: string): TabsState {
  return {
    ...state,
    tabs: state.tabs.map((t) =>
      t.path === path ? { ...t, content, dirty: content !== t.original } : t,
    ),
  };
}

/**
 * Record that a tab was written to disk.
 *
 * `content` defaults to the buffer (the normal save). Passing the freshly-read disk
 * content instead lets a reload mark a tab clean without touching what the user typed.
 */
export function markTabSaved(state: TabsState, path: string, content?: string): TabsState {
  return {
    ...state,
    tabs: state.tabs.map((t) =>
      t.path === path
        ? { ...t, content: content ?? t.content, original: content ?? t.content, dirty: false, loaded: true }
        : t,
    ),
  };
}

/**
 * Adopt content read from disk for the active tab.
 *
 * A dirty buffer is deliberately left alone: a reload (refresh, tab focus) must never
 * overwrite unsaved edits with the file's on-disk version.
 */
export function applyDiskContent(state: TabsState, path: string, content: string): TabsState {
  return {
    ...state,
    tabs: state.tabs.map((t) =>
      t.path === path
        ? t.dirty
          ? { ...t, original: content, loaded: true }
          : { ...t, content, original: content, dirty: false, loaded: true }
        : t,
    ),
  };
}

/** Rename an open tab in place (a file rename must not orphan its buffer). */
export function renameTab(state: TabsState, from: string, to: string): TabsState {
  return {
    tabs: state.tabs.map((t) => (t.path === from ? { ...t, path: to } : t)),
    activePath: state.activePath === from ? to : state.activePath,
  };
}

/** Markdown files render by default; everything else opens in the source editor. */
export function isMarkdownPath(path: string | null | undefined): boolean {
  if (!path) return false;
  const base = path.split("/").pop() ?? "";
  const dot = base.lastIndexOf(".");
  // A dotfile (".md" alone, or a name starting with a dot) has no usable extension.
  if (dot <= 0) return false;
  const ext = base.slice(dot + 1).toLowerCase();
  return ext === "md" || ext === "mdx" || ext === "markdown";
}

/**
 * The view a file opens in.
 *
 * Markdown opens as a rendered preview because that is what the document IS — opening
 * raw `# Heading` markers and asking for a toggle every time is the wrong default.
 * Spreadsheets are the same case (a CSV is a table, not a list of comma-separated
 * characters), and so are .docx/.pptx (a document, not a zip of XML). Source stays one
 * click away for all of them.
 *
 * Only the RENDERABLE Office kinds count: a legacy .doc/.ppt has no renderer here, so
 * defaulting it to "preview" would open it on a "cannot be previewed" message instead
 * of its text.
 */
export type FileViewMode = "preview" | "source";

export function defaultViewMode(path: string | null | undefined): FileViewMode {
  return isMarkdownPath(path) ||
    getSpreadsheetKind(path) !== null ||
    isRenderableOfficeKind(getOfficeKind(path))
    ? "preview"
    : "source";
}

/** Switch one tab between rendered preview and raw source. */
export function setTabView(state: TabsState, path: string, view: FileViewMode): TabsState {
  return {
    ...state,
    tabs: state.tabs.map((t) => (t.path === path ? { ...t, view } : t)),
  };
}

/**
 * Rebuild the tab strip after the surface was unmounted (navigation, workspace switch).
 *
 * Only the paths and the unsaved drafts are persisted, never the on-disk content: a
 * restored tab re-reads its file, and a draft that exists is restored as dirty so the
 * unsaved marker comes back with it.
 */
export function restoreTabs(
  open: { path: string; draft?: string; view?: FileViewMode }[] | undefined,
  activePath: string | null,
): TabsState {
  if (!open || open.length === 0) return emptyTabs;
  let state: TabsState = emptyTabs;
  for (const entry of open) {
    state = openTab(state, entry.path);
    // Restore the view mode too: a Markdown file the user flipped to source (to edit)
    // must not come back as a preview, which would hide the draft behind a toggle.
    if (entry.view) {
      state = setTabView(state, entry.path, entry.view);
    }
    if (entry.draft !== undefined) {
      state = setTabContent(state, entry.path, entry.draft);
      // An empty draft is a real edit (the user cleared the file), so force the marker.
      state = {
        ...state,
        tabs: state.tabs.map((t) => (t.path === entry.path ? { ...t, dirty: true } : t)),
      };
    }
  }
  const active = activePath && findTab(state, activePath) ? activePath : state.tabs[0]?.path ?? null;
  return { ...state, activePath: active };
}
