import { describe, expect, it } from "vitest";
import {
  buildArchitecture,
  cardStatusClass,
  isActiveTask,
  moduleSegments,
  rollupStatusClass,
  shortLabel,
  toMermaidSource,
  workerStatusClass,
} from "./blueprintModel";
import type { TaskboardCard } from "../../lib/typesProduct";
import type { WorkDelegation, WorkSessionLink } from "../../lib/apiWorkContext";

// The blueprint draws ARCHITECTURE first and work second, so the tests are mostly about
// that ordering: the skeleton must be stable, the work must fold onto it, and detail must
// come from a click rather than from the canvas.

function card(overrides: Partial<TaskboardCard>): TaskboardCard {
  return {
    id: "card-1", project_id: "p1", title: "t", urgency: "normal", status: "todo",
    version: 1, created_by: "u", updated_by: "u", created_at: "", updated_at: "",
    ...overrides,
  } as TaskboardCard;
}

function delegation(overrides: Partial<WorkDelegation> & { card?: TaskboardCard | null }): WorkDelegation {
  return {
    id: "d1", request_id: "r1", card_id: overrides.card?.id ?? "card-1", project_id: "p1",
    title: "委派任务", pack: "", state: "reserved", created_at: "",
    ...overrides,
  } as WorkDelegation;
}

describe("shortLabel", () => {
  it("keeps a short label whole and clips a long one", () => {
    expect(shortLabel("回滚")).toBe("回滚");
    // A long module or title must not widen a box: the map is scanned by position.
    const clipped = shortLabel("补齐发布回滚路径并跑通全部看板用例的完整验收流程");
    expect(clipped.length).toBeLessThanOrEqual(15);
    expect(clipped.endsWith("…")).toBe(true);
  });

  it("clips at a separator only when that keeps most of the allowed width", () => {
    const late = shortLabel("补齐发布回滚路径 · 跑通看板用例", 14);
    expect(late).toBe("补齐发布回滚路径…");
    const early = shortLabel("工作桌面 · 长期维护与持续演进", 14);
    expect(early.endsWith("…")).toBe(true);
    expect(early.length).toBeGreaterThan("工作桌面 ·…".length);
  });

  it("collapses whitespace and tolerates empty input", () => {
    expect(shortLabel("  a   b  ")).toBe("a b");
    expect(shortLabel("")).toBe("");
    expect(shortLabel(undefined as unknown as string)).toBe("");
  });
});

describe("moduleSegments", () => {
  it("yields the two levels the map navigates by", () => {
    // One level is too coarse ("internal" holds everything); three is a package path
    // nobody navigates by.
    expect(moduleSegments("ui/web/src/App.tsx")).toEqual(["ui", "ui/web"]);
    expect(moduleSegments("internal/plugins/taskboard/ledger.go")).toEqual(["internal", "internal/plugins"]);
    expect(moduleSegments("./docs/a.md")).toEqual(["docs"]);
    expect(moduleSegments("Makefile")).toEqual(["Makefile"]);
    expect(moduleSegments("")).toEqual([]);
    expect(moduleSegments("internal/")).toEqual(["internal"]);
  });
});

describe("status mapping", () => {
  it("paints a card awaiting acceptance as blocked, never as done or running", () => {
    // The card is waiting on a HUMAN; painting it like finished work hides the only state
    // that needs the user.
    expect(cardStatusClass("in_review")).toBe("gx-blocked");
    expect(cardStatusClass("done")).toBe("gx-completed");
    expect(cardStatusClass("in_progress")).toBe("gx-running");
    expect(cardStatusClass("todo")).toBe("gx-pending");
    expect(cardStatusClass("weird")).toBe("gx-unknown");
  });

  it("rolls a box's colour up by who is waiting, not by how many", () => {
    // One card awaiting acceptance outranks any number of running ones.
    expect(rollupStatusClass(["in_progress", "in_progress", "in_review"])).toBe("gx-blocked");
    expect(rollupStatusClass(["todo", "in_progress"])).toBe("gx-running");
    expect(rollupStatusClass(["done", "done"])).toBe("gx-completed");
    expect(rollupStatusClass(["todo", "done"])).toBe("gx-pending");
    // No work is muted, not "pending": pending would imply queued work that is not there.
    expect(rollupStatusClass([])).toBe("gx-idle");
  });

  it("counts only in-progress and in-review as active", () => {
    expect(isActiveTask("in_progress")).toBe(true);
    expect(isActiveTask("in_review")).toBe(true);
    expect(isActiveTask("done")).toBe(false);
    expect(isActiveTask("todo")).toBe(false);
    expect(isActiveTask(undefined)).toBe(false);
  });

  it("reports a failed execution as failed even when the session is not running", () => {
    expect(workerStatusClass("failed", false)).toBe("gx-failed");
    expect(workerStatusClass("running", true)).toBe("gx-running");
    expect(workerStatusClass("completed", false)).toBe("gx-completed");
    expect(workerStatusClass(undefined, false)).toBe("gx-pending");
  });
});

describe("buildArchitecture", () => {
  it("draws the module skeleton from reported paths, with the root above it", () => {
    const graph = buildArchitecture({
      streamTitle: "工作桌面完善",
      delegations: [
        delegation({ card: card({ id: "c1", status: "in_progress", observed_paths: ["internal/plugins/taskboard/ledger.go"] }) }),
        delegation({ id: "d2", card: card({ id: "c2", status: "done", touched_paths: ["ui/web/src/App.tsx"] }) }),
      ],
      sessions: [],
    });
    expect(graph.empty).toBe(false);
    const root = graph.nodes.find((node) => node.kind === "root")!;
    expect(root.label).toContain("2");
    // Two top-level modules (internal, ui) and their two submodules are all on the map.
    const modules = graph.nodes.filter((node) => node.kind === "module");
    expect(modules.map((node) => node.path).sort()).toEqual(["internal", "ui"]);
    const subs = graph.nodes.filter((node) => node.kind === "submodule").map((node) => node.path).sort();
    expect(subs).toEqual(["internal/plugins", "ui/web"]);
    // Everything hangs off the root by `contains`.
    expect(graph.edges.every((edge) => edge.kind === "contains")).toBe(true);
    expect(graph.edges.filter((edge) => edge.from === root.id).map((edge) => edge.to)).toHaveLength(modules.length);
  });

  it("keeps the skeleton stable when the work changes, and only recolours it", () => {
    // The whole point of architecture-first: a card changing state must not move a box.
    const paths = { observed_paths: ["internal/plugins/taskboard/ledger.go"] };
    const before = buildArchitecture({
      streamTitle: "s",
      delegations: [delegation({ card: card({ id: "c1", status: "in_progress", ...paths }) })],
      sessions: [],
    });
    const after = buildArchitecture({
      streamTitle: "s",
      delegations: [delegation({ card: card({ id: "c1", status: "in_review", ...paths }) })],
      sessions: [],
    });
    expect(after.nodes.map((node) => node.path)).toEqual(before.nodes.map((node) => node.path));
    const beforeInternal = before.nodes.find((node) => node.path === "internal")!;
    const afterInternal = after.nodes.find((node) => node.path === "internal")!;
    expect(beforeInternal.statusClass).toBe("gx-running");
    expect(afterInternal.statusClass).toBe("gx-blocked");
  });

  it("gives each module a workload, and a parent's workload includes its submodules", () => {
    const graph = buildArchitecture({
      streamTitle: "s",
      delegations: [
        delegation({ card: card({ id: "c1", status: "in_progress", observed_paths: ["internal/plugins/x.go"] }) }),
        delegation({ id: "d2", card: card({ id: "c2", status: "todo", observed_paths: ["internal/core/y.go"] }) }),
      ],
      sessions: [],
    });
    // Clicking the submodule shows only its own task.
    expect(graph.workload["internal/plugins"]!.tasks.map((task) => task.cardId)).toEqual(["c1"]);
    // Clicking the parent must not show an empty panel: its work lives one level down.
    expect(graph.workload["internal"]!.tasks.map((task) => task.cardId).sort()).toEqual(["c1", "c2"]);
    // The root panel is the whole project.
    expect(graph.workload[""]!.tasks).toHaveLength(2);
  });

  it("puts work with no reported paths in one honest box instead of dropping it", () => {
    const graph = buildArchitecture({
      streamTitle: "s",
      delegations: [delegation({ card: card({ id: "c1", status: "todo" }) })],
      sessions: [],
    });
    // A task with no paths is a recording gap, not a task that does not exist.
    const unclassified = graph.nodes.find((node) => node.path === "?");
    expect(unclassified).toBeDefined();
    expect(graph.workload["?"]!.tasks.map((task) => task.cardId)).toEqual(["c1"]);
    // And it still hangs off the architecture, so nothing floats unconnected.
    expect(graph.edges.some((edge) => edge.to === unclassified!.id)).toBe(true);
  });

  it("attaches a worker to every module its card touches, deepest first", () => {
    const sessions: WorkSessionLink[] = [
      { id: "l1", session_id: "sess-1", topic: "跑验收", role: "worker", created_at: "" },
    ];
    const graph = buildArchitecture({
      streamTitle: "s",
      delegations: [delegation({
        card: card({
          id: "c1", status: "in_progress",
          observed_paths: ["internal/plugins/taskboard/ledger.go"],
          executions: [{ id: "e1", session_id: "sess-1", status: "running", started_at: "" }],
        }),
      })],
      sessions,
    });
    // Both zoom levels show it, because the two panels ARE different zoom levels.
    expect(graph.workload["internal/plugins"]!.workers.map((worker) => worker.sessionId)).toEqual(["sess-1"]);
    expect(graph.workload["internal"]!.workers.map((worker) => worker.sessionId)).toEqual(["sess-1"]);
    expect(graph.workload[""]!.workers.map((worker) => worker.sessionId)).toEqual(["sess-1"]);
    expect(graph.workload["internal/plugins"]!.workers[0]!.statusClass).toBe("gx-running");
  });

  it("caps the map so a large repo stays readable", () => {
    const many = Array.from({ length: 30 }, (_, i) => delegation({
      id: `d${i}`,
      card: card({ id: `c${i}`, status: "todo", observed_paths: [`mod${i}/pkg/leaf${i}.go`] }),
    }));
    const graph = buildArchitecture({ streamTitle: "s", delegations: many, sessions: [] });
    expect(graph.nodes.filter((node) => node.kind === "module").length).toBeLessThanOrEqual(8);
  });

  it("says there is nothing to draw when there is no work and no plan", () => {
    const bare = buildArchitecture({ streamTitle: "s", delegations: [], sessions: [] });
    expect(bare.empty).toBe(true);
    expect(bare.source).toBe("");
    // With next actions it draws them rather than an empty frame.
    const planned = buildArchitecture({
      streamTitle: "s", delegations: [], sessions: [], nextActions: ["固定权重对比参数"],
    });
    expect(planned.empty).toBe(false);
    expect(planned.nodes.some((node) => node.path.startsWith("plan/"))).toBe(true);
  });

  it("ignores a delegation whose card is gone rather than drawing a ghost", () => {
    const graph = buildArchitecture({
      streamTitle: "s",
      delegations: [delegation({ card: null })],
      sessions: [], nextActions: ["x"],
    });
    expect(graph.workload[""]?.tasks ?? []).toHaveLength(0);
    expect(graph.nodes.some((node) => node.path === "?")).toBe(false);
  });
});

describe("toMermaidSource", () => {
  it("reads top-down and uses :::class, never classDef", () => {
    const source = toMermaidSource(
      [{ id: "arch", kind: "root", path: "", label: "s ·1", statusClass: "gx-running", title: "s", taskCount: 1, activeCount: 1 }],
      [],
    );
    // TB because an architecture reads as a hierarchy and the dock is a tall column.
    expect(source.split("\n")[0]).toBe("flowchart TB");
    expect(source).toContain('arch["s ·1"]:::gx-running');
    // classDef would write fill/stroke inline and outrank the theme CSS (and a styleless
    // classDef is a syntax error in Pele).
    expect(source).not.toContain("classDef");
  });

  it("escapes quotes and newlines so a title cannot break the syntax", () => {
    const source = toMermaidSource(
      [{ id: "arch", kind: "root", path: "", label: 'a"b\nc', statusClass: "gx-idle", title: "", taskCount: 0, activeCount: 0 }],
      [],
    );
    expect(source).toContain('arch["a b c"]:::gx-idle');
  });
});
