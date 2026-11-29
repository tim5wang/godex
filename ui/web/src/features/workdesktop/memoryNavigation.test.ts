import { describe, expect, it } from "vitest";
import { knowledgePageNavigation, maxNavigationTitles } from "./memoryNavigation";
import type { WorkMemoryRepresentation } from "../../lib/apiWorkMemoryCuration";

function page(id: string, title: string, links: string[] = []): WorkMemoryRepresentation {
  return {
    id,
    kind: "topic",
    title,
    content: "",
    source_fact_ids: ["fact-1"],
    links,
    status: "candidate",
    version: 1,
    created_at: "",
    updated_at: "",
  };
}

describe("knowledgePageNavigation", () => {
  it("resolves stored link titles into navigation and reverse-indexes backlinks", () => {
    // links store TITLES, so navigation only exists once resolved against the
    // loaded page set; backlinks are the same data read in the other direction.
    const nav = knowledgePageNavigation([
      page("a", "Release runbook", ["Rollback steps"]),
      page("b", "Rollback steps"),
    ]);
    expect(nav.get("a")).toEqual({ outgoing: ["Rollback steps"], incoming: [] });
    expect(nav.get("b")).toEqual({ outgoing: [], incoming: ["Release runbook"] });
  });

  it("does not advertise unresolved links from renamed or deleted pages", () => {
    const nav = knowledgePageNavigation([page("a", "Release runbook", ["Deleted page", "Rollback steps"]), page("b", "Rollback steps")]);
    expect(nav.get("a")!.outgoing).toEqual(["Rollback steps"]);
  });

  it("ignores self links so a page is never its own neighbour", () => {
    const nav = knowledgePageNavigation([page("a", "Release runbook", ["release runbook"])]);
    expect(nav.get("a")).toEqual({ outgoing: [], incoming: [] });
  });

  it("matches titles case-insensitively and trims whitespace", () => {
    const nav = knowledgePageNavigation([page("a", "Release runbook", ["  rollback STEPS  "]), page("b", "Rollback steps")]);
    expect(nav.get("a")!.outgoing).toEqual(["Rollback steps"]);
  });

  it("caps each direction so a densely cross-linked page stays readable", () => {
    const nav = knowledgePageNavigation([
      page("a", "Hub", ["One", "Two", "Three", "Four"]),
      page("b", "One", ["Hub"]),
      page("c", "Two", ["Hub"]),
      page("d", "Three", ["Hub"]),
      page("e", "Four", ["Hub"]),
    ]);
    expect(nav.get("a")!.outgoing).toHaveLength(maxNavigationTitles);
    expect(nav.get("a")!.incoming).toHaveLength(maxNavigationTitles);
  });

  it("never repeats a page that is both an outgoing link and a backlink", () => {
    // Mutual references are common; listing the same title in both directions
    // reads as two distinct relations, which it is not.
    const nav = knowledgePageNavigation([page("a", "Release runbook", ["Rollback steps"]), page("b", "Rollback steps", ["Release runbook"])]);
    expect(nav.get("a")).toEqual({ outgoing: ["Rollback steps"], incoming: [] });
    expect(nav.get("b")).toEqual({ outgoing: ["Release runbook"], incoming: [] });
  });

  it("tolerates pages without links", () => {
    const nav = knowledgePageNavigation([page("a", "Standalone")]);
    expect(nav.get("a")).toEqual({ outgoing: [], incoming: [] });
    expect(knowledgePageNavigation([]).size).toBe(0);
  });
});
