import { describe, expect, it } from "vitest";
import {
  activeTab,
  applyDiskContent,
  closeAllTabs,
  closeTab,
  defaultViewMode,
  dirtyTabPaths,
  emptyTabs,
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

// The tab rules are the part that goes wrong, so they are asserted as pure functions
// instead of through a rendered antd tree. Several of these cases were live bugs in the
// earlier single-buffer model: switching files could discard edits, and clicking the
// already-open file reset the dirty flag.

describe("openTab", () => {
  it("appends a new tab and makes it active", () => {
    const state = openTab(emptyTabs, "a.ts", "AAA");
    expect(state.tabs.map((t) => t.path)).toEqual(["a.ts"]);
    expect(state.activePath).toBe("a.ts");
    expect(findTab(state, "a.ts")).toMatchObject({ content: "AAA", original: "AAA", dirty: false });
  });

  it("keeps insertion order across several files", () => {
    let state = openTab(emptyTabs, "a.ts");
    state = openTab(state, "b.ts");
    state = openTab(state, "c.ts");
    expect(state.tabs.map((t) => t.path)).toEqual(["a.ts", "b.ts", "c.ts"]);
    expect(state.activePath).toBe("c.ts");
  });

  it("re-opening an open file only moves the active marker (never resets the buffer)", () => {
    let state = openTab(emptyTabs, "a.ts", "disk");
    state = setTabContent(state, "a.ts", "edited but unsaved");
    state = openTab(state, "b.ts", "B");

    state = openTab(state, "a.ts", "disk-content-should-be-ignored");
    expect(state.activePath).toBe("a.ts");
    expect(state.tabs).toHaveLength(2); // no duplicate tab for the same path
    // The unsaved edit survives re-opening the file.
    expect(findTab(state, "a.ts")).toMatchObject({ content: "edited but unsaved", dirty: true });
  });

  it("returns the same state when the file is already active", () => {
    const state = openTab(emptyTabs, "a.ts", "A");
    expect(openTab(state, "a.ts")).toBe(state);
  });

  it("ignores an empty path", () => {
    expect(openTab(emptyTabs, "")).toBe(emptyTabs);
  });
});

describe("closeTab", () => {
  const three = (): TabsState => {
    let s = openTab(emptyTabs, "a.ts");
    s = openTab(s, "b.ts");
    s = openTab(s, "c.ts"); // active
    return s;
  };

  it("activates the neighbour to the right when the active tab closes", () => {
    let s = openTab(emptyTabs, "a.ts");
    s = openTab(s, "b.ts");
    s = { ...s, activePath: "a.ts" };
    const after = closeTab(s, "a.ts");
    expect(after.tabs.map((t) => t.path)).toEqual(["b.ts"]);
    expect(after.activePath).toBe("b.ts");
  });

  it("falls back to the left when the last tab closes", () => {
    const after = closeTab(three(), "c.ts");
    expect(after.tabs.map((t) => t.path)).toEqual(["a.ts", "b.ts"]);
    expect(after.activePath).toBe("b.ts");
  });

  it("leaves the active tab alone when closing a background tab", () => {
    const state = three();
    const after = closeTab(state, "a.ts");
    expect(after.activePath).toBe("c.ts");
    expect(after.tabs.map((t) => t.path)).toEqual(["b.ts", "c.ts"]);
  });

  it("clears the active path when the only tab closes", () => {
    const after = closeTab(openTab(emptyTabs, "a.ts"), "a.ts");
    expect(after.tabs).toEqual([]);
    expect(after.activePath).toBeNull();
  });

  it("is a no-op for an unknown path", () => {
    const state = three();
    expect(closeTab(state, "nope.ts")).toBe(state);
  });
});

describe("closeAllTabs", () => {
  it("empties the strip", () => {
    let s = openTab(emptyTabs, "a.ts");
    s = openTab(s, "b.ts");
    const after = closeAllTabs();
    expect(after.tabs).toEqual([]);
    expect(after.activePath).toBeNull();
    expect(activeTab(after)).toBeNull();
  });
});

describe("dirty tracking", () => {
  it("marks a tab dirty only when content differs from its own original", () => {
    let s = openTab(emptyTabs, "a.ts", "one");
    s = setTabContent(s, "a.ts", "two");
    expect(findTab(s, "a.ts")!.dirty).toBe(true);

    // Typing back to the original clears the marker: no spurious "unsaved" tag.
    s = setTabContent(s, "a.ts", "one");
    expect(findTab(s, "a.ts")!.dirty).toBe(false);
  });

  it("tracks dirtiness per tab, so switching cannot lose it", () => {
    let s = openTab(emptyTabs, "a.ts", "A");
    s = openTab(s, "b.ts", "B");
    s = setTabContent(s, "a.ts", "A-edited");
    expect(findTab(s, "a.ts")!.dirty).toBe(true);
    expect(findTab(s, "b.ts")!.dirty).toBe(false);
    expect(dirtyTabPaths(s)).toEqual(["a.ts"]);
  });

  it("markTabSaved clears the marker and moves the baseline", () => {
    let s = openTab(emptyTabs, "a.ts", "A");
    s = setTabContent(s, "a.ts", "A2");
    s = markTabSaved(s, "a.ts");
    expect(findTab(s, "a.ts")).toMatchObject({ content: "A2", original: "A2", dirty: false });
  });
});

describe("applyDiskContent", () => {
  it("fills a clean tab from disk", () => {
    const s = applyDiskContent(openTab(emptyTabs, "a.ts", ""), "a.ts", "from disk");
    expect(findTab(s, "a.ts")).toMatchObject({ content: "from disk", original: "from disk", dirty: false });
  });

  it("never overwrites a dirty buffer, but does refresh its baseline", () => {
    // Regression: a reload while editing used to replace the user's buffer with the
    // on-disk text, silently discarding what they had typed.
    let s = openTab(emptyTabs, "a.ts", "disk1");
    s = setTabContent(s, "a.ts", "my edit");
    s = applyDiskContent(s, "a.ts", "disk2");
    expect(findTab(s, "a.ts")).toMatchObject({ content: "my edit", original: "disk2", dirty: true });
  });

  it("leaves other tabs untouched", () => {
    let s = openTab(emptyTabs, "a.ts", "A");
    s = openTab(s, "b.ts", "B");
    s = applyDiskContent(s, "a.ts", "A-disk");
    expect(findTab(s, "b.ts")).toMatchObject({ content: "B", original: "B" });
  });
});

describe("renameTab", () => {
  it("follows the rename so the buffer is not orphaned", () => {
    let s = openTab(emptyTabs, "old.ts", "BUF");
    s = setTabContent(s, "old.ts", "edited");
    s = renameTab(s, "old.ts", "new.ts");
    expect(s.tabs.map((t) => t.path)).toEqual(["new.ts"]);
    expect(s.activePath).toBe("new.ts");
    expect(findTab(s, "new.ts")).toMatchObject({ content: "edited", dirty: true });
  });

  it("keeps the active marker on a different file", () => {
    let s = openTab(emptyTabs, "a.ts");
    s = openTab(s, "b.ts"); // active = b
    s = renameTab(s, "a.ts", "a2.ts");
    expect(s.activePath).toBe("b.ts");
  });
});

describe("isMarkdownPath / defaultViewMode", () => {
  it("recognises markdown extensions case-insensitively", () => {
    for (const p of ["a.md", "A.MD", "b.mdx", "c.markdown", "docs/notes/x.md"]) {
      expect(isMarkdownPath(p), p).toBe(true);
    }
  });

  it("rejects non-markdown and extension-less paths", () => {
    for (const p of ["a.ts", "Makefile", "a.mdown", "a.md.txt", "", null, undefined]) {
      expect(isMarkdownPath(p as string), String(p)).toBe(false);
    }
  });

  it("does not treat a dotfile named .md as markdown", () => {
    // ".md" alone has no extension; treating it as markdown would render a dotfile.
    expect(isMarkdownPath(".md")).toBe(false);
  });

  it("opens markdown as preview and everything else as source", () => {
    expect(defaultViewMode("README.md")).toBe("preview");
    expect(defaultViewMode("a.ts")).toBe("source");
    expect(defaultViewMode(null)).toBe("source");
  });

  it("new markdown tabs start in preview, and the choice is per tab", () => {
    const s = openTab(emptyTabs, "README.md", "# hi");
    expect(findTab(s, "README.md")!.view).toBe("preview");

    const flipped = setTabView(s, "README.md", "source");
    expect(findTab(flipped, "README.md")!.view).toBe("source");

    // Opening the same file again keeps the flipped view (no reset on focus).
    const refocused = openTab(flipped, "README.md");
    expect(findTab(refocused, "README.md")!.view).toBe("source");
  });
});

describe("restoreTabs", () => {
  it("returns an empty strip when nothing was persisted", () => {
    expect(restoreTabs(undefined, null)).toEqual(emptyTabs);
    expect(restoreTabs([], "a.ts")).toEqual(emptyTabs);
  });

  it("restores order and the active tab", () => {
    const s = restoreTabs([{ path: "a.ts" }, { path: "b.ts" }], "a.ts");
    expect(s.tabs.map((t) => t.path)).toEqual(["a.ts", "b.ts"]);
    expect(s.activePath).toBe("a.ts");
  });

  it("restores a draft as dirty, including an emptied buffer", () => {
    const s = restoreTabs([{ path: "a.ts", draft: "" }], "a.ts");
    expect(findTab(s, "a.ts")).toMatchObject({ content: "", dirty: true });
  });

  it("falls back to the first tab when the persisted active path is gone", () => {
    const s = restoreTabs([{ path: "a.ts" }, { path: "b.ts" }], "gone.ts");
    expect(s.activePath).toBe("a.ts");
  });
});
