import { describe, expect, it } from "vitest";
import {
  ARCH_LIMITS,
  blankRow,
  depthOf,
  joinPaths,
  rowsFromArchitecture,
  rowsToNodes,
  splitPaths,
  validateRows,
  type ArchitectureRow,
} from "./architectureDraft";

// The editor's rules MIRROR the Go validation in internal/core/workcontext/architecture.go.
// They are duplicated at a language boundary on purpose: the point is to refuse a bad tree
// before a round trip, so a user who renames two nodes to the same id is told WHICH two
// instead of having to read a 400.

function row(overrides: Partial<ArchitectureRow>): ArchitectureRow {
  return { key: overrides.id ?? "k", id: "n1", name: "节点", kind: "module", parentId: "", pathsText: "", note: "", ...overrides };
}

describe("path text parsing", () => {
  it("accepts newlines and commas, and normalizes separators", () => {
    expect(splitPaths("internal/core\nui/web")).toEqual(["internal/core", "ui/web"]);
    expect(splitPaths("internal/core, ui/web")).toEqual(["internal/core", "ui/web"]);
    // Trailing slashes and a leading ./ are noise the author should not have to clean up.
    expect(splitPaths("./internal/core/")).toEqual(["internal/core"]);
    expect(splitPaths("  \n , ")).toEqual([]);
  });

  it("round-trips through the editor without changing anything", () => {
    const paths = ["internal/core", "ui/web"];
    expect(splitPaths(joinPaths(paths))).toEqual(paths);
    expect(joinPaths(undefined)).toBe("");
  });
});

describe("rowsFromArchitecture", () => {
  it("preserves author order and turns paths into an editable field", () => {
    const rows = rowsFromArchitecture({
      revision: 2,
      updated_at: "",
      nodes: [
        { id: "ui", name: "前端", kind: "layer", parent_id: "", paths: ["ui/web"], note: "" },
        { id: "core", name: "内核", kind: "module", parent_id: "", paths: ["internal"], note: "备注" },
      ],
    });
    expect(rows.map((item) => item.id)).toEqual(["ui", "core"]);
    expect(rows[0]!.pathsText).toBe("ui/web");
    expect(rows[1]!.note).toBe("备注");
  });

  it("treats a missing document as an empty draft rather than throwing", () => {
    expect(rowsFromArchitecture(undefined)).toEqual([]);
    expect(rowsFromArchitecture(null)).toEqual([]);
  });

  it("gives a blank row an id that cannot collide with the next one", () => {
    const first = blankRow();
    const second = blankRow();
    expect(first.id).not.toBe(second.id);
    expect(first.parentId).toBe("");
    expect(blankRow("core").parentId).toBe("core");
  });
});

describe("depthOf", () => {
  it("counts ancestors and is cycle-safe", () => {
    const rows = [row({ id: "a" }), row({ id: "b", parentId: "a" }), row({ id: "c", parentId: "b" })];
    expect(depthOf(rows, "a")).toBe(0);
    expect(depthOf(rows, "c")).toBe(2);
    // A cycle must terminate: the editor renders this while the user is mid-edit.
    const cyclic = [row({ id: "x", parentId: "y" }), row({ id: "y", parentId: "x" })];
    expect(depthOf(cyclic, "x")).toBeGreaterThanOrEqual(1);
  });
});

describe("validateRows", () => {
  it("accepts a well-formed tree", () => {
    const rows = [
      row({ id: "core", name: "内核", pathsText: "internal" }),
      row({ id: "plugins", name: "插件", parentId: "core", pathsText: "internal/plugins" }),
    ];
    expect(validateRows(rows)).toEqual([]);
    expect(rowsToNodes(rows)).toEqual([
      { id: "core", name: "内核", kind: "module", parent_id: "", paths: ["internal"], note: "" },
      { id: "plugins", name: "插件", kind: "module", parent_id: "core", paths: ["internal/plugins"], note: "" },
    ]);
  });

  it("reports duplicates, missing parents and cycles — all of them at once", () => {
    // One error per attempt turns fixing a tree into a guessing game, so the list is complete.
    const rows = [
      row({ id: "dup", name: "A" }),
      row({ id: "dup", name: "B" }),
      row({ id: "orphan", name: "C", parentId: "ghost" }),
      row({ id: "x", name: "D", parentId: "y" }),
      row({ id: "y", name: "E", parentId: "x" }),
    ];
    const messages = validateRows(rows).map((issue) => issue.message).join(" | ");
    expect(messages).toContain("重复");
    expect(messages).toContain("不存在");
    expect(messages).toContain("成环");
  });

  it("refuses an empty name, an empty id and an unknown kind", () => {
    const rows = [
      row({ id: "", name: "A" }),
      row({ id: "b", name: "   " }),
      row({ id: "c", name: "C", kind: "nonsense" }),
    ];
    const messages = validateRows(rows).map((issue) => issue.message).join(" | ");
    expect(messages).toContain("缺少节点 id");
    expect(messages).toContain("缺少名称");
    expect(messages).toContain("未知类型");
  });

  it("enforces the same caps the backend enforces", () => {
    const tooMany = Array.from({ length: ARCH_LIMITS.nodes + 1 }, (_, i) => row({ id: `n${i}`, name: `n${i}` }));
    expect(validateRows(tooMany).some((issue) => issue.message.includes("最多"))).toBe(true);

    const deep = [
      row({ id: "d0", name: "d0" }),
      row({ id: "d1", name: "d1", parentId: "d0" }),
      row({ id: "d2", name: "d2", parentId: "d1" }),
      row({ id: "d3", name: "d3", parentId: "d2" }),
      row({ id: "d4", name: "d4", parentId: "d3" }),
      row({ id: "d5", name: "d5", parentId: "d4" }),
    ];
    expect(validateRows(deep).some((issue) => issue.message.includes("嵌套"))).toBe(true);

    const longName = [row({ id: "a", name: "x".repeat(ARCH_LIMITS.name + 1) })];
    expect(validateRows(longName).some((issue) => issue.message.includes("字符"))).toBe(true);
  });

  it("marks WHICH row is wrong, so the editor can point at the cell", () => {
    const rows = [row({ id: "ok", name: "fine" }), row({ id: "ok", name: "dup" })];
    const issues = validateRows(rows);
    expect(issues.some((issue) => issue.row === 1)).toBe(true);
  });

  it("refuses to convert an invalid draft, so a save can never send what validation rejected", () => {
    expect(rowsToNodes([row({ id: "", name: "" })])).toBeNull();
  });
});
