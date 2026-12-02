import type { WorkArchitecture, WorkDelegation, WorkSessionLink } from "../../lib/apiWorkContext";

/**
 * blueprintModel turns a desktop's declared architecture into a FLOWCHART whose boxes and
 * arrows carry the state of the work.
 *
 *   structure  = declared nodes (boxes), parent_id (grouping frames), edges (flows)
 *   state      = an explicit mark per node/edge (planned | active | blocked | done), written by
 *                the agent as work moves; where nothing is marked, the state is read off the
 *                delegated cards whose paths the node claims
 *
 * Two earlier versions drew a tree: stream → modules → submodules. A containment tree is an
 * outline, and an outline in a diagram's clothes carries less than the list it replaced.
 * Containment is now a FRAME around its children and only real flows are arrows, so the
 * picture reads as how the system works and where the work currently stands in it.
 *
 * Nothing is derived when no architecture is declared: a skeleton guessed from the paths
 * today's cards touched is a picture of the backlog, and showing it as the project's
 * architecture is what made the map useless. The view asks for a real one instead.
 */

/** `review` is derived only (a card awaiting acceptance); the other four can be marked. */
export type BpStatus = "done" | "active" | "review" | "blocked" | "planned" | "none";

export const BP_STATUS_ORDER: ReadonlyArray<BpStatus> = ["done", "active", "review", "blocked", "planned", "none"];

/** Shared gx-* palette class per state, so the map agrees with every other diagram. */
export const BP_STATUS_CLASS: Record<BpStatus, string> = {
  done: "gx-completed",
  active: "gx-running",
  review: "gx-blocked",
  blocked: "gx-failed",
  planned: "gx-pending",
  none: "gx-idle",
};

/** Colour is never the only channel: every state also has a glyph on the box. */
const STATUS_GLYPH: Record<BpStatus, string> = { done: "✓", active: "●", review: "◐", blocked: "!", planned: "○", none: "" };

export interface BpTaskRef {
  cardId: string;
  title: string;
  status: string;
  state: BpStatus;
}

export interface BpWorkerRef {
  sessionId: string;
  topic: string;
  running: boolean;
}

export interface BpNode {
  /** The declared node id: selection key, progress key. */
  id: string;
  /** Mermaid-safe id used in the diagram source and in the rendered SVG's data-id. */
  mid: string;
  name: string;
  kind: string;
  parentId: string;
  /** A node with declared children is drawn as a frame, not a box. */
  group: boolean;
  status: BpStatus;
  /** True when the state was marked explicitly rather than read off the cards. */
  marked: boolean;
  /** The one-line progress note that came with the mark. */
  note: string;
  /** What this part of the system is (the declared note). */
  about: string;
  paths: string[];
  updatedAt: string;
  tasks: BpTaskRef[];
  workers: BpWorkerRef[];
}

export interface BpEdge {
  from: string;
  to: string;
  label: string;
  status: BpStatus;
  note: string;
  /** data-id pele gives this edge's <g>, used to paint it after render. */
  domId: string;
}

export interface BpSummary {
  /** Leaf boxes only: a frame is not a unit of work. */
  total: number;
  counts: Record<BpStatus, number>;
  /** 0..100, share of leaf boxes that are done. */
  percent: number;
}

export interface Blueprint {
  /** True when no architecture is declared; the view asks for one. */
  empty: boolean;
  source: string;
  nodes: BpNode[];
  edges: BpEdge[];
  summary: BpSummary;
  /** Cards whose paths no node claims. Reported, never drawn as a made-up box. */
  unclaimed: BpTaskRef[];
  revision: number;
}

export interface BlueprintInput {
  architecture?: WorkArchitecture | null;
  delegations?: WorkDelegation[];
  sessions?: WorkSessionLink[];
  /** TB reads as layers and suits a narrow dock; LR suits a pipeline on a wide screen. */
  direction?: "TB" | "LR";
}

const MAX_NAME_CHARS = 16;
const MAX_NOTE_CHARS = 16;

/** clip keeps a label scannable; the full text stays in the panel. */
export function clip(raw: string, max: number): string {
  const text = (raw ?? "").replace(/\s+/g, " ").trim();
  const chars = [...text];
  return chars.length <= max ? text : `${chars.slice(0, max - 1).join("")}…`;
}

/** taskState maps a taskboard status onto a blueprint state. */
export function taskState(status: string | undefined): BpStatus {
  switch ((status ?? "").trim()) {
    case "in_progress": return "active";
    // Awaiting acceptance is waiting on the USER, which is why it is not folded into active.
    case "in_review": return "review";
    case "done": return "done";
    case "todo":
    case "backlog": return "planned";
    default: return "none";
  }
}

/**
 * rollup reads one state off many.
 *
 * Priority is by who is waiting, not by count: one blocked or to-be-accepted item outranks
 * ten running ones because it is the one that cannot move without attention. A mix of done
 * and not-started is "active" — the part is underway, even if nothing runs this minute.
 */
export function rollup(states: BpStatus[]): BpStatus {
  const known = states.filter((state) => state !== "none");
  if (!known.length) return "none";
  for (const state of ["blocked", "review", "active"] as const) {
    if (known.includes(state)) return state;
  }
  if (states.every((state) => state === "done")) return "done";
  return known.includes("done") ? "active" : "planned";
}

/** Strips what would break a quoted Mermaid label or be read as markup. */
function safeLabel(text: string): string {
  return text.replace(/["\\<>\n\r]/g, " ").replace(/\s+/g, " ").trim();
}

let diagramSeq = 0;
/** nextDiagramId keeps pele's gradient/marker ids distinct per mount. */
export function nextDiagramId(): string {
  diagramSeq += 1;
  return `godex-blueprint-${diagramSeq}`;
}

export function edgeKey(from: string, to: string): string {
  return `${from}->${to}`;
}

export function buildBlueprint(input: BlueprintInput): Blueprint {
  const arch = input.architecture;
  const declared = (arch?.nodes ?? []).filter((node) => node.id && node.name);
  const summary: BpSummary = { total: 0, counts: { done: 0, active: 0, review: 0, blocked: 0, planned: 0, none: 0 }, percent: 0 };
  if (!declared.length) {
    return { empty: true, source: "", nodes: [], edges: [], summary, unclaimed: [], revision: arch?.revision ?? 0 };
  }
  const ids = new Set(declared.map((node) => node.id));
  const parentOf = (id: string) => {
    const parent = declared.find((node) => node.id === id)?.parent_id ?? "";
    return ids.has(parent) ? parent : "";
  };
  const depthOf = (id: string): number => {
    let depth = 0;
    const seen = new Set<string>([id]);
    for (let cursor = parentOf(id); cursor && !seen.has(cursor); cursor = parentOf(cursor)) {
      seen.add(cursor);
      depth += 1;
    }
    return depth;
  };
  const hasChildren = new Set(declared.map((node) => parentOf(node.id)).filter(Boolean));

  // ---- cards → the deepest node whose path claim covers them -------------------------
  const cards = (input.delegations ?? []).filter((item) => item.card);
  const owner = new Map<string, string>();
  const tasks: Array<BpTaskRef & { owner: string }> = cards.map((item) => {
    const card = item.card!;
    const paths = [...(card.observed_paths ?? []), ...(card.touched_paths ?? [])];
    let best: { id: string; depth: number; length: number } | null = null;
    for (const node of declared) {
      for (const claim of node.paths ?? []) {
        const prefix = claim.replace(/\/+$/, "");
        if (!prefix || !paths.some((path) => path === prefix || path.startsWith(`${prefix}/`))) continue;
        const depth = depthOf(node.id);
        // Deepest, then longest: a broad claim must not swallow the narrower box under it.
        if (!best || depth > best.depth || (depth === best.depth && prefix.length > best.length)) {
          best = { id: node.id, depth, length: prefix.length };
        }
      }
    }
    if (best) owner.set(card.id, best.id);
    return { cardId: card.id, title: item.title || card.title, status: (card.status ?? "").trim(), state: taskState(card.status), owner: best?.id ?? "" };
  });

  const workersByNode = new Map<string, BpWorkerRef[]>();
  for (const link of (input.sessions ?? []).filter((item) => item.role === "worker")) {
    for (const item of cards) {
      const run = (item.card!.executions ?? []).find((entry) => (entry.host?.session_id ?? entry.session_id) === link.session_id);
      const nodeId = run ? owner.get(item.card!.id) : undefined;
      if (!run || !nodeId) continue;
      const list = workersByNode.get(nodeId) ?? [];
      list.push({ sessionId: link.session_id, topic: link.topic || link.session_id, running: run.status === "running" || run.status === "started" });
      workersByNode.set(nodeId, list);
      break;
    }
  }

  // ---- nodes, leaves first so a frame can roll its children up ------------------------
  const marks = arch?.progress?.nodes ?? {};
  const byId = new Map<string, BpNode>();
  const order = declared.map((node, index) => ({ node, index })).sort((a, b) => depthOf(b.node.id) - depthOf(a.node.id));
  for (const { node, index } of order) {
    const mark = marks[node.id];
    const own = tasks.filter((task) => task.owner === node.id);
    const children = [...byId.values()].filter((child) => child.parentId === node.id);
    const derived = rollup([...own.map((task) => task.state), ...children.map((child) => child.status)]);
    byId.set(node.id, {
      id: node.id,
      mid: `n${index}`,
      name: node.name,
      kind: node.kind || "module",
      parentId: parentOf(node.id),
      group: hasChildren.has(node.id),
      status: mark?.status ?? derived,
      marked: !!mark,
      note: mark?.note ?? "",
      about: node.note ?? "",
      paths: node.paths ?? [],
      updatedAt: mark?.updated_at ?? "",
      // A frame lists everything inside it: clicking a layer must not show an empty panel
      // because the cards live one level down.
      tasks: [...own, ...children.flatMap((child) => child.tasks)].map(({ cardId, title, status, state }) => ({ cardId, title, status, state })),
      workers: [...(workersByNode.get(node.id) ?? []), ...children.flatMap((child) => child.workers)],
    });
  }
  const nodes = declared.map((node) => byId.get(node.id)!);

  for (const node of nodes) {
    if (node.group) continue;
    summary.total += 1;
    summary.counts[node.status] += 1;
  }
  summary.percent = summary.total ? Math.round((summary.counts.done / summary.total) * 100) : 0;

  // ---- edges: an explicit mark, else where the flow front currently is ---------------
  const edgeMarks = arch?.progress?.edges ?? {};
  const edges: BpEdge[] = [];
  for (const edge of arch?.edges ?? []) {
    const from = byId.get(edge.from);
    const to = byId.get(edge.to);
    if (!from || !to || from === to) continue;
    const mark = edgeMarks[edgeKey(edge.from, edge.to)];
    edges.push({
      from: from.id,
      to: to.id,
      label: edge.label ?? "",
      status: mark?.status ?? flowState(from.status, to.status),
      note: mark?.note ?? "",
      domId: `L_${from.mid}_${to.mid}_0`,
    });
  }

  return {
    empty: false,
    source: toMermaid(nodes, edges, input.direction ?? "TB"),
    nodes,
    edges,
    summary,
    unclaimed: tasks.filter((task) => !task.owner).map(({ cardId, title, status, state }) => ({ cardId, title, status, state })),
    revision: arch?.revision ?? 0,
  };
}

/**
 * flowState reads an unmarked arrow off its two ends: finished when both ends are, live when
 * work has reached its target, stuck when the target is, dashed when either end is not
 * started yet.
 */
export function flowState(from: BpStatus, to: BpStatus): BpStatus {
  if (from === "done" && to === "done") return "done";
  if (to === "active" || to === "review") return "active";
  if (to === "blocked") return "blocked";
  if (from === "planned" || to === "planned") return "planned";
  return "none";
}

function shapeOf(node: BpNode, label: string): string {
  switch (node.kind) {
    case "store": return `[("${label}")]`;
    case "external": return `(["${label}"])`;
    case "service": return `("${label}")`;
    default: return `["${label}"]`;
  }
}

/** The text on a box: glyph + name, and the progress note on a second line when there is one. */
export function nodeLabel(node: BpNode): string {
  const glyph = STATUS_GLYPH[node.status];
  const name = safeLabel(clip(node.name, MAX_NAME_CHARS));
  const head = glyph ? `${glyph} ${name}` : name;
  // Only live states carry their note onto the canvas: what is being done, or what blocks it.
  // A finished or unstarted box needs no second line, and a map of two-line boxes is a wall.
  const showNote = node.note && (node.status === "active" || node.status === "blocked" || node.status === "review");
  return showNote ? `${head}<br/>${safeLabel(clip(node.note, MAX_NOTE_CHARS))}` : head;
}

export function toMermaid(nodes: BpNode[], edges: BpEdge[], direction: "TB" | "LR"): string {
  const lines = [`flowchart ${direction}`];
  const emit = (parentId: string, indent: string) => {
    for (const node of nodes.filter((item) => item.parentId === parentId)) {
      if (node.group) {
        lines.push(`${indent}subgraph ${node.mid}["${safeLabel(clip(node.name, MAX_NAME_CHARS))}"]`);
        emit(node.id, `${indent}  `);
        lines.push(`${indent}end`);
      } else {
        // `:::class` rather than classDef: classDef pins fill/stroke inline, which outranks
        // the themeable CSS (and a styleless classDef is a syntax error in Pele).
        lines.push(`${indent}${node.mid}${shapeOf(node, nodeLabel(node))}:::${BP_STATUS_CLASS[node.status]}`);
      }
    }
  };
  emit("", "  ");
  const mid = new Map(nodes.map((node) => [node.id, node.mid]));
  for (const edge of edges) {
    // An edge label sits between pipes, so a pipe inside it would end the label early.
    const label = safeLabel(clip(edge.label, 10).replace(/\|/g, " "));
    lines.push(`  ${mid.get(edge.from)} -->${label ? `|${label}|` : ""} ${mid.get(edge.to)}`);
  }
  return lines.join("\n");
}

/**
 * neighbourhood is what stays lit when one box is selected: the box, everything inside it,
 * and whatever it exchanges a flow with. The rest dims but keeps its place.
 */
export function neighbourhood(blueprint: Blueprint, id: string): Set<string> {
  const keep = new Set<string>([id]);
  let grew = true;
  while (grew) {
    grew = false;
    for (const node of blueprint.nodes) {
      if (node.parentId && keep.has(node.parentId) && !keep.has(node.id)) {
        keep.add(node.id);
        grew = true;
      }
    }
  }
  const inside = new Set(keep);
  for (const edge of blueprint.edges) {
    if (inside.has(edge.from)) keep.add(edge.to);
    if (inside.has(edge.to)) keep.add(edge.from);
  }
  return keep;
}
