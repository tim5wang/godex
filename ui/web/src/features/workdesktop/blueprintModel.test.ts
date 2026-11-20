import { describe, expect, it } from "vitest";
import { buildBlueprint, cardStatusClass, moduleOf, shortLabel, toMermaidSource, workerStatusClass } from "./blueprintModel";
import type { TaskboardCard } from "../../lib/typesProduct";
import type { WorkDelegation, WorkSessionLink } from "../../lib/apiWorkContext";

// The blueprint exists to end the wall of text, so the tests are mostly about
// restraint: short labels, collapsed modules, honest status, no invented links.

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
  it("keeps a short title whole and clips a long one", () => {
    expect(shortLabel("发布回滚")).toBe("发布回滚");
    // The point of the blueprint: a long card title must NOT widen the box.
    const clipped = shortLabel("补齐发布回滚路径并跑通全部看板用例的完整验收流程");
    expect(clipped.length).toBeLessThanOrEqual(15);
    expect(clipped.endsWith("…")).toBe(true);
  });

  it("clips at a separator when that keeps more of the label, and not when it would waste it", () => {
    // A separator PAST the halfway point is worth cutting at: it avoids slicing mid-token
    // while keeping most of the allowed width.
    const late = shortLabel("补齐发布回滚路径 · 跑通看板用例", 14);
    expect(late).toBe("补齐发布回滚路径…");
    expect(late).not.toContain("跑通");

    // A separator BEFORE the halfway point is not: cutting there would throw away most of
    // the width the label is allowed, so the fuller label is the better answer.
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

describe("moduleOf", () => {
  it("collapses a path to one module box, so ten files are not ten nodes", () => {
    expect(moduleOf("internal/plugins/taskboard/ledger.go")).toBe("internal/plugins");
    expect(moduleOf("./ui/web/src/App.tsx")).toBe("ui/web");
    expect(moduleOf("internal/")).toBe("internal");
    expect(moduleOf("Makefile")).toBe("Makefile");
    expect(moduleOf("")).toBe("");
  });
});

describe("status mapping", () => {
  it("never paints a card awaiting acceptance as done or running", () => {
    // A card in review is waiting on a HUMAN. Painting it like done/running hides the
    // one state that needs the user, so it deliberately shares the blocked colour.
    expect(cardStatusClass("in_review")).toBe("gx-blocked");
    expect(cardStatusClass("done")).toBe("gx-completed");
    expect(cardStatusClass("in_progress")).toBe("gx-running");
    expect(cardStatusClass("todo")).toBe("gx-pending");
    expect(cardStatusClass("unknown_status")).toBe("gx-unknown");
  });

  it("reports a failed execution as failed even when the session is not running", () => {
    expect(workerStatusClass("failed", false)).toBe("gx-failed");
    expect(workerStatusClass("running", true)).toBe("gx-running");
    expect(workerStatusClass("completed", false)).toBe("gx-completed");
    expect(workerStatusClass(undefined, false)).toBe("gx-pending");
  });
});

describe("buildBlueprint", () => {
  it("draws the stream, its cards and the modules they touched", () => {
    const graph = buildBlueprint({
      streamTitle: "工作桌面完善",
      delegations: [
        delegation({ card: card({ id: "c1", status: "in_progress", observed_paths: ["internal/plugins/taskboard/ledger.go"] }) }),
        delegation({ id: "d2", card: card({ id: "c2", status: "done", touched_paths: ["internal/plugins/taskboard/x.go"] }) }),
      ],
      resources: [],
      sessions: [],
    });
    expect(graph.empty).toBe(false);
    expect(graph.nodes.filter((n) => n.kind === "card")).toHaveLength(2);
    // Two files under one directory collapse to ONE module box.
    expect(graph.nodes.filter((n) => n.kind === "module")).toHaveLength(1);
    // The stream label carries the progress readout, which is the one number worth
    // knowing before anything else.
    expect(graph.nodes[0]!.label).toContain("1/2");
    // A card in review/blocked must win the stream colour over "all done".
    expect(graph.nodes[0]!.statusClass).toBe("gx-running");
  });

  it("marks the stream blocked when any card is awaiting acceptance", () => {
    const graph = buildBlueprint({
      streamTitle: "s",
      delegations: [delegation({ card: card({ id: "c1", status: "in_review" }) })],
      resources: [], sessions: [],
    });
    expect(graph.nodes[0]!.statusClass).toBe("gx-blocked");
  });

  it("attaches a worker to the card it is executing, not to a guessed one", () => {
    const sessions: WorkSessionLink[] = [
      { id: "l1", session_id: "sess-1", topic: "跑验收", role: "worker", created_at: "" },
      { id: "l2", session_id: "sess-unlinked", topic: "无关会话", role: "worker", created_at: "" },
    ];
    const graph = buildBlueprint({
      streamTitle: "s",
      delegations: [delegation({
        card: card({
          id: "c1", status: "in_progress",
          executions: [{ id: "e1", session_id: "sess-1", status: "running", started_at: "" }],
        }),
      })],
      resources: [], sessions,
    });
    const workers = graph.nodes.filter((n) => n.kind === "worker");
    expect(workers).toHaveLength(2);
    const cardNode = graph.nodes.find((n) => n.kind === "card")!;
    const streamNode = graph.nodes[0]!;
    // Known owner: worker -> that card.
    expect(graph.edges).toContainEqual({ from: workers[0]!.id, to: cardNode.id, kind: "executes" });
    // Unknown owner: attach to the stream rather than inventing a card it may not be on.
    expect(graph.edges).toContainEqual({ from: workers[1]!.id, to: streamNode.id, kind: "executes" });
  });

  it("caps how much it draws so the map stays a map", () => {
    const many = Array.from({ length: 20 }, (_, i) => delegation({
      id: `d${i}`,
      card: card({ id: `c${i}`, status: "todo", touched_paths: [`m${i}/file.go`] }),
    }));
    const graph = buildBlueprint({ streamTitle: "s", delegations: many, resources: [], sessions: [] });
    expect(graph.nodes.filter((n) => n.kind === "card").length).toBeLessThanOrEqual(8);
    expect(graph.nodes.filter((n) => n.kind === "module").length).toBeLessThanOrEqual(6);
  });

  it("says nothing is there when nothing is delegated, instead of drawing an empty frame", () => {
    const bare = buildBlueprint({ streamTitle: "s", delegations: [], resources: [], sessions: [] });
    expect(bare.empty).toBe(true);
    // With next actions it still shows something useful rather than a blank canvas.
    const planned = buildBlueprint({
      streamTitle: "s", delegations: [], resources: [], sessions: [],
      nextActions: ["固定权重对比参数", "补验收清单"],
    });
    expect(planned.empty).toBe(false);
    expect(planned.nodes.filter((n) => n.kind === "card")).toHaveLength(2);
  });

  it("ignores a delegation whose card is gone rather than drawing a ghost", () => {
    const graph = buildBlueprint({
      streamTitle: "s",
      delegations: [delegation({ card: null })],
      resources: [], sessions: [], nextActions: ["x"],
    });
    // No phantom card; the planned action stands in for it.
    expect(graph.nodes.filter((n) => n.kind === "card")).toHaveLength(1);
    expect(graph.nodes.some((n) => n.refId === "card-1" && n.kind === "card")).toBe(false);
  });
});

describe("toMermaidSource", () => {
  it("emits flowchart with :::class, never classDef (which would pin colours inline)", () => {
    const source = toMermaidSource(
      [{ id: "p", kind: "stream", refId: "", label: "s 1/1", statusClass: "gx-running", title: "s" }],
      [],
    );
    expect(source.split("\n")[0]).toBe("flowchart LR");
    expect(source).toContain('p["s 1/1"]:::gx-running');
    // classDef would write fill/stroke into an inline style and outrank the theme CSS
    // (and a styleless classDef is a syntax error in Pele).
    expect(source).not.toContain("classDef");
  });

  it("escapes quotes and newlines so a title cannot break the diagram syntax", () => {
    const source = toMermaidSource(
      [{ id: "p", kind: "stream", refId: "", label: 'a"b\nc', statusClass: "gx-pending", title: "" }],
      [],
    );
    expect(source).toContain('p["a b c"]:::gx-pending');
  });
});
