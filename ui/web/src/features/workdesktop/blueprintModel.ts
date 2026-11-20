import type { WorkDelegation, WorkResource, WorkSessionLink } from "../../lib/apiWorkContext";

/**
 * blueprintModel turns a desktop's live data into ONE Mermaid flowchart plus the
 * metadata the view needs to colour, focus and explain it.
 *
 * Why a separate pure module: Pele does the drawing, but what gets drawn is a policy
 * decision (what counts as a node, which status wins, how much text a node may carry),
 * and that policy has to be unit-testable without a DOM or a canvas — the same split
 * AgentGraphDiagram already uses for the longtask workflow.
 *
 * The shape follows the desktop's own vocabulary, because the complaint that started
 * this was "I cannot tell what these long paragraphs are talking about":
 *   desktop (the stream)  →  the work it owns  →  who is doing it  →  what it touches
 * A node is therefore a THING (stream / module / card / worker), never a sentence.
 */

/** Node kinds, i.e. what a box on the blueprint stands for. */
export type BlueprintNodeKind = "stream" | "module" | "card" | "worker";

export interface BlueprintNode {
  /** Mermaid-safe id actually used in the diagram source. */
  id: string;
  kind: BlueprintNodeKind;
  /** The record this box stands for, so a click can open the real thing. */
  refId: string;
  /** Short label (see shortLabel). Never a sentence. */
  label: string;
  /** Status class name without the `:::` prefix; keys map to the shared gx-* palette. */
  statusClass: string;
  /** Human title for the tooltip / detail line. */
  title: string;
}

export interface BlueprintEdge {
  from: string;
  to: string;
  kind: "owns" | "executes" | "touches";
}

export interface BlueprintLegendEntry {
  statusClass: string;
  /** Count of nodes in this state, so the legend doubles as a progress readout. */
  count: number;
}

export interface BlueprintGraph {
  source: string;
  nodes: BlueprintNode[];
  edges: BlueprintEdge[];
  legend: BlueprintLegendEntry[];
  /** True when there is nothing at all to draw; the view must say so, not draw an empty box. */
  empty: boolean;
}

export interface BlueprintInput {
  streamTitle: string;
  delegations: WorkDelegation[];
  resources: WorkResource[];
  sessions: WorkSessionLink[];
  /** Checkpoint next_actions, used only for the "no cards yet" case. */
  nextActions?: string[];
}

/**
 * MAX_LABEL_CHARS bounds a node label.
 *
 * The whole point of the blueprint is that the desktop stops rendering paragraphs, so
 * a long card title must NOT be allowed to make the box wide: the eye scans positions
 * and short names, and the full title stays available on hover/click.
 */
const MAX_LABEL_CHARS = 14;

/** shortLabel clips a title to a scannable length, cutting at a word boundary when possible. */
export function shortLabel(raw: string, max = MAX_LABEL_CHARS): string {
  const text = (raw ?? "").replace(/\s+/g, " ").trim();
  if (!text) return "";
  if (text.length <= max) return text;
  // Prefer a separator so the clip lands between words instead of mid-token.
  const slice = text.slice(0, max);
  const cut = Math.max(slice.lastIndexOf(" · "), slice.lastIndexOf(" "), slice.lastIndexOf("/"), slice.lastIndexOf("、"));
  // Strip any separator punctuation the cut left dangling: "补齐发布回滚路径 ·…" reads as
  // a typo, and a trailing "·" or "/" is residue of the cut, not part of the name.
  const trimmed = (cut > max / 2 ? slice.slice(0, cut) : slice).replace(/[\s·/、]+$/u, "");
  return `${trimmed || slice.trimEnd()}…`;
}

/**
 * cardStatusClass maps a taskboard status onto the SHARED gx-* palette.
 *
 * `in_review` deliberately maps to `gx-blocked`: a card awaiting acceptance is waiting
 * on a HUMAN, and painting it green (like done) or blue (like running) would hide the
 * one state that actually needs the user. Colour is never the only channel — the label
 * carries the same word — so this stays readable in monochrome and to screen readers.
 */
export function cardStatusClass(status: string | undefined): string {
  switch ((status ?? "").trim()) {
    case "in_progress":
      return "gx-running";
    case "in_review":
      return "gx-blocked";
    case "done":
      return "gx-completed";
    case "todo":
    case "backlog":
      return "gx-pending";
    default:
      return "gx-unknown";
  }
}

/** workerStatusClass: a live session is either executing, failed, or unknown. */
export function workerStatusClass(executionStatus: string | undefined, running: boolean): string {
  const status = (executionStatus ?? "").trim();
  if (status === "failed" || status === "error") return "gx-failed";
  if (running) return "gx-running";
  if (status === "completed" || status === "done") return "gx-completed";
  return "gx-pending";
}

/** moduleOf picks the directory-ish part of a path so one folder is one box, not ten. */
export function moduleOf(path: string): string {
  const clean = (path ?? "").trim().replace(/\\/g, "/").replace(/^\.\//, "").replace(/\/+$/, "");
  if (!clean) return "";
  const parts = clean.split("/").filter(Boolean);
  if (parts.length <= 1) return parts[0] ?? "";
  // Two segments read as a module ("internal/plugins"); one is too coarse, three too noisy.
  return parts.slice(0, 2).join("/");
}

let diagramSeq = 0;
/** nextDiagramId keeps pele's gradient/marker ids distinct per mount. */
export function nextDiagramId(): string {
  diagramSeq += 1;
  return `godex-blueprint-${diagramSeq}`;
}

/** mermaidLabel escapes the characters that would break a quoted Mermaid label. */
function mermaidLabel(label: string): string {
  return label.replace(/["\\\n\r]/g, " ").trim();
}

/**
 * buildBlueprint assembles the graph from live records.
 *
 * Deliberate limits, so the picture stays a MAP rather than a second wall of text:
 *   - modules are collapsed per directory prefix (moduleOf), capped at MAX_MODULES;
 *   - only cards with a live delegation are drawn (the desktop is about delegated work);
 *   - workers are drawn only when they are linked to the stream, and always attach to
 *     the card they are executing when that is knowable;
 *   - `touches` edges come from the card's OWN reported paths (observed first), which is
 *     the same observed-vs-declared distinction the acceptance panel makes.
 */
const MAX_MODULES = 6;
const MAX_CARDS = 8;
const MAX_WORKERS = 6;

export function buildBlueprint(input: BlueprintInput): BlueprintGraph {
  const nodes: BlueprintNode[] = [];
  const edges: BlueprintEdge[] = [];
  const modAlias = new Map<string, string>(); // module path -> node id
  const cardAlias = new Map<string, string>(); // card id -> node id

  const streamId = "p";
  const cards = (input.delegations ?? []).filter((item) => item.card).slice(0, MAX_CARDS);

  // 1. The stream itself. Its status is "how much of the delegated work is finished",
  //    which is the one number a reader wants before anything else.
  const doneCount = cards.filter((item) => (item.card?.status ?? "") === "done").length;
  const reviewCount = cards.filter((item) => (item.card?.status ?? "") === "in_review").length;
  const streamClass = reviewCount > 0 ? "gx-blocked" : doneCount === cards.length && cards.length > 0 ? "gx-completed" : "gx-running";
  nodes.push({
    id: streamId,
    kind: "stream",
    refId: "",
    label: mermaidLabel(`${shortLabel(input.streamTitle, 12)} ${doneCount}/${cards.length}`),
    statusClass: streamClass,
    title: input.streamTitle,
  });

  // 2. Modules, from what the cards actually touched (observed beats declared).
  const moduleCounts = new Map<string, number>();
  for (const item of cards) {
    const paths = [...(item.card?.observed_paths ?? []), ...(item.card?.touched_paths ?? [])];
    for (const path of paths) {
      const mod = moduleOf(path);
      if (mod) moduleCounts.set(mod, (moduleCounts.get(mod) ?? 0) + 1);
    }
  }
  const orderedModules = [...moduleCounts.entries()].sort((a, b) => b[1] - a[1]).slice(0, MAX_MODULES);
  orderedModules.forEach(([mod, count], index) => {
    const id = `m${index}`;
    modAlias.set(mod, id);
    nodes.push({
      id,
      kind: "module",
      refId: mod,
      label: mermaidLabel(shortLabel(mod, 16)),
      statusClass: "gx-pending",
      title: `${mod} · ${count}`,
    });
    edges.push({ from: streamId, to: id, kind: "owns" });
  });

  // 3. Cards (the delegated work), then 4. the workers attached to them.
  cards.forEach((item, index) => {
    const card = item.card!;
    const id = `t${index}`;
    cardAlias.set(card.id, id);
    const statusClass = cardStatusClass(card.status);
    nodes.push({
      id,
      kind: "card",
      refId: card.id,
      label: mermaidLabel(shortLabel(item.title || card.title, 14)),
      statusClass,
      title: item.title || card.title,
    });
    edges.push({ from: streamId, to: id, kind: "owns" });

    const paths = [...(card.observed_paths ?? []), ...(card.touched_paths ?? [])];
    const seen = new Set<string>();
    for (const path of paths) {
      const mod = moduleOf(path);
      const alias = modAlias.get(mod);
      if (!alias || seen.has(alias)) continue;
      seen.add(alias);
      edges.push({ from: id, to: alias, kind: "touches" });
    }
  });

  const workers = (input.sessions ?? []).filter((link) => link.role === "worker").slice(0, MAX_WORKERS);
  workers.forEach((link, index) => {
    const id = `w${index}`;
    // A worker's own execution record is the honest source for its state.
    let executionStatus: string | undefined;
    let ownerCardId: string | undefined;
    for (const item of cards) {
      const execution = (item.card?.executions ?? []).find((run) => (run.host?.session_id ?? run.session_id) === link.session_id);
      if (execution) {
        executionStatus = execution.status;
        ownerCardId = item.card?.id;
        break;
      }
    }
    const running = (executionStatus ?? "") === "running" || (executionStatus ?? "") === "started";
    nodes.push({
      id,
      kind: "worker",
      refId: link.session_id,
      label: mermaidLabel(shortLabel(link.topic || link.session_id, 12)),
      statusClass: workerStatusClass(executionStatus, running),
      title: link.topic || link.session_id,
    });
    const owner = ownerCardId ? cardAlias.get(ownerCardId) : undefined;
    // Attach to the card it is executing; when that is unknown, attach to the stream
    // rather than inventing a link to a card it may not be working on.
    edges.push({ from: id, to: owner ?? streamId, kind: "executes" });
  });

  // 5. Nothing delegated yet: say so with ONE node rather than an empty canvas.
  if (cards.length === 0) {
    const planned = (input.nextActions ?? []).slice(0, 3);
    planned.forEach((action, index) => {
      const id = `t${index}`;
      nodes.push({
        id,
        kind: "card",
        refId: "",
        label: mermaidLabel(shortLabel(action, 14)),
        statusClass: "gx-pending",
        title: action,
      });
      edges.push({ from: streamId, to: id, kind: "owns" });
    });
  }

  const legendMap = new Map<string, number>();
  for (const node of nodes) legendMap.set(node.statusClass, (legendMap.get(node.statusClass) ?? 0) + 1);
  const legend = [...legendMap.entries()].map(([statusClass, count]) => ({ statusClass, count }));

  return {
    source: toMermaidSource(nodes, edges),
    nodes,
    edges,
    legend,
    empty: nodes.length <= 1,
  };
}

/** EDGE_LINK renders the three relationship kinds distinguishably. */
function edgeLink(kind: BlueprintEdge["kind"]): string {
  switch (kind) {
    case "executes":
      return "==>";
    case "touches":
      return "-.->";
    case "owns":
    default:
      return "-->";
  }
}

/** toMermaidSource emits `flowchart LR`; isolated for unit testing. */
export function toMermaidSource(nodes: BlueprintNode[], edges: BlueprintEdge[]): string {
  const lines = ["flowchart LR"];
  for (const node of nodes) {
    // `:::class` rather than `classDef`: classDef writes fill/stroke inline, which pins
    // the colour and outranks the themeable CSS (and a styleless classDef is a syntax
    // error in Pele). Same reason the agent graph uses it.
    lines.push(`  ${node.id}["${mermaidLabel(node.label)}"]:::${node.statusClass}`);
  }
  for (const edge of edges) {
    lines.push(`  ${edge.from} ${edgeLink(edge.kind)} ${edge.to}`);
  }
  return lines.join("\n");
}
