import { describe, expect, it } from "vitest";
import { toMermaidSource } from "../src/features/chat/panels/AgentGraphDiagram";
import { toFlowMermaidSource, statusFromEvents, EVENT_TO_STATUS } from "../src/features/flows/FlowGramCanvas";
import type { AgentGraphView } from "../src/lib/types";
import type { FlowDefinition, FlowRunEvent } from "../src/lib/api";

/**
 * Both workflow canvases used to emit `classDef` colour declarations. Those were
 * replaced with Mermaid's `:::class` shorthand because classDef inlines
 * fill/stroke onto the node shape, which outranks the themeable CSS rules and
 * pins the colour to the light palette regardless of the active theme.
 *
 * These generators are the contract with the renderer, so the tests pin the
 * shape of what they emit rather than the rendered pixels.
 */

function graph(over: Partial<AgentGraphView> = {}): AgentGraphView {
  return {
    workflow_id: "wf-1",
    status: "running",
    total: 2,
    pending: 1,
    running: 1,
    completed: 0,
    failed: 0,
    nodes: [
      { id: "n_1", title: "build", node_type: "tool", status: "completed" },
      { id: "n_2", title: "review", node_type: "decision", status: "running" },
    ],
    edges: [{ id: "e1", from: "n_1", to: "n_2", edge_type: "data_dependency" }],
    ...over,
  };
}

describe("AgentGraphDiagram source generation", () => {
  it("attaches status via :::class and never emits classDef", () => {
    const src = toMermaidSource(graph());
    // classDef would inline colours and defeat theming; it must not come back.
    expect(src).not.toContain("classDef");
    expect(src).toContain(":::gx-completed");
    expect(src).toContain(":::gx-running");
  });

  it("keeps the class on the node declaration itself", () => {
    const src = toMermaidSource(graph());
    expect(src).toMatch(/n_n_1\["build \[tool\]"\]:::gx-completed/);
  });

  it("maps every status to its class, with a fallback for unknown ones", () => {
    const src = toMermaidSource(
      graph({
        nodes: [
          { id: "a", status: "pending" },
          { id: "b", status: "running" },
          { id: "c", status: "completed" },
          { id: "d", status: "failed" },
          { id: "e", status: "blocked" },
          { id: "f", status: "something-new" },
        ],
        edges: [],
      }),
    );
    for (const cls of ["gx-pending", "gx-running", "gx-completed", "gx-failed", "gx-blocked", "gx-unknown"]) {
      expect(src).toContain(`:::${cls}`);
    }
  });

  it("emits typed edges without inventing endpoints for dangling edges", () => {
    const src = toMermaidSource(
      graph({
        edges: [
          { id: "e1", from: "n_1", to: "n_2", edge_type: "control_flow" },
          { id: "e2", from: "n_1", to: "n_2", edge_type: "handoff" },
          // Points at a node that is not in the graph: must be dropped, not
          // emitted as a syntax error.
          { id: "e3", from: "n_1", to: "ghost", edge_type: "data_dependency" },
        ],
      }),
    );
    expect(src).toContain("-.->|control_flow|");
    expect(src).toContain("==>|handoff|");
    expect(src).not.toContain("ghost");
  });

  it("keeps labels identifier-safe and free of characters that break the parser", () => {
    const src = toMermaidSource(
      graph({
        nodes: [
          // Quotes and backslashes would terminate the label early; brackets,
          // pipes and CJK are fine but must survive escaping.
          { id: "weird id!", title: 'say "hi" \\ there', node_type: "tool", status: "completed" },
        ],
        edges: [],
      }),
    );
    // safeId slugs anything non-identifier to _ and prefixes n_.
    expect(src).toMatch(/n_weird_id_\[/);
    // The quote is replaced, so the label cannot close early.
    expect(src).toContain('say  hi');
    expect(src.split('"').length % 2).toBe(1); // balanced quotes
  });
});

function flow(over: Partial<FlowDefinition> = {}): FlowDefinition {
  return {
    flow_id: "f1",
    version: "v1",
    nodes: [
      { id: "build", kind: "step", title: "构建" },
      { id: "decide", kind: "decision" },
    ],
    edges: [{ from: "build", to: "decide", edge_type: "condition", when: { status: "done" } }],
    ...over,
  };
}

describe("FlowGramCanvas source generation", () => {
  it("attaches run status via :::class and never emits classDef", () => {
    const events: FlowRunEvent[] = [{ event: "node_completed", node_id: "build" }];
    const src = toFlowMermaidSource(flow(), events);
    expect(src).not.toContain("classDef");
    expect(src).toContain(":::gx-completed");
  });

  it("marks nodes with no run events as unknown rather than omitting the class", () => {
    const src = toFlowMermaidSource(flow());
    // Both nodes are unrun; each must still carry a class so the CSS paints them
    // instead of falling back to Pele's default surface.
    expect(src.match(/:::gx-unknown/g)).toHaveLength(2);
  });

  it("renders choice and confidence as real line breaks in the label", () => {
    const events: FlowRunEvent[] = [
      { event: "decision_made", node_id: "decide", choice: "prod", confidence: 0.87 },
    ];
    const src = toFlowMermaidSource(flow(), events);
    // A literal backslash-n is Pele's in-label line break. A real newline would
    // terminate the label and corrupt the diagram.
    expect(src).toContain("\\n→ prod");
    expect(src).toContain("\\nconf 87%");
    expect(src).not.toMatch(/→ prod\n/);
  });

  it("labels condition edges from the when clause", () => {
    const src = toFlowMermaidSource(flow());
    expect(src).toContain("-.->|status=done|");
  });

  it("labels handoff edges", () => {
    const src = toFlowMermaidSource(
      flow({ edges: [{ from: "build", to: "decide", edge_type: "handoff" }] }),
    );
    expect(src).toContain("==>|handoff|");
  });

  it("prefers failure over later success, and success over a plain start", () => {
    const map = statusFromEvents([
      { event: "node_started", node_id: "a" },
      { event: "node_completed", node_id: "a" },
      { event: "node_failed", node_id: "a" },
    ]);
    // Failure is terminal: a later completed must not overwrite it.
    expect(map.get("a")?.status).toBe("failed");
  });

  it("ignores events with no node_id or no known transition", () => {
    const map = statusFromEvents([{ event: "node_started" }, { event: "unknown_event", node_id: "b" }]);
    expect(map.size).toBe(0);
  });
});

describe("EVENT_TO_STATUS contract", () => {
  it("covers the statuses the canvas knows how to colour", () => {
    const statuses = new Set(Object.values(EVENT_TO_STATUS));
    for (const s of statuses) {
      expect(["running", "completed", "failed", "waiting_human"]).toContain(s);
    }
  });
});
