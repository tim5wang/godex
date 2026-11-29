import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { KnowledgePagesSection } from "./ContextPanels";
import type { KnowledgePagePreview } from "../../../lib/types";

vi.mock("../../../i18n", () => ({
  useI18n: () => ({
    t: (key: string, vars?: Record<string, string | number>) => {
      // The component falls back to the raw kind slug when a kind translation is
      // missing, so the mock must resolve those keys or the assertion would be
      // testing the fallback instead of the translated path.
      const kindPrefix = "chat.knowledgePageKind_";
      if (key.startsWith(kindPrefix)) return `kind:${key.slice(kindPrefix.length)}`;
      return vars ? `${key}(${Object.entries(vars).map(([k, v]) => `${k}=${v}`).join(",")})` : key;
    },
  }),
}));

function page(overrides: Partial<KnowledgePagePreview> = {}): KnowledgePagePreview {
  return {
    id: "rep-1",
    kind: "topic",
    title: "Release runbook",
    content: "Shipping steps",
    source_fact_ids: ["fact-1"],
    status: "candidate",
    ...overrides,
  };
}

describe("KnowledgePagesSection", () => {
  it("renders the page title, kind and provenance so a page is identifiable", () => {
    // The panel exists because injected page IDs only ever travelled in the
    // capture-only ContextSources field, which never reached the UI.
    const html = renderToStaticMarkup(<KnowledgePagesSection pages={[page()]} />);
    expect(html).toContain("chat.contextInspectorKnowledgePages");
    expect(html).toContain("Release runbook");
    expect(html).toContain("kind:topic");
    expect(html).toContain("fact-1");
  });

  it("labels a never-used page instead of implying recent use", () => {
    // Save used to stamp last_referenced_at at creation, which made every new page
    // look recently used and let it win the usage-earned slot.
    const html = renderToStaticMarkup(<KnowledgePagesSection pages={[page({ last_referenced_at: "" })]} />);
    expect(html).toContain("chat.contextInspectorKnowledgePageNeverUsed");
    expect(html).not.toContain("chat.contextInspectorKnowledgePageUsed");
  });

  it("shows recent use when a page actually reached a request", () => {
    const html = renderToStaticMarkup(
      <KnowledgePagesSection pages={[page({ last_referenced_at: "2026-11-29T10:00:00Z" })]} />,
    );
    expect(html).toContain("chat.contextInspectorKnowledgePageUsed");
  });

  it("surfaces the validated method and one-hop links for learning pages", () => {
    const html = renderToStaticMarkup(
      <KnowledgePagesSection
        pages={[page({ kind: "learning", validated_method: "run make test", links: ["Rollback steps"] })]}
      />,
    );
    expect(html).toContain("run make test");
    expect(html).toContain("Rollback steps");
  });

  it("states the empty case rather than rendering a misleading blank card", () => {
    const html = renderToStaticMarkup(<KnowledgePagesSection pages={[]} />);
    expect(html).toContain("chat.contextInspectorKnowledgePagesEmpty");
    expect(html).not.toContain("Release runbook");
  });
});
