import { create } from "zustand";

// Chat layout store: left sessions rail + right dock rail state.
// Pure state machine + a tiny localStorage persistence layer (same
// hand-rolled pattern as store/layoutPersistence.ts, kept independent
// so the global workspace layout is untouched).

export type DockTab = "files" | "terminal" | "workdesk" | "preview" | "status" | "browser" | "screen";

// "screen" is the remote-screen viewer (方案 C, M2). It is its own tab rather than a
// mode of "browser" because the two show unrelated things — the agent's browser page
// vs. a machine's whole desktop — and nesting one inside the other would make the
// Browser panel depend on the desktop viewer.
export const DOCK_TABS: ReadonlyArray<DockTab> = ["files", "terminal", "workdesk", "preview", "status", "browser", "screen"];

/** The chat left rail has two views. "directory" is the original list of
 *  conversations grouped by workspace; "desktop" replaces it with the work
 *  desktop list (long-running work streams), which is the fusion of the old
 *  standalone desktop page into the chat page. Only the LEFT RAIL changes — the
 *  centre column stays the normal chat. */
export type LeftView = "directory" | "desktop";

export const LEFT_VIEWS: ReadonlyArray<LeftView> = ["directory", "desktop"];

// Keep the persisted key stable so existing user layouts survive the module rename.
export const CHAT_LAYOUT_STORAGE_KEY = "godex.web.chatV2.layout.v1";

export const LEFT_RAIL = { min: 200, max: 600, defaultWidth: 264 } as const;
// The dock's default follows the WINDOW instead of a fixed 420px. It now hosts a
// zoomable architecture blueprint, and a fixed narrow column forced that graph into an
// unreadable thumbnail. Half the window is the size that makes the graph legible while
// still leaving the conversation usable; min/max bound a user's own drag, and narrow
// viewports start collapsed regardless (see defaultChatLayoutSnapshot).
export const RIGHT_DOCK = { min: 320, max: 1600, defaultWidth: 420, widthRatio: 0.5 } as const;

/**
 * defaultRightWidth is the dock width a fresh layout starts from: half the window,
 * clamped to the dock's own bounds.
 *
 * Fixed rather than a percentage string so the value the store holds, the value
 * persisted to localStorage and the value the drag handler clamps against are all the
 * same number — a percentage that only exists in CSS would make the first drag jump.
 */
export function defaultRightWidth(): number {
  if (typeof window === "undefined" || typeof window.innerWidth !== "number") {
    return RIGHT_DOCK.defaultWidth;
  }
  return clamp(
    Math.round(window.innerWidth * RIGHT_DOCK.widthRatio),
    RIGHT_DOCK.min,
    RIGHT_DOCK.max,
    RIGHT_DOCK.defaultWidth,
  );
}

export interface ChatLayoutSnapshot {
  leftCollapsed: boolean;
  rightCollapsed: boolean;
  activeDockTab: DockTab;
  leftView: LeftView;
  leftWidth: number;
  rightWidth: number;
}

export interface ChatLayoutActions {
  toggleLeft: () => void;
  toggleRight: () => void;
  closeRight: () => void;
  setActiveDockTab: (tab: DockTab) => void;
  activateDockTab: (tab: DockTab) => void;
  setLeftView: (view: LeftView) => void;
  setLeftWidth: (width: number) => void;
  setRightWidth: (width: number) => void;
  reset: () => void;
}

export type ChatLayoutStoreState = ChatLayoutSnapshot & ChatLayoutActions;

export const DEFAULT_CHAT_LAYOUT_SNAPSHOT: ChatLayoutSnapshot = {
  leftCollapsed: false,
  rightCollapsed: false,
  activeDockTab: "files",
  leftView: "directory",
  leftWidth: LEFT_RAIL.defaultWidth,
  rightWidth: RIGHT_DOCK.defaultWidth,
};

// Matches the responsive CSS breakpoint in styles.css (max-width: 900px).
const NARROW_VIEWPORT_QUERY = "(max-width: 900px)";

export function isNarrowViewport(): boolean {
  if (typeof window === "undefined") return false;
  try {
    return window.matchMedia(NARROW_VIEWPORT_QUERY).matches;
  } catch {
    return typeof window.innerWidth === "number" && window.innerWidth <= 900;
  }
}

// On phones the sessions rail and the files dock should stay out of the way:
// opening the app straight into the files panel (the desktop default) forces
// the user to close the dock and collapse the rail before they can chat.
export function defaultChatLayoutSnapshot(): ChatLayoutSnapshot {
  if (!isNarrowViewport()) {
    // The dock starts at half the window (see defaultRightWidth): it hosts the
    // architecture blueprint, and a fixed 420px column made that graph a thumbnail.
    return { ...DEFAULT_CHAT_LAYOUT_SNAPSHOT, rightWidth: defaultRightWidth() };
  }
  return { ...DEFAULT_CHAT_LAYOUT_SNAPSHOT, leftCollapsed: true, rightCollapsed: true };
}

function isDockTab(value: unknown): value is DockTab {
  return typeof value === "string" && (DOCK_TABS as ReadonlyArray<string>).includes(value);
}

function isLeftView(value: unknown): value is LeftView {
  return typeof value === "string" && (LEFT_VIEWS as ReadonlyArray<string>).includes(value);
}

function clamp(value: number, min: number, max: number, fallback: number): number {
  if (Number.isNaN(value) || !Number.isFinite(value)) return fallback;
  return Math.min(max, Math.max(min, Math.floor(value)));
}

export const useConversationLayoutStore = create<ChatLayoutStoreState>((set) => ({
  ...defaultChatLayoutSnapshot(),

  toggleLeft: () => set((state) => ({ leftCollapsed: !state.leftCollapsed })),
  toggleRight: () => set((state) => ({ rightCollapsed: !state.rightCollapsed })),
  closeRight: () => set({ rightCollapsed: true }),

  // Clicking a tab activates it and expands a collapsed dock; clicking the
  // already-active tab on an expanded dock collapses the rail instead
  // (mainstream agent UX: icon rail doubles as the collapse control).
  setActiveDockTab: (tab) => {
    if (!isDockTab(tab)) return;
    set((state) => {
      if (state.activeDockTab === tab && !state.rightCollapsed) {
        return { rightCollapsed: true };
      }
      return { activeDockTab: tab, rightCollapsed: false };
    });
  },

  // Programmatic activation (auto-follow, steered panels): switch to the tab
  // and expand the dock, but never collapse it when already active — unlike
  // setActiveDockTab whose toggle semantics belong to user clicks only.
  activateDockTab: (tab) => {
    if (!isDockTab(tab)) return;
    set((state) => {
      if (state.activeDockTab === tab && !state.rightCollapsed) {
        return {};
      }
      return { activeDockTab: tab, rightCollapsed: false };
    });
  },

  setLeftWidth: (width) =>
    set(() => ({ leftWidth: clamp(width, LEFT_RAIL.min, LEFT_RAIL.max, DEFAULT_CHAT_LAYOUT_SNAPSHOT.leftWidth) })),
  setRightWidth: (width) =>
    set(() => ({ rightWidth: clamp(width, RIGHT_DOCK.min, RIGHT_DOCK.max, defaultRightWidth()) })),

  // Switching the left view must never leave the rail hidden, or the toggle that
  // switched it would disappear with it and the user could not switch back.
  //
  // Switching TO the desktop also reveals the desktop's boards in the right dock:
  // the desktop's content lives there now (the centre column stays the chat), so
  // without this the user would switch views and see no desktop content at all.
  // On a narrow viewport the dock is NOT forced open — an expanded dock would cover
  // the whole phone screen, and the chat shell's own rule is that panels start
  // collapsed on narrow screens.
  // Switching back to the directory deliberately leaves the dock alone — the user
  // may want to keep reading the desktop boards while browsing conversations.
  setLeftView: (view) => {
    if (!isLeftView(view)) return;
    set(() => view === "desktop" && !isNarrowViewport()
      ? { leftView: view, leftCollapsed: false, activeDockTab: "workdesk" as DockTab, rightCollapsed: false }
      : { leftView: view, leftCollapsed: false });
  },

  reset: () => set(() => ({ ...defaultChatLayoutSnapshot() })),
}));

// ---------------------------------------------------------------------------
// Persistence (hand-rolled, same rationale as store/layoutPersistence.ts).
// ---------------------------------------------------------------------------

export function serializeSnapshot(state: ChatLayoutStoreState): ChatLayoutSnapshot {
  return {
    leftCollapsed: state.leftCollapsed,
    rightCollapsed: state.rightCollapsed,
    activeDockTab: state.activeDockTab,
    leftView: state.leftView,
    leftWidth: state.leftWidth,
    rightWidth: state.rightWidth,
  };
}

export function hydrateSnapshot(raw: string | null): ChatLayoutSnapshot | null {
  if (!raw) return null;
  try {
    const parsed = JSON.parse(raw) as unknown;
    if (!parsed || typeof parsed !== "object") return null;
    const candidate = parsed as Partial<ChatLayoutSnapshot>;
    // The standalone Tasks dock tab was a second copy of the Status tab's to-do list and is
    // gone; a layout that remembered it opens where that list now lives.
    if ((candidate.activeDockTab as string) === "tasks") candidate.activeDockTab = "status";
    if (!isDockTab(candidate.activeDockTab)) return null;
    return {
      leftCollapsed: Boolean(candidate.leftCollapsed),
      rightCollapsed: Boolean(candidate.rightCollapsed),
      activeDockTab: candidate.activeDockTab,
      // Pre-fusion snapshots have no leftView; they default to the directory view,
      // which is what those layouts actually showed.
      leftView: isLeftView(candidate.leftView) ? candidate.leftView : "directory",
      leftWidth: clamp(candidate.leftWidth ?? LEFT_RAIL.defaultWidth, LEFT_RAIL.min, LEFT_RAIL.max, LEFT_RAIL.defaultWidth),
      // A snapshot written before the dock switched to a window-relative width has a
      // fixed value in it; that value is the user's own choice by then, so it is kept
      // and only clamped. Only a MISSING value falls back to the new default.
      rightWidth: clamp(candidate.rightWidth ?? defaultRightWidth(), RIGHT_DOCK.min, RIGHT_DOCK.max, defaultRightWidth()),
    };
  } catch {
    return null;
  }
}

export function readPersistedSnapshot(): ChatLayoutSnapshot | null {
  if (typeof window === "undefined") return null;
  let raw: string | null = null;
  try {
    raw = window.localStorage.getItem(CHAT_LAYOUT_STORAGE_KEY);
  } catch {
    return null;
  }
  const hydrated = hydrateSnapshot(raw);
  // Mobile keeps the rails out of the way: a layout persisted on a desktop
  // viewport (dock open, rails wide) would otherwise cover the whole screen with
  // the files panel on a narrow device. The VIEW is deliberately preserved here —
  // the work desktop is the point of the fusion, and remembering it costs nothing
  // on a phone (it is a list, not a panel that would cover the screen).
  if (isNarrowViewport()) {
    const base = hydrated ?? defaultChatLayoutSnapshot();
    return { ...base, leftCollapsed: true, rightCollapsed: true };
  }
  return hydrated;
}

export function writePersistedSnapshot(state: ChatLayoutStoreState | ChatLayoutSnapshot): void {
  if (typeof window === "undefined") return;
  try {
    const snapshot = "toggleLeft" in state ? serializeSnapshot(state) : state;
    window.localStorage.setItem(CHAT_LAYOUT_STORAGE_KEY, JSON.stringify(snapshot));
  } catch {
    // Quota / private mode — in-memory state still works.
  }
}
