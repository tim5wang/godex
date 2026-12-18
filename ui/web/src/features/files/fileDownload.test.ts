import { describe, expect, it } from "vitest";
import {
  classifyDownloadFailure,
  downloadFailureMessageKey,
  downloadLeafName,
  fileDownloadUrl,
  parseContentDispositionFilename,
} from "./fileDownload";

/**
 * These cover the parts of the download flow that are pure logic: the URL shape (both
 * execution modes), the filename header, and the failure classes. The streaming and
 * save-dialog paths need a real browser, so they are covered by the Go route tests plus
 * the manual acceptance run rather than faked here.
 */

describe("fileDownloadUrl", () => {
  it("asks for /api/files/download locally, where the webui only forwards /api/*", () => {
    // A hand-written "/files/download" would be served index.html by the SPA fallback,
    // so the prefix is pinned rather than left to the caller.
    expect(fileDownloadUrl({ path: "a.txt" })).toBe("/api/files/download?path=a.txt");
  });

  it("routes through the center proxy when a relay node is set", () => {
    const url = fileDownloadUrl({ path: "a.txt", relayNode: "node-a" });
    expect(url).toBe("/api/control/nodes/node-a/proxy/files/download?path=a.txt");
    // The center strips /api and /control/nodes/{id}/proxy, so the remainder must stay
    // prefix-free: a doubled /api or /proxy/api segment would 404 on the node.
    expect(url).not.toContain("/proxy/api/");
    expect(url).not.toContain("/api/api/");
  });

  it("encodes the path and forwards root", () => {
    const url = fileDownloadUrl({ path: "docs/中文 名.txt", root: "/w" });
    const query = new URLSearchParams(url.split("?")[1]);
    expect(query.get("path")).toBe("docs/中文 名.txt");
    expect(query.get("root")).toBe("/w");
  });

  it("omits root when it is blank", () => {
    expect(fileDownloadUrl({ path: "a.txt", root: "   " })).not.toContain("root=");
  });
});

describe("parseContentDispositionFilename", () => {
  it("prefers RFC 5987 so a Chinese name round-trips", () => {
    // Go's mime.FormatMediaType emits exactly this form for non-ASCII names.
    const header = "attachment; filename*=utf-8''%E4%B8%AD%E6%96%87%E5%90%8D.txt";
    expect(parseContentDispositionFilename(header)).toBe("中文名.txt");
  });

  it("reads the quoted form, which is what a space-containing ASCII name uses", () => {
    expect(parseContentDispositionFilename('attachment; filename="with space.bin"')).toBe("with space.bin");
  });

  it("reads the bare form", () => {
    expect(parseContentDispositionFilename("attachment; filename=noext")).toBe("noext");
  });

  it("returns null when there is no header, so the caller can fall back to the path", () => {
    expect(parseContentDispositionFilename(null)).toBeNull();
    expect(parseContentDispositionFilename("")).toBeNull();
    expect(parseContentDispositionFilename("inline")).toBeNull();
  });

  it("falls back to the plain form when RFC 5987 encoding is malformed", () => {
    // '%E4%B8' is a truncated multi-byte escape, so decodeURIComponent throws. The
    // header must still yield a usable name from its plain filename= part instead of
    // breaking the download.
    expect(parseContentDispositionFilename("attachment; filename*=utf-8''%E4%B8; filename=x.txt")).toBe("x.txt");
  });
});

describe("downloadLeafName", () => {
  it("takes the last segment", () => {
    expect(downloadLeafName("a/b/c.go")).toBe("c.go");
    expect(downloadLeafName("a\\b\\c.go")).toBe("c.go");
  });

  it("falls back for a path that names no file", () => {
    expect(downloadLeafName(".")).toBe("download");
    expect(downloadLeafName("dir/")).toBe("dir");
  });
});

describe("classifyDownloadFailure", () => {
  it("uses the relay's own failure class", () => {
    // The relay already distinguishes these, and repeating its prose to the user would
    // lose the one thing that tells them what to do next.
    expect(classifyDownloadFailure(503, { kind: "node_offline" })).toBe("node_offline");
    expect(classifyDownloadFailure(504, { kind: "timeout" })).toBe("timeout");
  });

  it("distinguishes the three node-side refusals", () => {
    expect(classifyDownloadFailure(404, { error: "no such file" })).toBe("not_found");
    expect(classifyDownloadFailure(403, { error: "permission denied" })).toBe("permission");
    expect(classifyDownloadFailure(400, { error: "adir is a directory; only files can be downloaded" })).toBe(
      "directory",
    );
  });

  it("keeps a relay hop failure separate from a missing file", () => {
    // 502 means the hop broke: retrying may work. Reading it as "not found" would tell
    // the user to stop trying when trying again is exactly the right move.
    expect(classifyDownloadFailure(502, { kind: "transport" })).toBe("relay");
  });

  it("maps auth and unknown statuses", () => {
    expect(classifyDownloadFailure(401, {})).toBe("unauthorized");
    expect(classifyDownloadFailure(500, {})).toBe("failed");
    expect(classifyDownloadFailure(400, { error: "path is required" })).toBe("failed");
  });
});

describe("downloadFailureMessageKey", () => {
  it("gives every class its own message key", () => {
    // A missing key here would render the raw dotted key in the UI, which is the exact
    // failure the i18n parity/fallback tests exist to prevent.
    const kinds = [
      "node_offline",
      "not_found",
      "permission",
      "directory",
      "timeout",
      "unauthorized",
      "relay",
      "network",
      "cancelled",
      "failed",
    ] as const;
    for (const kind of kinds) {
      expect(downloadFailureMessageKey(kind)).toBe(`files.downloadFailed_${kind}`);
    }
  });
});
