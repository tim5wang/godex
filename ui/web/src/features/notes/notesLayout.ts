import { useLayoutEffect, useState } from "react";

/**
 * Notes collapses to one column at this width (stylesChatResponsive.css sets
 * `.notes-layout { grid-template-columns: minmax(0, 1fr) }` inside
 * `@media (max-width: 1180px)`). The two panes then stack, so the detail card
 * lands below an arbitrarily long list and a phone user cannot reach it.
 * The JS breakpoint must stay identical to that CSS one, otherwise the
 * view switch and the layout disagree.
 */
export const NOTES_NARROW_VIEWPORT_QUERY = "(max-width: 1180px)";

export type NotesPane = "list" | "detail";

export interface NotesPaneVisibility {
  showList: boolean;
  showDetail: boolean;
}

/**
 * Which pane is visible. On desktop both panes are always rendered side by side;
 * on narrow screens exactly one is visible, which turns the stacked layout into
 * list -> detail drill-down navigation.
 *
 * Pure on purpose: the decision is the whole bug, so it is unit-testable without
 * mounting antd or faking media queries in the DOM.
 */
export function resolveNotesPanes(narrow: boolean, pane: NotesPane): NotesPaneVisibility {
  if (!narrow) {
    return { showList: true, showDetail: true };
  }
  return pane === "detail"
    ? { showList: false, showDetail: true }
    : { showList: true, showDetail: false };
}

export function notesNarrowMatches(): boolean {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") return false;
  return window.matchMedia(NOTES_NARROW_VIEWPORT_QUERY).matches;
}

export function useNotesNarrow(): boolean {
  const [narrow, setNarrow] = useState<boolean>(notesNarrowMatches);
  useLayoutEffect(() => {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return;
    const mq = window.matchMedia(NOTES_NARROW_VIEWPORT_QUERY);
    const onChange = (event: MediaQueryListEvent) => setNarrow(event.matches);
    mq.addEventListener("change", onChange);
    setNarrow(mq.matches);
    return () => mq.removeEventListener("change", onChange);
  }, []);
  return narrow;
}
