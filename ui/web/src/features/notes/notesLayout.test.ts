import { describe, expect, it } from "vitest";
import { NOTES_NARROW_VIEWPORT_QUERY, resolveNotesPanes } from "./notesLayout";

// The reported bug: on a phone the two notes panes stack inside one column, so the
// detail card sits below the whole list and cannot be reached. resolveNotesPanes is
// the decision that fixes it, so it is tested directly instead of through antd.
describe("resolveNotesPanes", () => {
  it("shows both panes on a wide viewport regardless of the tracked pane", () => {
    expect(resolveNotesPanes(false, "list")).toEqual({ showList: true, showDetail: true });
    expect(resolveNotesPanes(false, "detail")).toEqual({ showList: true, showDetail: true });
  });

  it("shows only the list on a narrow viewport before a note is opened", () => {
    const panes = resolveNotesPanes(true, "list");
    expect(panes).toEqual({ showList: true, showDetail: false });
    // Never both: two visible panes in a single column is exactly the stacked bug.
    expect(panes.showList && panes.showDetail).toBe(false);
  });

  it("shows only the detail after selecting a note, so no scrolling past the list is needed", () => {
    const panes = resolveNotesPanes(true, "detail");
    expect(panes).toEqual({ showList: false, showDetail: true });
    expect(panes.showList).toBe(false);
  });

  it("keeps exactly one pane visible on narrow viewports", () => {
    for (const pane of ["list", "detail"] as const) {
      const visible = Object.values(resolveNotesPanes(true, pane)).filter(Boolean);
      expect(visible).toHaveLength(1);
    }
  });

  it("uses the same 1180px breakpoint the layout CSS collapses at", () => {
    // Two sources of truth (this query and stylesChatResponsive.css) would let the
    // CSS stack the panes while JS still thinks it is wide: the original bug.
    expect(NOTES_NARROW_VIEWPORT_QUERY).toBe("(max-width: 1180px)");
  });
});
