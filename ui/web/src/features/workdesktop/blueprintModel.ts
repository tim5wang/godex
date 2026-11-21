import type { WorkDelegation, WorkSessionLink } from "../../lib/apiWorkContext";

/**
 * blueprintModel turns a desktop into a PROJECT ARCHITECTURE map, with the work laid
 * on top of it.
 *
 * The first version of this file drew the delegation list as a graph: stream → cards →
 * modules. That was still a task breakdown wearing a diagram's clothes — it said what
 * was scheduled, not what the system IS, and every reshuffle of the backlog redrew the
 * picture. This version inverts it:
 *
 *   architecture  = the stable skeleton (directories/modules), drawn always
 *   work          = an overlay (counts + colour) on those same boxes
 *   detail        = shown on CLICK, per module, never crammed into the canvas
 *
 * So the map answers "what is this project made of, and where is work happening" in one
 * glance, and "who is doing what in this module" only when asked. The shape of the graph
 * no longer changes when a card changes state — only its colour and count do, which is
 * the whole point of putting architecture first.
 *
 * Where the architecture comes from, stated plainly: godex has no declared architecture
 * model. The only structural signal is the set of paths the delegated cards report
 * touching (observed first, then declared). So this is a structural map OF THE CODE THE
 * WORK TOUCHES, derived from those paths — not a hand-authored diagram. That is honest
 * and still useful (it shows the real module layout of the repository being worked on),
 * but it means a module with no work simply does not appear.
 */

/** What a box on the map stands for. */
export type ArchNodeKind = "root" | "module" | "submodule";

export interface ArchNode {
  /** Mermaid-safe id actually used in the diagram source. */
  id: string;
  kind: ArchNodeKind;
  /** Module path this box stands for ("" for the root, "?" for unclassified work). */
  path: string;
  /** Short label (last path segment); never a sentence. */
  label: string;
  /** Rolled-up state class, without the `:::` prefix. */
  statusClass: string;
  /** Full path + counts, for the tooltip. */
  title: string;
  /** Tasks anywhere under this box, so the label can carry the number. */
  taskCount: number;
  /** Tasks actively running or awaiting acceptance under this box. */
  activeCount: number;
}

export interface ArchEdge {
  from: string;
  to: string;
  kind: "contains";
}

export interface ArchTaskRef {
  cardId: string;
  title: string;
  status: string;
  statusClass: string;
}

export interface ArchWorkerRef {
  sessionId: string;
  topic: string;
  statusClass: string;
}

/** What is happening inside ONE box, for the click-through panel. */
export interface ModuleWorkload {
  path: string;
  tasks: ArchTaskRef[];
  workers: ArchWorkerRef[];
}

export interface ArchGraph {
  source: string;
  nodes: ArchNode[];
  edges: ArchEdge[];
  /** Keyed by module path; "" is the root (all work), "?" is unclassified. */
  workload: Record<string, ModuleWorkload>;
  /** True when there is no architecture to show at all; the view must say so. */
  empty: boolean;
}

export interface ArchInput {
  streamTitle: string;
  delegations: WorkDelegation[];
  sessions: WorkSessionLink[];
  /** Checkpoint next actions, used only when there is no delegated work at all. */
  nextActions?: string[];
}

/** Caps, so a large repo stays a MAP instead of a hairball. */
const MAX_MODULES = 8;
const MAX_SUBMODULES = 6;
const MAX_CARDS = 40;
const MAX_LABEL_CHARS = 14;

/**
 * shortLabel clips a label to a scannable length.
 *
 * Architecture boxes are scanned by position, so a long name must not widen the box;
 * the full path stays on the tooltip and in the panel.
 */
export function shortLabel(raw: string, max = MAX_LABEL_CHARS): string {
  const text = (raw ?? "").replace(/\s+/g, " ").trim();
  if (!text) return "";
  if (text.length <= max) return text;
  const slice = text.slice(0, max);
  const cut = Math.max(slice.lastIndexOf(" · "), slice.lastIndexOf(" "), slice.lastIndexOf("/"), slice.lastIndexOf("、"));
  // Strip separator residue the cut left dangling: a trailing "·" or "/" reads as a typo.
  const trimmed = (cut > max / 2 ? slice.slice(0, cut) : slice).replace(/[\s·/、]+$/u, "");
  return `${trimmed || slice.trimEnd()}…`;
}

/**
 * cardStatusClass maps a taskboard status onto the SHARED gx-* palette.
 *
 * `in_review` maps to the blocked colour on purpose: a card awaiting acceptance is
 * waiting on a HUMAN, and painting it like done or running would hide the one state
 * that needs the user. Colour is never the only channel — the word travels with it.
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

/** workerStatusClass: a live session is executing, failed, finished, or unknown. */
export function workerStatusClass(executionStatus: string | undefined, running: boolean): string {
  const status = (executionStatus ?? "").trim();
  if (status === "failed" || status === "error") return "gx-failed";
  if (running) return "gx-running";
  if (status === "completed" || status === "done") return "gx-completed";
  return "gx-pending";
}

/** isActive: worth showing in the panel without expanding "done" clutter. */
export function isActiveTask(status: string | undefined): boolean {
  const value = (status ?? "").trim();
  return value === "in_progress" || value === "in_review";
}

/**
 * rollupStatusClass decides a BOX's colour from the work underneath it.
 *
 * Priority is by who is waiting, not by how many: a single card awaiting acceptance
 * outranks ten running ones, because it is the only one that cannot progress without
 * the user. An empty box is muted rather than "pending" — pending would imply queued
 * work that does not exist.
 */
export function rollupStatusClass(statuses: (string | undefined)[]): string {
  if (statuses.length === 0) return "gx-idle";
  const classes = statuses.map(cardStatusClass);
  if (classes.includes("gx-blocked")) return "gx-blocked";
  if (classes.includes("gx-running")) return "gx-running";
  if (classes.includes("gx-failed")) return "gx-failed";
  if (classes.every((cls) => cls === "gx-completed")) return "gx-completed";
  return "gx-pending";
}

/**
 * moduleSegments splits a reported path into its module prefix.
 *
 * `ui/web/src/App.tsx` → ["ui", "ui/web"]. Two levels is the useful granularity here:
 * one is too coarse ("internal" holds everything), three is noise ("internal/core/memory"
 * is a package, not a part of the architecture anyone navigates by).
 */
export function moduleSegments(path: string): string[] {
  const clean = (path ?? "").trim().replace(/\\/g, "/").replace(/^\.\//, "").replace(/\/+$/, "");
  if (!clean) return [];
  const parts = clean.split("/").filter(Boolean);
  if (parts.length === 0) return [];
  const top = parts[0]!;
  if (parts.length === 1) return [top];
  // A second level is only a MODULE when it is a directory. `docs/a.md` must not produce a
  // box named "a.md": that is a file, and naming a box after it invents a module that does
  // not exist. With three or more segments the second one is necessarily a directory (a
  // file cannot have children), so only the two-segment case needs the check.
  const second = parts[1]!;
  if (parts.length === 2 && /\.[A-Za-z0-9]+$/.test(second)) return [top];
  return [top, `${top}/${second}`];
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

/** A task's collectable state, resolved once and reused for the map and the panel. */
interface ResolvedTask {
  cardId: string;
  title: string;
  status: string;
  statusClass: string;
  /** Module paths this task reports touching (deduped, capped by segment depth). */
  segments: string[];
}

/**
 * buildArchitecture assembles the map.
 *
 * Order of construction matters: the skeleton is built from the union of all reported
 * paths FIRST, so it does not depend on which card happens to be first, and only then is
 * work folded onto it. That is what keeps the picture stable as the backlog moves.
 */
export function buildArchitecture(input: ArchInput): ArchGraph {
  const nodes: ArchNode[] = [];
  const edges: ArchEdge[] = [];
  const workload: Record<string, ModuleWorkload> = {};

  const initialWorkload = (path: string): ModuleWorkload => {
    const existing = workload[path];
    if (existing) return existing;
    const created: ModuleWorkload = { path, tasks: [], workers: [] };
    workload[path] = created;
    return created;
  };

  // ---- 1. resolve tasks -------------------------------------------------------------
  const delegations = (input.delegations ?? []).filter((item) => item.card).slice(0, MAX_CARDS);
  const resolved: ResolvedTask[] = delegations.map((item) => {
    const card = item.card!;
    const paths = [...(card.observed_paths ?? []), ...(card.touched_paths ?? [])];
    const seen = new Set<string>();
    const segments: string[] = [];
    for (const path of paths) {
      for (const segment of moduleSegments(path)) {
        if (seen.has(segment)) continue;
        seen.add(segment);
        segments.push(segment);
      }
    }
    return {
      cardId: card.id,
      title: item.title || card.title,
      status: (card.status ?? "").trim(),
      statusClass: cardStatusClass(card.status),
      segments,
    };
  });

  // ---- 2. build the skeleton from the union of reported paths -----------------------
  const topCounts = new Map<string, number>();
  const subCounts = new Map<string, number>();
  for (const task of resolved) {
    for (const segment of task.segments) {
      if (segment.includes("/")) subCounts.set(segment, (subCounts.get(segment) ?? 0) + 1);
      else topCounts.set(segment, (topCounts.get(segment) ?? 0) + 1);
    }
  }
  // When more top-level modules exist than the map can hold, one slot is spent on the
  // "unclassified" box for the work whose module was cut. Reserving it here keeps the
  // TOTAL number of module boxes at MAX_MODULES instead of MAX_MODULES + 1.
  const moduleBudget = topCounts.size > MAX_MODULES ? MAX_MODULES - 1 : MAX_MODULES;
  const topModules = [...topCounts.entries()].sort((a, b) => b[1] - a[1]).slice(0, moduleBudget).map(([path]) => path);
  const keptTop = new Set(topModules);

  const subModules = new Map<string, string[]>();
  for (const top of topModules) {
    const children = [...subCounts.entries()]
      .filter(([path]) => path.startsWith(`${top}/`))
      .sort((a, b) => b[1] - a[1])
      .slice(0, MAX_SUBMODULES)
      .map(([path]) => path);
    subModules.set(top, children);
  }

  const unclassified = resolved.filter((task) => task.segments.length === 0
    || !task.segments.some((segment) => keptTop.has(segment.split("/")[0]!)));

  // ---- 3. the root ------------------------------------------------------------------
  const rootId = "arch";
  const totalActive = resolved.filter((task) => isActiveTask(task.status)).length;
  nodes.push({
    id: rootId,
    kind: "root",
    path: "",
    label: mermaidLabel(`${shortLabel(input.streamTitle, 12)}${resolved.length ? ` ·${resolved.length}` : ""}`),
    statusClass: rollupStatusClass(resolved.map((task) => task.status)),
    title: input.streamTitle,
    taskCount: resolved.length,
    activeCount: totalActive,
  });

  // ---- 4. modules and submodules, with work folded onto each -----------------------
  topModules.forEach((top, index) => {
    const id = `m${index}`;
    edges.push({ from: rootId, to: id, kind: "contains" });
    const children = subModules.get(top) ?? [];
    const childIds = new Map<string, string>();

    children.forEach((child, childIndex) => {
      const childId = `m${index}_${childIndex}`;
      childIds.set(child, childId);
      const owning = resolved.filter((task) => task.segments.includes(child));
      nodes.push({
        id: childId,
        kind: "submodule",
        path: child,
        label: mermaidLabel(shortLabel(child.split("/")[1] ?? child, 12)),
        statusClass: rollupStatusClass(owning.map((task) => task.status)),
        title: `${child} · ${owning.length}`,
        taskCount: owning.length,
        activeCount: owning.filter((task) => isActiveTask(task.status)).length,
      });
      edges.push({ from: id, to: childId, kind: "contains" });
      for (const task of owning) {
        initialWorkload(child).tasks.push({
          cardId: task.cardId, title: task.title, status: task.status, statusClass: task.statusClass,
        });
      }
    });

    // A module's own work is everything under it, including its submodules: clicking
    // "internal" must not show an empty panel because the tasks live one level down.
    const underTop = resolved.filter((task) => task.segments.some((segment) => segment === top || segment.startsWith(`${top}/`)));
    nodes.push({
      id,
      kind: "module",
      path: top,
      label: mermaidLabel(`${shortLabel(top, 12)}${underTop.length ? ` ·${underTop.length}` : ""}`),
      statusClass: rollupStatusClass(underTop.map((task) => task.status)),
      title: `${top} · ${underTop.length}`,
      taskCount: underTop.length,
      activeCount: underTop.filter((task) => isActiveTask(task.status)).length,
    });
    for (const task of underTop) {
      initialWorkload(top).tasks.push({
        cardId: task.cardId, title: task.title, status: task.status, statusClass: task.statusClass,
      });
    }
  });

  // ---- 5. work that belongs to no drawn module -------------------------------------
  // Shown as one honest box instead of being silently dropped: a task with no reported
  // paths is a real gap (nothing was recorded), not a task that does not exist.
  if (unclassified.length) {
    const id = "m_unclassified";
    nodes.push({
      id,
      kind: "module",
      path: "?",
      label: mermaidLabel(`未归类 ·${unclassified.length}`),
      statusClass: rollupStatusClass(unclassified.map((task) => task.status)),
      title: `未归类 · ${unclassified.length}`,
      taskCount: unclassified.length,
      activeCount: unclassified.filter((task) => isActiveTask(task.status)).length,
    });
    edges.push({ from: rootId, to: id, kind: "contains" });
    for (const task of unclassified) {
      initialWorkload("?").tasks.push({
        cardId: task.cardId, title: task.title, status: task.status, statusClass: task.statusClass,
      });
    }
  }

  // ---- 6. workers, attached to the deepest module their card touches ---------------
  const workers = (input.sessions ?? []).filter((link) => link.role === "worker");
  for (const link of workers) {
    const owner = resolved.find((task) => {
      const delegation = delegations.find((item) => item.card?.id === task.cardId);
      return (delegation?.card?.executions ?? []).some(
        (run) => (run.host?.session_id ?? run.session_id) === link.session_id,
      );
    });
    const execution = owner
      ? (delegations.find((item) => item.card?.id === owner.cardId)?.card?.executions ?? []).find(
        (run) => (run.host?.session_id ?? run.session_id) === link.session_id,
      )
      : undefined;
    const running = (execution?.status ?? "") === "running" || (execution?.status ?? "") === "started";
    const ref: ArchWorkerRef = {
      sessionId: link.session_id,
      topic: link.topic || link.session_id,
      statusClass: workerStatusClass(execution?.status, running),
    };
    // Deepest matching modules first, so a worker appears both under its submodule and
    // under its top-level module (the two panels are different zoom levels, not duplicates).
    const targets = new Set<string>();
    for (const segment of owner?.segments ?? []) {
      if (segment.includes("/") || keptTop.has(segment)) targets.add(segment);
    }
    if (targets.size === 0) targets.add("?");
    for (const target of targets) initialWorkload(target).workers.push(ref);
  }

  // Root workload: everything, so the root panel is a whole-project summary. Workers are
  // deduped by session: one is deliberately visible under BOTH its module and its
  // submodule (two zoom levels), so a plain concat would list it twice at the root.
  const rootWork = initialWorkload("");
  for (const task of resolved) {
    rootWork.tasks.push({ cardId: task.cardId, title: task.title, status: task.status, statusClass: task.statusClass });
  }
  const seenRootWorkers = new Set<string>();
  for (const path of Object.keys(workload)) {
    if (path === "") continue;
    for (const worker of workload[path]!.workers) {
      if (seenRootWorkers.has(worker.sessionId)) continue;
      seenRootWorkers.add(worker.sessionId);
      rootWork.workers.push(worker);
    }
  }

  // ---- 7. nothing delegated: say so with the planned next actions -------------------
  if (resolved.length === 0) {
    const planned = (input.nextActions ?? []).slice(0, 3);
    planned.forEach((action, index) => {
      const id = `m_plan_${index}`;
      nodes.push({
        id,
        kind: "module",
        path: `plan/${index}`,
        label: mermaidLabel(shortLabel(action, 12)),
        statusClass: "gx-pending",
        title: action,
        taskCount: 0,
        activeCount: 0,
      });
      edges.push({ from: rootId, to: id, kind: "contains" });
    });
    // The root itself is the only box when there are no paths at all: an empty map with a
    // single node would read as a rendering failure.
    if (planned.length === 0) {
      return {
        source: "",
        nodes: [],
        edges: [],
        workload: {},
        empty: true,
      };
    }
  }

  return {
    source: toMermaidSource(nodes, edges),
    nodes,
    edges,
    workload,
    empty: nodes.length === 0,
  };
}

/**
 * toMermaidSource emits the flowchart.
 *
 * Direction is TB: an architecture reads as a hierarchy top-down, and the dock is a tall
 * narrow column — LR would push depth into horizontal scrolling.
 */
export function toMermaidSource(nodes: ArchNode[], edges: ArchEdge[]): string {
  const lines = ["flowchart TB"];
  for (const node of nodes) {
    // `:::class` rather than `classDef`: classDef writes fill/stroke inline, which pins
    // the colour and outranks the themeable CSS (and a styleless classDef is a syntax
    // error in Pele). Same reason the agent graph uses it.
    lines.push(`  ${node.id}["${mermaidLabel(node.label)}"]:::${node.statusClass}`);
  }
  for (const edge of edges) {
    lines.push(`  ${edge.from} --> ${edge.to}`);
  }
  return lines.join("\n");
}
