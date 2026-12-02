import { describe, expect, it } from "vitest";
import { buildBlueprint, clip, flowState, neighbourhood, nodeLabel, rollup, taskState } from "./blueprintModel";
import type { WorkArchitecture, WorkDelegation, WorkSessionLink } from "../../lib/apiWorkContext";

const node = (id: string, name: string, extra: Partial<WorkArchitecture["nodes"][number]> = {}) => ({
  id, name, kind: "module", parent_id: "", paths: [], note: "", ...extra,
});

/** entry layer (api, tui) → core → store, with one external dependency off to the side. */
function architecture(progress?: WorkArchitecture["progress"]): WorkArchitecture {
  return {
    nodes: [
      node("entry", "入口层", { kind: "layer" }),
      node("api", "HTTP API", { parent_id: "entry", paths: ["internal/runtime/httpapi"] }),
      node("tui", "TUI", { parent_id: "entry", paths: ["internal/tui"] }),
      node("core", "会话运行时", { kind: "service", paths: ["internal/core"], note: "一轮对话的调度" }),
      node("db", "存储", { kind: "store", paths: ["internal/core/workcontext"] }),
      node("llm", "模型供应商", { kind: "external" }),
    ],
    edges: [
      { from: "api", to: "core", label: "请求" },
      { from: "tui", to: "core" },
      { from: "core", to: "db", label: "写入" },
      { from: "core", to: "llm", label: "调用" },
    ],
    revision: 3,
    updated_at: "",
    progress,
  };
}

function delegation(cardId: string, status: string, paths: string[], sessionId?: string): WorkDelegation {
  return {
    id: `del-${cardId}`, title: `任务 ${cardId}`,
    card: { id: cardId, title: `任务 ${cardId}`, status, observed_paths: paths, executions: sessionId ? [{ session_id: sessionId, status: "running" }] : [] },
  } as unknown as WorkDelegation;
}

describe("buildBlueprint", () => {
  it("is empty without a declared architecture, and derives nothing from the backlog", () => {
    // A skeleton guessed from the paths today's cards touch is a picture of the backlog. Even
    // with work in flight the model must ask for a real architecture instead of inventing one.
    const blueprint = buildBlueprint({ delegations: [delegation("c1", "in_progress", ["internal/core/x.go"])] });
    expect(blueprint.empty).toBe(true);
    expect(blueprint.source).toBe("");
    expect(blueprint.nodes).toHaveLength(0);
  });

  it("draws containment as frames and only declared flows as arrows", () => {
    const blueprint = buildBlueprint({ architecture: architecture() });
    const lines = blueprint.source.split("\n");
    expect(lines[0]).toBe("flowchart TB");
    // The layer is a subgraph holding its two children — not a box with two arrows to them,
    // which is the outline-in-a-diagram this replaced.
    const open = lines.findIndex((line) => line.includes('subgraph n0["入口层"]'));
    const close = lines.indexOf("  end");
    expect(open).toBeGreaterThan(0);
    expect(lines.slice(open + 1, close).map((line) => line.trim().slice(0, 2))).toEqual(["n1", "n2"]);
    // Exactly the four declared flows, labels on the ones that have one.
    expect(lines.filter((line) => line.includes("-->"))).toEqual([
      "  n1 -->|请求| n3",
      "  n2 --> n3",
      "  n3 -->|写入| n4",
      "  n3 -->|调用| n5",
    ]);
    // Kind picks the shape: a store is a cylinder, an external system a stadium.
    expect(blueprint.source).toContain('n4[("存储")]');
    expect(blueprint.source).toContain('n5(["模型供应商"])');
    expect(blueprint.edges[0]!.domId).toBe("L_n1_n3_0");
  });

  it("honours the requested direction", () => {
    expect(buildBlueprint({ architecture: architecture(), direction: "LR" }).source.startsWith("flowchart LR")).toBe(true);
  });

  it("paints an explicit mark, and puts a live note on the box", () => {
    const blueprint = buildBlueprint({
      architecture: architecture({
        nodes: {
          api: { status: "done", note: "路由已上线", updated_at: "t" },
          core: { status: "active", note: "接入流式输出", updated_at: "t" },
          db: { status: "blocked", note: "等迁移窗口", updated_at: "t" },
        },
      }),
    });
    const byId = new Map(blueprint.nodes.map((item) => [item.id, item]));
    expect(byId.get("api")).toMatchObject({ status: "done", marked: true });
    // A finished box needs no second line; a live or stuck one says what is happening.
    expect(nodeLabel(byId.get("api")!)).toBe("✓ HTTP API");
    expect(nodeLabel(byId.get("core")!)).toBe("● 会话运行时<br/>接入流式输出");
    expect(nodeLabel(byId.get("db")!)).toBe("! 存储<br/>等迁移窗口");
    expect(blueprint.source).toContain(":::gx-completed");
    expect(blueprint.source).toContain(":::gx-running");
    expect(blueprint.source).toContain(":::gx-failed");
  });

  it("reads an unmarked box off the cards whose paths it claims, deepest claim first", () => {
    const blueprint = buildBlueprint({
      architecture: architecture(),
      delegations: [
        // Under both `internal/core` and `internal/core/workcontext`: the narrower box wins.
        delegation("c1", "in_review", ["internal/core/workcontext/store.go"]),
        delegation("c2", "in_progress", ["internal/core/agent.go"], "s1"),
        delegation("c3", "todo", ["docs/readme.md"]),
      ],
      sessions: [{ id: "l1", session_id: "s1", topic: "接入流式", role: "worker" } as WorkSessionLink],
    });
    const byId = new Map(blueprint.nodes.map((item) => [item.id, item]));
    expect(byId.get("db")).toMatchObject({ status: "review", marked: false });
    expect(byId.get("db")!.tasks.map((task) => task.cardId)).toEqual(["c1"]);
    expect(byId.get("core")!.status).toBe("active");
    expect(byId.get("core")!.workers).toEqual([{ sessionId: "s1", topic: "接入流式", running: true }]);
    // No node claims docs/: the card is reported, never drawn as an invented box.
    expect(blueprint.unclaimed.map((task) => task.cardId)).toEqual(["c3"]);
    expect(blueprint.nodes).toHaveLength(6);
  });

  it("lets a mark override what the cards say", () => {
    const blueprint = buildBlueprint({
      architecture: architecture({ nodes: { core: { status: "done", updated_at: "t" } } }),
      delegations: [delegation("c2", "in_progress", ["internal/core/agent.go"])],
    });
    expect(blueprint.nodes.find((item) => item.id === "core")).toMatchObject({ status: "done", marked: true });
  });

  it("rolls a frame up from its children and counts only leaves", () => {
    const blueprint = buildBlueprint({
      architecture: architecture({
        nodes: {
          api: { status: "done", updated_at: "t" },
          tui: { status: "active", updated_at: "t" },
          core: { status: "done", updated_at: "t" },
        },
      }),
    });
    expect(blueprint.nodes.find((item) => item.id === "entry")).toMatchObject({ group: true, status: "active", marked: false });
    // Five leaves (the frame is not a unit of work): two done, one active, two unmarked.
    expect(blueprint.summary).toMatchObject({ total: 5, percent: 40 });
    expect(blueprint.summary.counts).toMatchObject({ done: 2, active: 1, none: 2 });
  });

  it("derives an arrow's state from its ends unless the arrow itself is marked", () => {
    const blueprint = buildBlueprint({
      architecture: architecture({
        nodes: {
          api: { status: "done", updated_at: "t" },
          core: { status: "done", updated_at: "t" },
          db: { status: "active", updated_at: "t" },
          llm: { status: "planned", updated_at: "t" },
        },
        edges: { "tui->core": { status: "blocked", note: "协议未定", updated_at: "t" } },
      }),
    });
    const state = (from: string, to: string) => blueprint.edges.find((edge) => edge.from === from && edge.to === to)!.status;
    expect(state("api", "core")).toBe("done");
    expect(state("core", "db")).toBe("active");
    expect(state("core", "llm")).toBe("planned");
    expect(state("tui", "core")).toBe("blocked");
  });

  it("drops an edge whose end is not declared instead of drawing a dangling arrow", () => {
    const doc = architecture();
    doc.edges!.push({ from: "core", to: "ghost" });
    expect(buildBlueprint({ architecture: doc }).edges).toHaveLength(4);
  });

  it("keeps quotes and markup out of the diagram source", () => {
    const doc: WorkArchitecture = { nodes: [node("a", 'x"y<b>z'), node("b", "B")], edges: [{ from: "a", to: "b", label: 'p|"q' }], revision: 1, updated_at: "" };
    const { source } = buildBlueprint({ architecture: doc });
    expect(source).toContain('n0["x y b z"]');
    expect(source).not.toContain('"q');
  });
});

describe("state helpers", () => {
  it("maps card statuses, keeping awaiting-acceptance apart from running", () => {
    expect(taskState("in_progress")).toBe("active");
    expect(taskState("in_review")).toBe("review");
    expect(taskState("done")).toBe("done");
    expect(taskState("backlog")).toBe("planned");
    expect(taskState(undefined)).toBe("none");
  });

  it("rolls up by who is waiting, not by count", () => {
    expect(rollup([])).toBe("none");
    expect(rollup(["none", "none"])).toBe("none");
    expect(rollup(["active", "active", "blocked"])).toBe("blocked");
    expect(rollup(["active", "review"])).toBe("review");
    expect(rollup(["done", "done"])).toBe("done");
    // Partly done and nothing running is still "underway".
    expect(rollup(["done", "planned"])).toBe("active");
    expect(rollup(["done", "none"])).toBe("active");
    expect(rollup(["planned", "none"])).toBe("planned");
  });

  it("reads a flow off its ends", () => {
    expect(flowState("done", "done")).toBe("done");
    expect(flowState("done", "active")).toBe("active");
    expect(flowState("none", "review")).toBe("active");
    expect(flowState("done", "blocked")).toBe("blocked");
    expect(flowState("done", "planned")).toBe("planned");
    expect(flowState("none", "none")).toBe("none");
  });

  it("clips by characters, not UTF-16 units", () => {
    expect(clip("短名", 16)).toBe("短名");
    expect(clip("一二三四五六七八九十", 6)).toBe("一二三四五…");
    expect([...clip("😀😀😀😀😀😀", 4)]).toHaveLength(4);
  });
});

describe("neighbourhood", () => {
  it("keeps a box, what is inside it, and what it exchanges a flow with", () => {
    const blueprint = buildBlueprint({ architecture: architecture() });
    expect([...neighbourhood(blueprint, "db")].sort()).toEqual(["core", "db"]);
    // Selecting the frame keeps its children and whatever THEY talk to.
    expect([...neighbourhood(blueprint, "entry")].sort()).toEqual(["api", "core", "entry", "tui"]);
  });
});
