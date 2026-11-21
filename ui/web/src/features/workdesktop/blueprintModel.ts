import type { WorkArchitecture, WorkDelegation, WorkSessionLink } from "../../lib/apiWorkContext";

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
  /**
   * Selection key for this box: the directory path in derived mode, the authored node id in
   * declared mode. It is what `selectedPath` and the workload map are keyed by.
   */
  path: string;
  /**
   * Parent box's `path`, or "" when this box hangs directly off the root.
   *
   * Explicit rather than derived from string prefixes: in declared mode a child's key is an
   * authored id (`plugins`) whose parent's key is a different authored id (`core`), so
   * `startsWith` cannot express the tree and hierarchy-sensitive UI (dimming, roll-up) broke.
   */
  parentPath: string;
  /**
   * Human name of this box: the directory path when derived, the authored name when declared.
   *
   * Kept apart from `path` because `path` is a KEY. In declared mode it is an authored id, and
   * a frozen document generates ids like `n-internal`; printing a key as a heading would show
   * the user "n-internal" instead of "内核".
   */
  name: string;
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
  /**
   * Where the skeleton came from.
   *
   * `declared` means an author wrote it: it shows modules nobody has worked on yet, and it
   * does not move when the backlog does. `derived` means it was guessed from the paths the
   * current work touched, which is only a fallback — and the view says so, because a reader
   * must not mistake a picture of today's work for the structure of the project.
   */
  origin: "declared" | "derived";
}

export interface ArchInput {
  streamTitle: string;
  delegations: WorkDelegation[];
  sessions: WorkSessionLink[];
  /** Checkpoint next actions, used only when there is no delegated work at all. */
  nextActions?: string[];
  /**
   * The AUTHORED architecture. When present it IS the skeleton and nothing is derived.
   *
   * This is the difference between a real architecture map and a picture of whatever the
   * current backlog happens to touch: a declared node appears even with no work on it, and
   * the shape does not change when a card changes state.
   */
  architecture?: WorkArchitecture | null;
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
  /** The RAW reported paths, which is what a declared architecture matches claims against. */
  paths: string[];
}

/**
 * resolveTasks normalizes the delegated cards once, for both the derived and the declared
 * builders. Filtering out cardless delegations here is what makes "a card that vanished" a
 * non-event rather than a phantom node.
 */
function resolveTasks(delegations: WorkDelegation[] | undefined): ResolvedTask[] {
  const cards = (delegations ?? []).filter((item) => item.card).slice(0, MAX_CARDS);
  return cards.map((item) => {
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
      paths,
    };
  });
}

/**
 * buildArchitecture assembles the map.
 *
 * Order of construction matters: the skeleton is built from the union of all reported
 * paths FIRST, so it does not depend on which card happens to be first, and only then is
 * work folded onto it. That is what keeps the picture stable as the backlog moves.
 */
export function buildArchitecture(input: ArchInput): ArchGraph {
  // A declared architecture WINS outright. Deriving a skeleton from the work is only a
  // fallback for a stream that has not declared one yet; mixing the two would produce a
  // frame that is half authored and half guessed, which is exactly the ambiguity this
  // feature exists to remove.
  const declared = (input.architecture?.nodes ?? []).filter((node) => node.id && node.name);
  if (declared.length > 0) return buildDeclaredArchitecture(input, declared);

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
  const resolved = resolveTasks(input.delegations);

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
    parentPath: "",
    name: input.streamTitle,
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
        parentPath: top,
        name: child,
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
      parentPath: "",
      name: top,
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
      parentPath: "",
      name: "未归类",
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
      const delegation = (input.delegations ?? []).find((item) => item.card?.id === task.cardId);
      return (delegation?.card?.executions ?? []).some(
        (run) => (run.host?.session_id ?? run.session_id) === link.session_id,
      );
    });
    const execution = owner
      ? ((input.delegations ?? []).find((item) => item.card?.id === owner.cardId)?.card?.executions ?? []).find(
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
        parentPath: "",
        name: action,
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
        origin: "derived",
      };
    }
  }

  return {
    source: toMermaidSource(nodes, edges),
    nodes,
    edges,
    workload,
    empty: nodes.length === 0,
    origin: "derived",
  };
}

/**
 * buildDeclaredArchitecture draws the AUTHORED tree instead of a derived one.
 *
 * The join between structure and work is a path claim: each node declares the path prefixes
 * it owns, and a task is filed under the deepest node whose prefix matches one of its
 * reported paths. That is why the frame does not move when the backlog moves — a task
 * changing state recolours its box, and a task that touches no declared prefix lands in the
 * explicit "unclassified" box rather than inventing a module.
 *
 * The `path` field of each ArchNode is the declared node ID, not a directory: the tree is
 * authored, so identity comes from the author, and selection/dimming key off it directly.
 */
function buildDeclaredArchitecture(input: ArchInput, declared: WorkArchitecture["nodes"]): ArchGraph {
  const nodes: ArchNode[] = [];
  const edges: ArchEdge[] = [];
  const workload: Record<string, ModuleWorkload> = {};
  const resolved = resolveTasks(input.delegations);

  const bucket = (key: string): ModuleWorkload => {
    const existing = workload[key];
    if (existing) return existing;
    const created: ModuleWorkload = { path: key, tasks: [], workers: [] };
    workload[key] = created;
    return created;
  };

  // Depth by walking parents, so a child always sits below its parent in the drawing even
  // if the document listed it first.
  const byID = new Map(declared.map((node) => [node.id, node]));
  const depthOf = (id: string): number => {
    let depth = 0;
    let cursor = byID.get(id);
    const seen = new Set<string>();
    while (cursor?.parent_id) {
      if (seen.has(cursor.parent_id)) break; // a cycle cannot hang the renderer
      seen.add(cursor.parent_id);
      cursor = byID.get(cursor.parent_id);
      depth += 1;
    }
    return depth;
  };

  /**
   * ownerOf returns the DEEPEST declared node whose prefix claim covers any of the task's
   * paths. Deepest, not first: claiming `internal` and `internal/plugins` must put a plugin
   * task in the narrower box, or the broad claim would swallow everything beneath it.
   */
  const ownerOf = (task: ResolvedTask): string | null => {
    let best: { id: string; depth: number; prefixLen: number } | null = null;
    for (const node of declared) {
      for (const claim of node.paths ?? []) {
        const prefix = claim.replace(/\/+$/, "");
        if (!prefix) continue;
        if (!task.paths.some((path) => path === prefix || path.startsWith(`${prefix}/`))) continue;
        const depth = depthOf(node.id);
        if (!best || depth > best.depth || (depth === best.depth && prefix.length > best.prefixLen)) {
          best = { id: node.id, depth, prefixLen: prefix.length };
        }
      }
    }
    return best?.id ?? null;
  };

  const taskOwner = new Map<string, string>();
  for (const task of resolved) {
    const owner = ownerOf(task);
    if (owner) taskOwner.set(task.cardId, owner);
  }

  // ---- the root: the stream itself, above everything declared ---------------------
  const rootId = "arch";
  nodes.push({
    id: rootId,
    kind: "root",
    path: "",
    parentPath: "",
    name: input.streamTitle,
    label: mermaidLabel(`${shortLabel(input.streamTitle, 12)}${resolved.length ? ` ·${resolved.length}` : ""}`),
    statusClass: rollupStatusClass(resolved.map((task) => task.status)),
    title: input.streamTitle,
    taskCount: resolved.length,
    activeCount: resolved.filter((task) => isActiveTask(task.status)).length,
  });

  // ---- declared nodes, parents before children ------------------------------------
  const ordered = [...declared].sort((left, right) => depthOf(left.id) - depthOf(right.id));
  const nodeIdByDeclared = new Map<string, string>();
  ordered.forEach((node, index) => {
    const id = `m${index}`;
    nodeIdByDeclared.set(node.id, id);
    const parentKey = node.parent_id ? nodeIdByDeclared.get(node.parent_id) : undefined;
    // Anywhere under this node, including its declared descendants: clicking a layer has to
    // show the work in its modules, or the broad boxes would read as empty.
    const descendants = new Set<string>([node.id]);
    let grew = true;
    while (grew) {
      grew = false;
      for (const candidate of declared) {
        if (candidate.parent_id && descendants.has(candidate.parent_id) && !descendants.has(candidate.id)) {
          descendants.add(candidate.id);
          grew = true;
        }
      }
    }
    const owning = resolved.filter((task) => {
      const owner = taskOwner.get(task.cardId);
      return owner !== undefined && descendants.has(owner);
    });
    nodes.push({
      id,
      kind: node.parent_id ? "submodule" : "module",
      path: node.id,
      // In declared mode the parent key is another authored id, so it is carried through
      // directly — a prefix test cannot express this tree.
      parentPath: node.parent_id,
      name: node.name,
      label: mermaidLabel(`${shortLabel(node.name, 12)}${owning.length ? ` ·${owning.length}` : ""}`),
      statusClass: rollupStatusClass(owning.map((task) => task.status)),
      title: node.note ? `${node.name} — ${node.note}` : node.name,
      taskCount: owning.length,
      activeCount: owning.filter((task) => isActiveTask(task.status)).length,
    });
    edges.push({ from: parentKey ?? rootId, to: id, kind: "contains" });
    for (const task of owning) {
      bucket(node.id).tasks.push({
        cardId: task.cardId, title: task.title, status: task.status, statusClass: task.statusClass,
      });
    }
  });

  // ---- work that matched no declared claim ---------------------------------------
  const unclaimed = resolved.filter((task) => !taskOwner.has(task.cardId));
  if (unclaimed.length) {
    const id = "m_unclassified";
    nodes.push({
      id,
      kind: "module",
      path: "?",
      parentPath: "",
      name: "未归类",
      label: mermaidLabel(`未归类 ·${unclaimed.length}`),
      statusClass: rollupStatusClass(unclaimed.map((task) => task.status)),
      title: `未归类 · ${unclaimed.length}`,
      taskCount: unclaimed.length,
      activeCount: unclaimed.filter((task) => isActiveTask(task.status)).length,
    });
    edges.push({ from: rootId, to: id, kind: "contains" });
    for (const task of unclaimed) {
      bucket("?").tasks.push({
        cardId: task.cardId, title: task.title, status: task.status, statusClass: task.statusClass,
      });
    }
  }

  // ---- workers, filed under the node that owns their card ------------------------
  for (const link of (input.sessions ?? []).filter((item) => item.role === "worker")) {
    const ownerCard = resolved.find((task) => {
      const delegation = (input.delegations ?? []).find((item) => item.card?.id === task.cardId);
      return (delegation?.card?.executions ?? []).some(
        (run) => (run.host?.session_id ?? run.session_id) === link.session_id,
      );
    });
    const execution = ownerCard
      ? ((input.delegations ?? []).find((item) => item.card?.id === ownerCard.cardId)?.card?.executions ?? []).find(
        (run) => (run.host?.session_id ?? run.session_id) === link.session_id,
      )
      : undefined;
    const ref: ArchWorkerRef = {
      sessionId: link.session_id,
      topic: link.topic || link.session_id,
      statusClass: workerStatusClass(execution?.status, execution?.status === "running" || execution?.status === "started"),
    };
    const key = ownerCard ? taskOwner.get(ownerCard.cardId) ?? "?" : "?";
    bucket(key).workers.push(ref);
  }

  // The root panel is the whole project, with workers deduped by session (a worker appears
  // under its own node AND under ancestors, which are different zoom levels, not copies).
  const rootWork = bucket("");
  for (const task of resolved) {
    rootWork.tasks.push({ cardId: task.cardId, title: task.title, status: task.status, statusClass: task.statusClass });
  }
  const seenWorkers = new Set<string>();
  for (const key of Object.keys(workload)) {
    if (key === "") continue;
    for (const worker of workload[key]!.workers) {
      if (seenWorkers.has(worker.sessionId)) continue;
      seenWorkers.add(worker.sessionId);
      rootWork.workers.push(worker);
    }
  }

  return {
    source: toMermaidSource(nodes, edges),
    nodes,
    edges,
    workload,
    empty: nodes.length <= 1 && resolved.length === 0,
    origin: "declared",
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

/**
 * architectureFromDerived turns the derived skeleton into a DECLARED document.
 *
 * This is the bridge from "the map guessed itself from today's work" to "the map is an
 * authored artifact". Without it the declarative path is only reachable by writing JSON
 * through the API, which means nobody would ever take it — and the derived picture would
 * keep reshuffling as work moves, which is the complaint this whole feature answers.
 *
 * Only module boxes are carried over: the root is implicit, `?` is the "unclassified" bucket
 * rather than a real module, and `plan/*` are pending actions, not structure. Each module
 * declares the path prefix it stands for, so work keeps folding onto the same boxes after
 * the switch.
 */
export function architectureFromDerived(graph: ArchGraph): WorkArchitecture {
  const nodes: WorkArchitecture["nodes"] = [];
  const topIDByPath = new Map<string, string>();
  // TWO passes, and that is not incidental: a graph lists a submodule right after its parent,
  // but the ORDER is the drawing order and nothing promises the parent came first. A single
  // pass therefore produced submodules with an empty parent_id whenever the child was listed
  // earlier — a frozen document that drew the tree flat.
  const candidates = graph.nodes.filter(
    (node) => node.kind !== "root" && node.path !== "" && node.path !== "?" && !node.path.startsWith("plan/"),
  );
  for (const node of candidates) {
    if (node.kind !== "module") continue;
    // The id IS the directory path, not a generated token. Once the document is declared the
    // box key is this id (`ArchNode.path = node.id`), so reusing the path keeps every key and
    // every workload bucket identical across the switch. Mermaid ids are generated separately
    // (m0, m1), so a path containing "/" never reaches the diagram source.
    const id = node.path;
    topIDByPath.set(node.path, id);
    nodes.push({
      id,
      name: node.path,
      kind: "module",
      parent_id: "",
      // The claimed prefix is the module path itself: a task under `internal/x` files here.
      paths: [node.path],
      note: "",
    });
  }
  for (const node of candidates) {
    if (node.kind === "module") continue;
    // A submodule hangs off its top-level module and claims its own narrower prefix, which is
    // what makes the deeper box win for a matching task.
    const segments = node.path.split("/");
    nodes.push({
      id: node.path,
      name: segments.slice(1).join("/") || node.path,
      kind: "module",
      parent_id: topIDByPath.get(segments[0] ?? "") ?? "",
      paths: [node.path],
      note: "",
    });
  }
  return { nodes, revision: 0, updated_at: "" };
}
