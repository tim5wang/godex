import { create } from "zustand";
import type { RecallScope } from "../../lib/apiWorkContext";

// Work-desktop UI state shared between the chat left rail (desktop list) and the
// chat right dock (desktop sections). It lives in its own store because the rail
// and the dock are separate components that must agree on which desktop is open,
// which section is showing, and which editor modal is pending — the same reason
// the chat layout store exists. Deliberately NOT persisted except nothing: it is
// navigation state, and a stale selected id would show an empty desktop on load.

/** Sections a desktop shows in the chat right dock. These are the desktop's own
 *  boards; the chat page's own dock tabs (files/terminal/...) are untouched.
 *
 *  Five, not the eight there used to be: a switcher is read every time the dock is
 *  opened, and eight labels in a narrow dock is a row to decode rather than to
 *  glance at. Boards that answer the same question share a tab —
 *    work    = what is being done (delegated cards + the plan)
 *    records = what there is to look things up in (conversations, resources, timeline)
 *  — and the old names stay valid as jump targets through SECTION_ALIASES. */
export type WorkDesktopSection = "overview" | "work" | "attention" | "knowledge" | "records";

export const WORK_DESKTOP_SECTIONS: ReadonlyArray<WorkDesktopSection> = [
  "overview",
  "work",
  "attention",
  "knowledge",
  "records",
];

/** The desktop's inline editors (one modal). Opened from either the rail or the
 *  dock, so the pending editor is store state rather than local state: there is
 *  exactly one modal instance, rendered by the dock. */
export type WorkDesktopEditor = "create" | "delegate" | "session" | "fact" | "resource" | "relation" | "review";

/**
 * The inbox row a "delegate" editor was opened FROM.
 *
 * Delegating an inbox item is a shortcut into the existing delegate flow, not a second way
to create work: the row supplies the starting point (which stream, and what the item is
called) and the human still supplies the acceptance criteria, because "what counts as done"
is exactly the input the existing delegate form requires and refuses to guess.
 */
export type DelegateSeed = { contextId: string; title: string };

/** Every field any of the editor forms can submit. Kept next to the editor type
 *  so the data hook and the modal share one shape without importing each other. */
export type EditorValues = {
  title?: string;
  background?: string;
  goal?: string;
  description?: string;
  acceptance?: string;
  project?: string;
  workDir?: string;
  template?: string;
  topic?: string;
  sessionId?: string;
  workspaceDir?: string;
  resourceKind?: string;
  locator?: string;
  node?: string;
  purpose?: string;
  target?: string;
  relationKind?: string;
  condition?: string;
  content?: string;
  scope?: string;
  subject?: string;
  predicate?: string;
  source?: string;
  sourceExcerpt?: string;
  observedAt?: string;
  validUntil?: string;
  provenance?: string;
  supersedes?: string;
  factKind?: string;
  reason?: string;
};

interface WorkDesktopState {
  /** Selected desktop (work context) id; empty = fall back to the first one. */
  contextId: string;
  section: WorkDesktopSection;
  editor?: WorkDesktopEditor;
  /** The fact a "review" editor is acting on. */
  reviewTargetId: string;
  /** The inbox row a "delegate" editor was opened from, if any. */
  delegateSeed?: DelegateSeed;
  briefOpen: boolean;
  recallQuery: string;
  recallScope: RecallScope;
  /** Which desktops the attention inbox covers: everything, or only the open one. */
  attentionScope: "current" | "all";
  /** Free-text filter over the desktop list in the rail. */
  search: string;
  /** Whether the rail lists archived desktops instead of the working ones. An
   *  archived stream is read-only, so it is kept out of the working list by default:
   *  finished work sitting among actionable rows is what made the list ambiguous. */
  showArchived: boolean;
  /** Bumped when the user asks to be taken to the "changes since last seen" list
   *  (i.e. clicked a rail unread badge). A monotonically increasing nonce rather
   *  than a boolean, so repeated clicks re-trigger the reveal. */
  changesFocusNonce: number;
  /** The nonce the Overview board has already answered. It lives in the store rather
   *  than a component ref because the request and the mount happen in the SAME click:
   *  the rail switches to Overview and bumps the nonce together, so the panel is
   *  created BY the request. A ref initialised from the nonce would therefore always
   *  read "already handled" and silently drop the reveal — which is exactly the bug
   *  where jumping to the changes showed no marker at all. */
  changesFocusAck: number;
  setContextId: (id: string) => void;
  setSection: (section: WorkDesktopSection) => void;
  openEditor: (editor: WorkDesktopEditor, reviewTargetId?: string) => void;
  /**
   * Open the delegate editor starting from an inbox row: selects that row's stream and
   * pre-fills the goal with the row's title. Deliberately NOT a stored verb — delegating
   * does not rule on a row, it creates work under IN THE EXISTING delegate flow (which
   * creates a card and does not start it), so inventing an inbox state for it would leave a
   * row permanently "delegated" even after the card is finished.
   */
  openDelegateEditor: (contextId: string, title: string) => void;
  closeEditor: () => void;
  setBriefOpen: (open: boolean) => void;
  setRecallQuery: (query: string) => void;
  setRecallScope: (scope: RecallScope) => void;
  setAttentionScope: (scope: "current" | "all") => void;
  setSearch: (search: string) => void;
  setShowArchived: (showArchived: boolean) => void;
  revealChanges: () => void;
  /** Mark the pending reveal as answered, so it is not repeated on every remount. */
  ackChangesFocus: () => void;
}

export const useWorkDesktopStore = create<WorkDesktopState>((set) => ({
  contextId: "",
  section: "overview",
  editor: undefined,
  reviewTargetId: "",
  delegateSeed: undefined,
  briefOpen: false,
  recallQuery: "",
  recallScope: "current",
  attentionScope: "all",
  search: "",
  showArchived: false,
  changesFocusNonce: 0,
  changesFocusAck: 0,
  setContextId: (id) => set({ contextId: id, briefOpen: false }),
  setSection: (section) => set({ section }),
  openEditor: (editor, reviewTargetId = "") => set({ editor, reviewTargetId, delegateSeed: undefined }),
  openDelegateEditor: (contextId, title) => set({ contextId, briefOpen: false, editor: "delegate", reviewTargetId: "", delegateSeed: { contextId, title } }),
  closeEditor: () => set({ editor: undefined, reviewTargetId: "", delegateSeed: undefined }),
  setBriefOpen: (briefOpen) => set({ briefOpen }),
  setRecallQuery: (recallQuery) => set({ recallQuery }),
  setRecallScope: (recallScope) => set({ recallScope }),
  setAttentionScope: (attentionScope) => set({ attentionScope }),
  setSearch: (search) => set({ search }),
  setShowArchived: (showArchived) => set({ showArchived }),
  revealChanges: () => set((state) => ({ changesFocusNonce: state.changesFocusNonce + 1 })),
  ackChangesFocus: () => set((state) => ({ changesFocusAck: state.changesFocusNonce })),
}));

/** Attention-inbox items and timeline events name the board where they resolve, in
 *  vocabulary older than the current tabs. Aliases map every retired name onto the
 *  tab that inherited its board — otherwise a click would land on Overview and the
 *  user would have to hunt for the item again. */
const SECTION_ALIASES: Record<string, WorkDesktopSection> = {
  tasks: "work",
  delegations: "work",
  plan: "work",
  conversations: "records",
  timeline: "records",
  resources: "records",
  files: "records",
  chat: "overview",
};

export function sectionForTarget(target: string): WorkDesktopSection {
  if ((WORK_DESKTOP_SECTIONS as ReadonlyArray<string>).includes(target)) {
    return target as WorkDesktopSection;
  }
  return SECTION_ALIASES[target] ?? "overview";
}
