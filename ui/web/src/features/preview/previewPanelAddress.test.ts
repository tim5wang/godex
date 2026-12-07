import { describe, expect, it } from "vitest";
import { buildPreviewSrc, parsePreviewAddress, previewAddressRequestKey } from "./PreviewPanel";

describe("parsePreviewAddress", () => {
  it("keeps the three existing target shapes", () => {
    expect(parsePreviewAddress("/index.html")).toEqual({ kind: "static", path: "/index.html" });
    expect(parsePreviewAddress("5173")).toEqual({ kind: "dev", port: "5173" });
    expect(parsePreviewAddress(":5173")).toEqual({ kind: "dev", port: "5173" });
    expect(parsePreviewAddress("http://localhost:5173")).toEqual({ kind: "dev", port: "5173" });
    expect(parsePreviewAddress("https://example.com/a")).toEqual({ kind: "url", url: "https://example.com/a" });
  });

  it("treats an unprefixed relative path as static, as before", () => {
    expect(parsePreviewAddress("docs/index.html")).toEqual({ kind: "static", path: "/docs/index.html" });
  });
});

describe("buildPreviewSrc", () => {
  it("still builds the static and proxy URLs", () => {
    expect(buildPreviewSrc(parsePreviewAddress("/"), { workspaceDir: "/w" })).toBe("/api/preview/static/?root=%2Fw");
    expect(buildPreviewSrc(parsePreviewAddress("5173"), {})).toBe("/api/preview/proxy/5173/");
  });

  it("embeds an external URL unchanged", () => {
    expect(buildPreviewSrc(parsePreviewAddress("https://example.com/x"), {})).toBe("https://example.com/x");
  });
});

// The controlled-address contract: a request must re-apply even when it repeats
// the same URL (the user may have typed elsewhere in between), while an
// unrelated parent re-render must NOT re-apply the last one.
describe("previewAddressRequestKey", () => {
  it("is null when the parent never requested an address", () => {
    expect(previewAddressRequestKey(undefined, undefined)).toBeNull();
    expect(previewAddressRequestKey(undefined, 3)).toBeNull();
  });

  it("distinguishes a repeated request for the same address by its id", () => {
    const first = previewAddressRequestKey("https://example.com", 1);
    const second = previewAddressRequestKey("https://example.com", 2);
    expect(first).not.toBe(second);
  });

  it("is stable across re-renders that change nothing", () => {
    expect(previewAddressRequestKey("https://example.com", 7)).toBe(previewAddressRequestKey("https://example.com", 7));
  });
});
