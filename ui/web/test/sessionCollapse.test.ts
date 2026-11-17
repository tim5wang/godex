import { describe, expect, it } from "vitest";
import {
  INITIAL_COLLAPSE_STATE,
  isGroupCollapsed,
  isSearching,
  toggleAllCollapsed,
  toggleGroupCollapsed,
} from "../src/features/chat/layout/sessionCollapse";

/**
 * Regression tests for the sessions-rail collapse interaction.
 *
 * The behaviour was confirmed with the user as intended:
 *  - "collapse all" keeps the group headers and only hides the session rows, so
 *    one click reopens a single group;
 *  - the fold state is not persisted across reloads.
 *
 * What these tests lock down is the interaction that was easy to break: a search
 * must never hide its own results behind a folded group, and a header click
 * during a search must not leave a fold behind for later.
 */

describe("isSearching", () => {
  it("treats whitespace-only queries as not searching", () => {
    // A spaces-only query lists everything, so it must not force-expand.
    expect(isSearching("")).toBe(false);
    expect(isSearching("   ")).toBe(false);
    expect(isSearching("\t\n")).toBe(false);
  });

  it("detects a real query", () => {
    expect(isSearching("a")).toBe(true);
    expect(isSearching("  旧对话  ")).toBe(true);
  });
});

describe("isGroupCollapsed", () => {
  it("starts expanded, and stays expanded for groups never touched", () => {
    expect(isGroupCollapsed(INITIAL_COLLAPSE_STATE, "godex", false)).toBe(false);
    // A group that appeared later inherits the global default, which is why the
    // state holds a default rather than one flag per known group.
    expect(isGroupCollapsed(INITIAL_COLLAPSE_STATE, "brand-new-dir", false)).toBe(false);
  });

  it("follows the global default", () => {
    const state = toggleAllCollapsed(INITIAL_COLLAPSE_STATE);
    expect(state.allCollapsed).toBe(true);
    expect(isGroupCollapsed(state, "godex", false)).toBe(true);
    expect(isGroupCollapsed(state, "brand-new-dir", false)).toBe(true);
  });

  it("lets a per-group choice win over the global default", () => {
    let state = toggleAllCollapsed(INITIAL_COLLAPSE_STATE); // collapse all
    state = toggleGroupCollapsed(state, "godex", false); // reopen one group
    expect(isGroupCollapsed(state, "godex", false)).toBe(false);
    expect(isGroupCollapsed(state, "docs", false)).toBe(true);
  });

  it("renders every group expanded while searching, even hand-folded ones", () => {
    let state = toggleGroupCollapsed(INITIAL_COLLAPSE_STATE, "godex", false);
    expect(isGroupCollapsed(state, "godex", false)).toBe(true);
    // The regression this guards: typing a query and seeing nothing because the
    // matching chat sat folded inside a collapsed directory.
    expect(isGroupCollapsed(state, "godex", true)).toBe(false);
  });
});

describe("toggleGroupCollapsed", () => {
  it("folds and unfolds a single group", () => {
    const folded = toggleGroupCollapsed(INITIAL_COLLAPSE_STATE, "godex", false);
    expect(isGroupCollapsed(folded, "godex", false)).toBe(true);
    const unfolded = toggleGroupCollapsed(folded, "godex", false);
    expect(isGroupCollapsed(unfolded, "godex", false)).toBe(false);
  });

  it("leaves other groups alone", () => {
    const state = toggleGroupCollapsed(INITIAL_COLLAPSE_STATE, "godex", false);
    expect(isGroupCollapsed(state, "docs", false)).toBe(false);
  });

  it("is a no-op while searching, so no fold is left behind for later", () => {
    const state = toggleGroupCollapsed(INITIAL_COLLAPSE_STATE, "godex", true);
    // Same object: nothing changed, so nothing should re-render either.
    expect(state).toBe(INITIAL_COLLAPSE_STATE);
    // The regression this guards: clicking a header while searching used to
    // record an invisible fold that appeared once the query was cleared.
    expect(isGroupCollapsed(state, "godex", false)).toBe(false);
  });

  it("does not mutate the previous state", () => {
    const before = toggleAllCollapsed(INITIAL_COLLAPSE_STATE);
    const snapshot = JSON.stringify(before);
    toggleGroupCollapsed(before, "godex", false);
    expect(JSON.stringify(before)).toBe(snapshot);
  });
});

describe("toggleAllCollapsed", () => {
  it("flips the global default", () => {
    const folded = toggleAllCollapsed(INITIAL_COLLAPSE_STATE);
    expect(folded.allCollapsed).toBe(true);
    expect(toggleAllCollapsed(folded).allCollapsed).toBe(false);
  });

  it("drops per-group choices so the new global state applies everywhere", () => {
    let state = toggleGroupCollapsed(INITIAL_COLLAPSE_STATE, "godex", false);
    state = toggleAllCollapsed(state); // collapse all
    expect(state.overrides).toEqual({});
    // Without dropping the override, this group would stay open after
    // "collapse all" — the bug the reset exists to prevent.
    expect(isGroupCollapsed(state, "godex", false)).toBe(true);
  });

  it("keeps group headers available rather than hiding everything", () => {
    // The confirmed design: collapse-all only hides session rows. Nothing in this
    // state model can express "hide the groups too", which is intentional.
    const state = toggleAllCollapsed(INITIAL_COLLAPSE_STATE);
    expect(Object.keys(state)).toEqual(["allCollapsed", "overrides"]);
  });
});

describe("collapse state is not persisted", () => {
  it("starts expanded on a fresh module state", () => {
    // Confirmed with the user as intended: a reload returns to fully expanded.
    expect(INITIAL_COLLAPSE_STATE).toEqual({ allCollapsed: false, overrides: {} });
  });
});
