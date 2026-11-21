import { describe, expect, it } from "vitest";
import {
  architectureFromDerived,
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
      [{ id: "arch", kind: "root", path: "", parentPath: "", name: "s", label: "s ·1", statusClass: "gx-running", title: "s", taskCount: 1, activeCount: 1 }],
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
      [{ id: "arch", kind: "root", path: "", parentPath: "", name: "s", label: 'a"b\nc', statusClass: "gx-idle", title: "", taskCount: 0, activeCount: 0 }],
      [],
    );
    expect(source).toContain('arch["a b c"]:::gx-idle');
  });
});

// A DECLARED architecture is the whole point of this feature: the frame is authored, so it
// shows modules nobody has worked on yet and does not move when the backlog does. These
// tests pin that it wins over the derived skeleton, that work still folds onto it by path
// claim, and that the derived map can be frozen into it.
describe("declared architecture", () => {
  const declared = {
    revision: 3,
    updated_at: "2026-11-21T00:00:00Z",
    nodes: [
      { id: "ui", name: "前端", kind: "module", parent_id: "", paths: ["ui"], note: "" },
      { id: "core", name: "内核", kind: "module", parent_id: "", paths: ["internal"], note: "" },
      { id: "plugins", name: "插件层", kind: "module", parent_id: "core", paths: ["internal/plugins"], note: "" },
    ],
  };

  it("draws the authored tree even for modules with no work at all", () => {
    // `ui` has no task anywhere near it. A derived skeleton would simply omit it; an
    // authored one draws it, because the structure of the project is not a function of
    // which parts happen to be busy.
    const graph = buildArchitecture({
      streamTitle: "s",
      delegations: [delegation({ card: card({ id: "c1", status: "in_progress", observed_paths: ["internal/plugins/x.go"] }) })],
      sessions: [],
      architecture: declared,
    });
    expect(graph.origin).toBe("declared");
    // In declared mode the box key is the AUTHORED id, so the fixture's ids are the keys.
    const byPath = new Map(graph.nodes.map((node) => [node.path, node]));
    expect(byPath.has("ui")).toBe(true);
    expect(byPath.get("ui")!.taskCount).toBe(0);
    expect(byPath.get("ui")!.statusClass).toBe("gx-idle");
    // The name is what a reader sees: printing the key would show "plugins".
    expect(byPath.get("ui")!.name).toBe("前端");
    expect(byPath.get("plugins")!.name).toBe("插件层");
    // And the node that DOES own the work is not empty.
    expect(byPath.get("plugins")!.taskCount).toBe(1);
  });

  it("files a task under the DEEPEST matching claim, not the broadest", () => {
    const graph = buildArchitecture({
      streamTitle: "s",
      delegations: [delegation({ card: card({ id: "c1", status: "in_progress", observed_paths: ["internal/plugins/taskboard/x.go"] }) })],
      sessions: [],
      architecture: declared,
    });
    // Both "core" and "plugins" claim the path, but the plugin task belongs in the narrower box.
    expect(graph.workload["plugins"]!.tasks.map((task) => task.cardId)).toEqual(["c1"]);
    // The parent still shows it: clicking a layer must not read as empty.
    expect(graph.workload["core"]!.tasks.map((task) => task.cardId)).toEqual(["c1"]);
    // The unrelated module claims nothing.
    expect(graph.workload["ui"]?.tasks ?? []).toEqual([]);
  });

  it("keeps the frame identical when only the work changes", () => {
    const paths = { observed_paths: ["internal/plugins/x.go"] };
    const before = buildArchitecture({
      streamTitle: "s",
      delegations: [delegation({ card: card({ id: "c1", status: "in_progress", ...paths }) })],
      sessions: [], architecture: declared,
    });
    const after = buildArchitecture({
      streamTitle: "s",
      delegations: [delegation({ card: card({ id: "c1", status: "in_review", ...paths }) })],
      sessions: [], architecture: declared,
    });
    // Same boxes, same order: only the colour may differ. This is the property a derived
    // skeleton cannot offer.
    expect(after.nodes.map((node) => node.path)).toEqual(before.nodes.map((node) => node.path));
    // The EDGES are the frame, and they must not move either.
    expect(after.edges).toEqual(before.edges);
    // The source string necessarily differs: it carries the status class, which is the thing
    // that just changed. Asserting byte-equality here would have asserted "nothing updates".
    expect(after.source).not.toBe(before.source);
    expect(after.nodes.find((node) => node.path === "core")!.statusClass).toBe("gx-blocked");
  });

  it("puts work that matches no declared claim into the unclassified box", () => {
    const graph = buildArchitecture({
      streamTitle: "s",
      delegations: [delegation({ card: card({ id: "c1", status: "todo", observed_paths: ["scripts/build.sh"] }) })],
      sessions: [],
      architecture: declared,
    });
    // Not silently dropped, and not forced into a module it does not belong to.
    expect(graph.workload["?"]!.tasks.map((task) => task.cardId)).toEqual(["c1"]);
  });

  it("freezes a derived skeleton into a declared document that keeps the same boxes", () => {
    const derived = buildArchitecture({
      streamTitle: "s",
      delegations: [
        delegation({ card: card({ id: "c1", status: "in_progress", observed_paths: ["internal/plugins/x.go"] }) }),
        delegation({ id: "d2", card: card({ id: "c2", status: "todo", observed_paths: ["ui/web/src/App.tsx"] }) }),
      ],
      sessions: [],
    });
    expect(derived.origin).toBe("derived");

    const frozen = architectureFromDerived(derived);
    // Roots and the pending-action boxes are not structure, so they must not be frozen in.
    expect(frozen.nodes.some((node) => node.paths.some((path) => path.startsWith("plan/")))).toBe(false);
    expect(frozen.nodes.map((node) => node.paths[0]).sort()).toEqual(["internal", "internal/plugins", "ui", "ui/web"]);
    // A submodule is reparented onto its top-level module, so the tree stays drawable.
    const plugins = frozen.nodes.find((node) => node.paths[0] === "internal/plugins")!;
    const core = frozen.nodes.find((node) => node.paths[0] === "internal")!;
    expect(plugins.parent_id).toBe(core.id);

    // Re-drawing from the frozen document yields the SAME module boxes: the freeze is
    // lossless for structure, which is what makes it safe to switch modes.
    const redrawn = buildArchitecture({
      streamTitle: "s",
      delegations: [
        delegation({ card: card({ id: "c1", status: "in_progress", observed_paths: ["internal/plugins/x.go"] }) }),
        delegation({ id: "d2", card: card({ id: "c2", status: "todo", observed_paths: ["ui/web/src/App.tsx"] }) }),
      ],
      sessions: [],
      architecture: frozen,
    });
    expect(redrawn.origin).toBe("declared");
    const drawnPaths = redrawn.nodes.filter((node) => node.kind !== "root").map((node) => node.path).sort();
    expect(drawnPaths).toEqual(["internal", "internal/plugins", "ui", "ui/web"]);
    // And the work still lands on the same boxes after the switch.
    expect(redrawn.workload["internal/plugins"]!.tasks.map((task) => task.cardId)).toEqual(["c1"]);
  });
});
