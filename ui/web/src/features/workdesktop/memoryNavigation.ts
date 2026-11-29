import type { WorkMemoryRepresentation } from "../../lib/apiWorkMemoryCuration";

/** Max sibling titles rendered per direction, matching the server's prompt cap.
 *
 *  The server caps one-hop navigation at two titles per direction so a densely
 *  cross-linked page cannot crowd the prompt; the panel uses the same bound so
 *  what the user reads matches what the model receives. */
export const maxNavigationTitles = 2;

export interface KnowledgeNavigation {
  /** Titles this page points at, resolved against the loaded page set. */
  outgoing: string[];
  /** Titles of loaded pages that point at this page. */
  incoming: string[];
}

function titleKey(title: string): string {
  return title.trim().toLowerCase();
}

/**
 * knowledgePageNavigation resolves one hop of page navigation for every page.
 *
 * The stored `links` column is a list of *titles*, not ids, so it only becomes
 * navigation once resolved against the loaded page set: an unresolved link is a
 * page that was renamed or deleted and must not be advertised. Incoming links are
 * derived by reverse-indexing the same set, which is why backlinks need no extra
 * storage — the reciprocity already exists in the data, it was simply never read.
 */
export function knowledgePageNavigation(pages: WorkMemoryRepresentation[]): Map<string, KnowledgeNavigation> {
  const byTitle = new Map<string, WorkMemoryRepresentation>();
  for (const page of pages) {
    const key = titleKey(page.title);
    if (key && !byTitle.has(key)) byTitle.set(key, page);
  }
  const incoming = new Map<string, string[]>();
  for (const page of pages) {
    for (const link of page.links ?? []) {
      const target = byTitle.get(titleKey(link));
      if (!target || target.id === page.id) continue;
      const titles = incoming.get(target.id) ?? [];
      if (!titles.some((title) => titleKey(title) === titleKey(page.title))) titles.push(page.title);
      incoming.set(target.id, titles);
    }
  }
  const out = new Map<string, KnowledgeNavigation>();
  for (const page of pages) {
    const outgoing: string[] = [];
    for (const link of page.links ?? []) {
      const target = byTitle.get(titleKey(link));
      if (!target || target.id === page.id) continue;
      if (outgoing.some((title) => titleKey(title) === titleKey(target.title))) continue;
      outgoing.push(target.title);
      if (outgoing.length >= maxNavigationTitles) break;
    }
    // A page already reachable as an outgoing link is not repeated as a backlink.
    const backlinks: string[] = [];
    for (const title of incoming.get(page.id) ?? []) {
      if (outgoing.some((candidate) => titleKey(candidate) === titleKey(title))) continue;
      backlinks.push(title);
      if (backlinks.length >= maxNavigationTitles) break;
    }
    out.set(page.id, { outgoing, incoming: backlinks });
  }
  return out;
}
