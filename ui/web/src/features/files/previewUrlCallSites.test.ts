import { describe, expect, it } from "vitest";
import { buildPreviewStaticUrl } from "./FilesPanel";
import { makeImageResolver } from "./FilesPage";

/**
 * The four preview call sites share one constructor now, but the regression that
 * started this work lived in exactly these two private helpers. They are exported
 * for this test so a future "helpful" refactor cannot quietly drop the `/api`
 * prefix again (the failure mode is a 200 with index.html, not a 404).
 */
const LOCAL_PREFIX = /^\/api\/preview\/static\//;
const RELAY_PREFIX = /^\/api\/control\/nodes\/[^/]+\/proxy\/preview\/static\//;

describe("FilesPanel.buildPreviewStaticUrl", () => {
  it("uses /api/preview/static without a relay node", () => {
    const url = buildPreviewStaticUrl("img/x.png", "/w", "T");
    expect(url).toMatch(LOCAL_PREFIX);
    expect(url).toBe("/api/preview/static/img/x.png?token=T&root=%2Fw");
  });

  it("keeps the center-proxy shape on a relay node", () => {
    const url = buildPreviewStaticUrl("img/x.png", "/w", "T", "node-a");
    expect(url).toMatch(RELAY_PREFIX);
    expect(url).toBe("/api/control/nodes/node-a/proxy/preview/static/img/x.png?token=T&root=%2Fw");
  });

  it("omits the root parameter when cwd is the default '.'", () => {
    // Unchanged behaviour: an absent root makes the server use its configured
    // workspace, which is what this surface always did.
    expect(buildPreviewStaticUrl("img/x.png", ".", "T")).toBe("/api/preview/static/img/x.png?token=T");
  });

  it("works without a token", () => {
    expect(buildPreviewStaticUrl("img/x.png", "/w", null)).toBe("/api/preview/static/img/x.png?root=%2Fw");
  });

  it("never emits a doubled prefix", () => {
    for (const relayNode of [undefined, "node-a"]) {
      const url = buildPreviewStaticUrl("a/b.png", "/w", "T", relayNode);
      expect(url).not.toContain("/api/api/");
      expect(url).not.toContain("/proxy/api/");
    }
  });
});

describe("FilesPage.makeImageResolver", () => {
  it("rewrites relative srcs against the file's directory", () => {
    const resolve = makeImageResolver("docs/guide.md", "/w", "T")!;
    expect(resolve("img/x.png")).toBe("/api/preview/static/docs/img/x.png?token=T&root=%2Fw");
  });

  it("still rewrites when the deployment has no web token", () => {
    // Previously `!token` returned undefined, so every relative image on a
    // tokenless server stayed unrewritten and never loaded.
    const resolve = makeImageResolver("docs/guide.md", "/w", null);
    expect(resolve).toBeTypeOf("function");
    expect(resolve!("img/x.png")).toBe("/api/preview/static/docs/img/x.png?root=%2Fw");
  });

  it("returns no resolver without a selected file", () => {
    expect(makeImageResolver(null, "/w", "T")).toBeUndefined();
  });

  it("passes absolute URLs through untouched", () => {
    const resolve = makeImageResolver("docs/guide.md", "/w", "T")!;
    expect(resolve("https://example.com/a.png")).toBe("https://example.com/a.png");
    expect(resolve("data:image/png;base64,AAAA")).toBe("data:image/png;base64,AAAA");
  });
});
