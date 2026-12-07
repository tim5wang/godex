import { describe, expect, it } from "vitest";
import {
  apiPrefix,
  apiUrl,
  createPreviewImageResolver,
  encodePreviewPath,
  isAbsoluteImageSrc,
  previewStaticUrl,
} from "./previewUrl";

/**
 * These assertions exist because the bug they cover was invisible to the eye:
 * the webui forwards only `/api/*` to the API mux and sends everything else to
 * the SPA, so a hand-built `/preview/static/...` returns index.html with a 200
 * and an <img> just fails to decode. The prefix therefore has to be pinned.
 */
const LOCAL_PREFIX = /^\/api\/preview\/static\//;
const RELAY_PREFIX = /^\/api\/control\/nodes\/[^/]+\/proxy\/preview\/static\//;

describe("previewStaticUrl prefixes", () => {
  it("adds /api when there is no relay node", () => {
    const url = previewStaticUrl({ path: "img/x.png" });
    expect(url).toMatch(LOCAL_PREFIX);
    expect(url).toBe("/api/preview/static/img/x.png");
  });

  it("routes through the center proxy when a relay node is set", () => {
    const url = previewStaticUrl({ path: "img/x.png", relayNode: "node-a" });
    expect(url).toMatch(RELAY_PREFIX);
    // The center strips /api then /control/nodes/{id}/proxy, so the remainder must
    // stay prefix-free: no /api and no /proxy/api segment may appear.
    expect(url).toBe("/api/control/nodes/node-a/proxy/preview/static/img/x.png");
  });

  it("never produces a doubled /api or a /proxy/api segment", () => {
    for (const relayNode of [undefined, "node-a", "node/with space"]) {
      for (const path of ["", "a.png", "docs/deep/a b.png"]) {
        const url = previewStaticUrl({ path, relayNode, token: "T", root: "/w" });
        expect(url).not.toContain("/api/api/");
        expect(url).not.toContain("/proxy/api/");
        expect(url.startsWith("/api/")).toBe(true);
      }
    }
  });

  it("keeps the workspace root as a trailing-slash path", () => {
    expect(previewStaticUrl({ path: "", root: "/w" })).toBe("/api/preview/static/?root=%2Fw");
  });

  it("encodes the relay node id and each path segment", () => {
    expect(previewStaticUrl({ path: "docs/a b.png", relayNode: "node 1" })).toBe(
      "/api/control/nodes/node%201/proxy/preview/static/docs/a%20b.png",
    );
  });

  it("can keep an already-encoded path as-is (Preview dock address bar)", () => {
    expect(previewStaticUrl({ path: "docs/a%20b.png", encodePath: false })).toBe(
      "/api/preview/static/docs/a%20b.png",
    );
  });

  it("carries the token and extra params, and drops empty ones", () => {
    const url = previewStaticUrl({ path: "a.png", token: "T", root: "/w", params: { _: 2, drop: null } });
    expect(url).toBe("/api/preview/static/a.png?token=T&root=%2Fw&_=2");
  });
});

describe("apiPrefix / apiUrl (node-scoped non-preview routes)", () => {
  it("uses /api locally and the proxy prefix on a relay", () => {
    expect(apiPrefix()).toBe("/api");
    expect(apiPrefix("node-a")).toBe("/api/control/nodes/node-a/proxy");
    expect(apiUrl({ path: "/files/upload" })).toBe("/api/files/upload");
    expect(apiUrl({ path: "files/upload", relayNode: "node-a" })).toBe(
      "/api/control/nodes/node-a/proxy/files/upload",
    );
  });
});

describe("createPreviewImageResolver", () => {
  it("rewrites a relative src to the static route with /api, even without a token", () => {
    // Fail-open server: no token configured is a legitimate deployment, so the
    // resolver must still rewrite (an empty ?token= is simply left out).
    const resolve = createPreviewImageResolver({ baseDir: "docs" });
    const url = resolve("img/x.png");
    expect(url).toMatch(LOCAL_PREFIX);
    expect(url).toBe("/api/preview/static/docs/img/x.png");
    expect(url).not.toContain("token=");
  });

  it("includes the token and root when provided", () => {
    const resolve = createPreviewImageResolver({ baseDir: "docs", root: "/w", token: "T" });
    expect(resolve("img/x.png")).toBe("/api/preview/static/docs/img/x.png?token=T&root=%2Fw");
  });

  it("resolves a leading slash against the workspace root, not the file dir", () => {
    const resolve = createPreviewImageResolver({ baseDir: "docs/sub" });
    expect(resolve("/assets/logo.png")).toBe("/api/preview/static/assets/logo.png");
  });

  it("treats '.' as the workspace root", () => {
    const resolve = createPreviewImageResolver({ baseDir: "." });
    expect(resolve("img/x.png")).toBe("/api/preview/static/img/x.png");
  });

  it("passes absolute URLs through untouched", () => {
    const resolve = createPreviewImageResolver({ baseDir: "docs", token: "T" });
    for (const src of [
      "https://example.com/a.png",
      "http://example.com/a.png",
      "data:image/png;base64,AAAA",
      "blob:http://localhost/123",
      "//cdn.example.com/a.png",
      "#anchor",
    ]) {
      expect(resolve(src)).toBe(src);
      expect(isAbsoluteImageSrc(src)).toBe(true);
    }
    expect(isAbsoluteImageSrc("docs/a.png")).toBe(false);
  });

  it("returns an empty src unchanged instead of building a route for it", () => {
    expect(createPreviewImageResolver({})("")).toBe("");
  });
});

describe("encodePreviewPath", () => {
  it("encodes per segment so directory separators survive", () => {
    expect(encodePreviewPath("a b/c+d/e.png")).toBe("a%20b/c%2Bd/e.png");
  });
});
