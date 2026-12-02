import type { WorkArchitecture, WorkArchitectureEdge, WorkArchitectureNode } from "../../lib/apiWorkContext";

/**
 * architectureDraft is the editing model for a declared architecture.
 *
 * Why a separate draft type instead of editing `WorkArchitectureNode` directly: a form row
 * carries TEXT the user types (paths as one comma/newline-separated field, a half-typed name,
 * a parent that may not exist yet). Converting on save — rather than on every keystroke —
 * keeps the editor from losing input it cannot yet represent, and keeps "what is stored" and
 * "what is being typed" honestly separate.
 *
 * The rules below MIRROR the Go validation in internal/core/workcontext/architecture.go. They
 * are duplicated because the boundary is a language one, and the point of duplicating them is
 * that the editor can refuse a bad tree BEFORE a round trip: a user who renames two nodes to
 * the same id and hits save should not have to read a 400 to find out which one.
 */

/** Mirrors maxArchitectureNodes / maxArchitectureDepth / maxArchitectureName / maxArchitecturePaths. */
export const ARCH_LIMITS = { nodes: 60, depth: 4, name: 40, paths: 12 } as const;

/** Mirrors workcontext.ValidArchitectureKinds — the vocabulary the legend can colour. */
export const ARCH_KINDS = ["layer", "module", "service", "store", "external"] as const;
export type ArchKind = (typeof ARCH_KINDS)[number];

export interface ArchitectureRow {
  /** Stable React key. Never persisted: the stored identity is `id`. */
  key: string;
  id: string;
  name: string;
  kind: string;
  parentId: string;
  /** Paths as the user types them: separated by newlines and/or commas. */
  pathsText: string;
  note: string;
}

export interface ArchitectureIssue {
  /** Index of the offending row, or -1 for a problem with the tree as a whole. */
  row: number;
  message: string;
}

let rowSeq = 0;
function nextRowKey(): string {
  rowSeq += 1;
  return `arch-row-${rowSeq}`;
}

/** splitPaths parses the one text field into the path prefixes a node claims. */
export function splitPaths(text: string): string[] {
  return text
    .split(/[\n,]+/)
    .map((item) => item.trim().replace(/\\/g, "/").replace(/^\.\//, "").replace(/\/+$/, ""))
    .filter(Boolean);
}

/** joinPaths is the inverse, so a round trip through the editor changes nothing. */
export function joinPaths(paths: string[] | undefined): string {
  return (paths ?? []).filter(Boolean).join("\n");
}

/** rowsFromArchitecture turns a stored document into editable rows, preserving order. */
export function rowsFromArchitecture(arch: WorkArchitecture | null | undefined): ArchitectureRow[] {
  return (arch?.nodes ?? []).map((node) => ({
    key: nextRowKey(),
    id: node.id,
    name: node.name,
    kind: node.kind || "module",
    parentId: node.parent_id ?? "",
    pathsText: joinPaths(node.paths),
    note: node.note ?? "",
  }));
}

/** blankRow appends a node under an optional parent, with an id that cannot collide. */
export function blankRow(parentId = ""): ArchitectureRow {
  rowSeq += 1;
  return {
    key: `arch-row-${rowSeq}`,
    id: `n-${rowSeq}`,
    name: "",
    kind: "module",
    parentId,
    pathsText: "",
    note: "",
  };
}

/** depthOf counts ancestors, following `parentId`. Cycle-safe. */
export function depthOf(rows: ArchitectureRow[], id: string): number {
  const byId = new Map(rows.map((row) => [row.id, row]));
  let depth = 0;
  let cursor = byId.get(id);
  const seen = new Set<string>();
  while (cursor?.parentId) {
    if (seen.has(cursor.parentId)) return depth;
    seen.add(cursor.parentId);
    cursor = byId.get(cursor.parentId);
    depth += 1;
  }
  return depth;
}

/**
 * validateRows reports every problem at once, not just the first.
 *
 * One-at-a-time errors turn fixing a tree into a guessing game: each save reveals the next
 * complaint. The backend settles for the first because it only has to refuse; the editor is
 * where a human is working, so it should show the whole list.
 */
export function validateRows(rows: ArchitectureRow[]): ArchitectureIssue[] {
  const issues: ArchitectureIssue[] = [];
  if (rows.length > ARCH_LIMITS.nodes) {
    issues.push({ row: -1, message: `最多 ${ARCH_LIMITS.nodes} 个节点，当前 ${rows.length} 个` });
  }
  const seenIds = new Map<string, number>();
  rows.forEach((row, index) => {
    const id = row.id.trim();
    const name = row.name.trim();
    if (!id) issues.push({ row: index, message: "缺少节点 id" });
    if (!name) issues.push({ row: index, message: "缺少名称" });
    if ([...name].length > ARCH_LIMITS.name) {
      issues.push({ row: index, message: `名称超过 ${ARCH_LIMITS.name} 个字符` });
    }
    if (!(ARCH_KINDS as readonly string[]).includes(row.kind)) {
      issues.push({ row: index, message: `未知类型 ${row.kind}` });
    }
    const paths = splitPaths(row.pathsText);
    if (paths.length > ARCH_LIMITS.paths) {
      issues.push({ row: index, message: `路径超过 ${ARCH_LIMITS.paths} 条` });
    }
    if (seenIds.has(id)) {
      issues.push({ row: index, message: `节点 id 与第 ${seenIds.get(id)! + 1} 行重复` });
    } else if (id) {
      seenIds.set(id, index);
    }
  });

  const byId = new Map(rows.filter((row) => row.id.trim()).map((row) => [row.id.trim(), row]));
  rows.forEach((row, index) => {
    const parentId = row.parentId.trim();
    if (!parentId) return;
    if (!byId.has(parentId)) {
      issues.push({ row: index, message: `父节点 ${parentId} 不存在` });
      return;
    }
    // Walk up: a node that reaches itself is a cycle, and the backend would refuse it too.
    const seen = new Set<string>([row.id.trim()]);
    let cursor = byId.get(parentId);
    let depth = 1;
    while (cursor?.parentId.trim()) {
      if (seen.has(cursor.parentId.trim())) {
        issues.push({ row: index, message: "父子关系成环" });
        return;
      }
      seen.add(cursor.parentId.trim());
      cursor = byId.get(cursor.parentId.trim());
      depth += 1;
    }
    if (depth > ARCH_LIMITS.depth) {
      issues.push({ row: index, message: `嵌套超过 ${ARCH_LIMITS.depth} 层` });
    }
  });
  return issues;
}

/**
 * rowsToNodes converts the draft into the stored shape.
 *
 * Refuses to convert a tree with issues, so a save can never send what validation already
 * rejected — the alternative is a request whose only outcome is an error message.
 */
export function rowsToNodes(rows: ArchitectureRow[]): WorkArchitectureNode[] | null {
  if (validateRows(rows).length > 0) return null;
  return rows.map((row) => ({
    id: row.id.trim(),
    name: row.name.trim(),
    kind: row.kind,
    parent_id: row.parentId.trim(),
    paths: splitPaths(row.pathsText),
    note: row.note.trim(),
  }));
}

/** Mirrors maxArchitectureEdges / maxArchitectureLabel. */
export const EDGE_LIMITS = { edges: 120, label: 24 } as const;

/** One flow per line, `from -> to : label`, so edges can be read and edited as plain text. */
export function edgesToText(edges: WorkArchitectureEdge[] | undefined): string {
  return (edges ?? []).map((edge) => `${edge.from} -> ${edge.to}${edge.label ? ` : ${edge.label}` : ""}`).join("\n");
}

/**
 * parseEdges reads the flow lines against the ids currently in the table.
 *
 * Checked against the DRAFT ids, not the stored ones: deleting a node must surface the flows
 * that pointed at it here, rather than as a 400 from the save.
 */
export function parseEdges(text: string, ids: ReadonlySet<string>): { edges: WorkArchitectureEdge[]; issues: ArchitectureIssue[] } {
  const edges: WorkArchitectureEdge[] = [];
  const issues: ArchitectureIssue[] = [];
  const seen = new Set<string>();
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (!line) continue;
    const match = /^(.+?)\s*-+>\s*([^:：]+?)\s*(?:[:：]\s*(.*))?$/.exec(line);
    const from = match?.[1]?.trim() ?? "";
    const to = match?.[2]?.trim() ?? "";
    const label = match?.[3]?.trim() ?? "";
    if (!match || !from || !to) {
      issues.push({ row: -1, message: `连线格式应为 “起点 -> 终点 : 标签”：${line}` });
    } else if (!ids.has(from) || !ids.has(to) || from === to) {
      issues.push({ row: -1, message: `连线 ${from} -> ${to} 的两端必须是两个已有的节点 id` });
    } else if ([...label].length > EDGE_LIMITS.label) {
      issues.push({ row: -1, message: `连线 ${from} -> ${to} 的标签超过 ${EDGE_LIMITS.label} 个字符` });
    } else if (!seen.has(`${from}->${to}`)) {
      seen.add(`${from}->${to}`);
      edges.push(label ? { from, to, label } : { from, to });
    }
  }
  if (edges.length > EDGE_LIMITS.edges) issues.push({ row: -1, message: `最多 ${EDGE_LIMITS.edges} 条连线` });
  return { edges, issues };
}
