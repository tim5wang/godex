import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { MessageFeedV2 } from "./MessageFeedV2";
import { MarkdownRenderer } from "./MarkdownRenderer";
import { createPreviewImageResolver } from "../lib/previewUrl";
import type { FeedItem } from "../lib/types";

vi.mock("../i18n", () => ({ useI18n: () => ({ t: (key: string, _vars?: unknown, fallback?: string) => fallback ?? key }) }));

/**
 * MarkdownContent lazy-loads MarkdownRenderer, so a server-side render of the feed
 * emits the Suspense fallback instead of <img> markup. The two halves of the
 * contract are therefore asserted separately:
 *   1. here — does the feed hand a resolver down to every MarkdownContent?
 *   2. below — does that resolver actually produce a loadable <img src> once it
 *      goes through the real renderer (remark/rehype + sanitize)?
 * Together they cover "the chat feed renders workspace images".
 */
const seen: Array<((src: string) => string) | undefined> = [];

vi.mock("./MarkdownContent", () => ({
  MarkdownContent: ({ content, resolveImageUrl }: { content: string; resolveImageUrl?: (src: string) => string }) => {
    seen.push(resolveImageUrl);
    return <div data-testid="md">{content}</div>;
  },
}));

function assistant(overrides: Partial<FeedItem> = {}): FeedItem {
  return {
    id: "turn-1",
    sessionId: "session-a",
    kind: "assistant",
    title: "",
    body: "![shot](docs/shot.png)",
    timestamp: "2026-12-07T04:00:00Z",
    ...overrides,
  };
}

function renderItems(items: FeedItem[], props: { workspaceDir?: string; token?: string | null } = {}) {
  seen.length = 0;
  renderToStaticMarkup(<MessageFeedV2 items={items} onToggleTool={() => {}} {...props} />);
  return seen;
}

describe("MessageFeedV2 hands an image resolver to markdown content", () => {
  it("resolves a workspace-relative image through /api/preview/static", () => {
    const resolvers = renderItems([assistant()], { workspaceDir: "/w", token: "T" });
    expect(resolvers.length).toBeGreaterThan(0);
    const resolve = resolvers[0]!;
    expect(resolve("docs/shot.png")).toMatch(/^\/api\/preview\/static\//);
    expect(resolve("docs/shot.png")).toContain("token=T");
    expect(resolve("docs/shot.png")).toContain("root=%2Fw");
  });

  it("still rewrites without a web token (the preview route fails open)", () => {
    const resolvers = renderItems([assistant()], { workspaceDir: "/w" });
    const resolve = resolvers[0]!;
    const url = resolve("docs/shot.png");
    expect(url).toMatch(/^\/api\/preview\/static\/docs\/shot\.png/);
    // No token is configured, so none may be appended (an empty ?token= is noise).
    expect(url).not.toContain("token=");
    expect(url).toContain("root=%2Fw");
  });

  it("covers grouped-turn segments, not just the plain body", () => {
    // A turn with process segments (thinking + answer) renders through
    // TurnProcess/TurnSegment, a different tree than the plain body path.
    const turn = assistant({
      body: "",
      segments: [
        { type: "text", text: "looking at docs/shot.png", thinking: true },
        { type: "text", text: "![shot](docs/shot.png)" },
      ],
    });
    const resolvers = renderItems([turn], { workspaceDir: "/w", token: "T" });
    expect(resolvers.length).toBeGreaterThan(0);
    for (const resolve of resolvers) {
      // Every markdown surface in a turn must rewrite; one missing resolver is
      // exactly the "some images render, some do not" symptom.
      expect(resolve!("docs/shot.png")).toMatch(/^\/api\/preview\/static\//);
    }
  });

  it("passes absolute URLs through untouched", () => {
    const resolvers = renderItems([assistant()], { workspaceDir: "/w", token: "T" });
    const resolve = resolvers[0]!;
    expect(resolve("https://example.com/a.png")).toBe("https://example.com/a.png");
    expect(resolve("data:image/png;base64,AAAA")).toBe("data:image/png;base64,AAAA");
  });
});

describe("the resolved src survives the real markdown pipeline", () => {
  function html(resolver: (src: string) => string, content: string): string {
    return renderToStaticMarkup(<MarkdownRenderer content={content} resolveImageUrl={resolver} />);
  }

  it("emits the /api route as the <img> src", () => {
    const resolver = createPreviewImageResolver({ baseDir: "docs", root: "/w", token: "T" });
    const out = html(resolver, "![shot](shot.png)");
    expect(out).toContain("<img");
    expect(out).toContain('src="/api/preview/static/docs/shot.png');
  });

  it("does not rewrite links (the resolver is src-only)", () => {
    const resolver = createPreviewImageResolver({ baseDir: ".", token: "T" });
    const out = html(resolver, "[spec](docs/spec.md)");
    expect(out).toContain('href="docs/spec.md"');
    expect(out).not.toContain("/api/preview/static/docs/spec.md");
  });
});
