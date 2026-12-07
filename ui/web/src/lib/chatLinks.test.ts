import { describe, expect, it } from "vitest";
import { classifyChatLink, isDevServerURL, isWorkspaceRelativePath, normalizeWorkspaceFilePath } from "./chatLinks";

// Two behaviours are worth locking down here, because both are easy to regress
// into something visibly wrong:
//   1. Only EXPLICIT links are classified. A bare path-shaped word in prose is
//      never turned into a link (the caller must not call us for plain text),
//      so the classifier itself must be strict about what it accepts.
//   2. Anything that is not a plain workspace-relative path must fall through
//      to the default anchor behaviour rather than switching docks. A `..`
//      escape or an absolute path outside the workspace would otherwise make
//      the Files panel try to read outside its root.

const WORKSPACE = "/Users/dev/project";

describe("isDevServerURL", () => {
  it("recognises localhost / 127.0.0.1 with a port", () => {
    expect(isDevServerURL("http://localhost:5173")).toBe(true);
    expect(isDevServerURL("http://127.0.0.1:3000/")).toBe(true);
    expect(isDevServerURL("http://[::1]:8080")).toBe(true);
  });

  it("rejects remote hosts and portless loopback", () => {
    expect(isDevServerURL("https://example.com")).toBe(false);
    expect(isDevServerURL("http://localhost")).toBe(false);
    expect(isDevServerURL("/index.html")).toBe(false);
  });
});

describe("normalizeWorkspaceFilePath", () => {
  it("strips the workspace prefix so the Files dock gets a relative path", () => {
    expect(normalizeWorkspaceFilePath(`${WORKSPACE}/src/main.go`, WORKSPACE)).toBe("src/main.go");
  });

  it("strips a file:// scheme", () => {
    expect(normalizeWorkspaceFilePath("file:///Users/dev/project/a.ts", WORKSPACE)).toBe("a.ts");
  });

  it("strips a copied line reference", () => {
    expect(normalizeWorkspaceFilePath("src/main.go:42", WORKSPACE)).toBe("src/main.go");
    expect(normalizeWorkspaceFilePath("src/main.go:42:7", WORKSPACE)).toBe("src/main.go");
  });

  it("strips a leading ./", () => {
    expect(normalizeWorkspaceFilePath("./docs/readme.md", WORKSPACE)).toBe("docs/readme.md");
  });
});

describe("isWorkspaceRelativePath", () => {
  it("accepts nested relative paths", () => {
    expect(isWorkspaceRelativePath("ui/web/src/App.tsx")).toBe(true);
    expect(isWorkspaceRelativePath("go.mod")).toBe(true);
  });

  it("rejects escapes, absolute paths, home paths and empty segments", () => {
    expect(isWorkspaceRelativePath("../secrets")).toBe(false);
    expect(isWorkspaceRelativePath("a/../../b")).toBe(false);
    expect(isWorkspaceRelativePath("/etc/passwd")).toBe(false);
    expect(isWorkspaceRelativePath("~/notes.md")).toBe(false);
    expect(isWorkspaceRelativePath("a//b")).toBe(false);
    expect(isWorkspaceRelativePath("")).toBe(false);
  });
});

describe("classifyChatLink", () => {
  it("routes http(s) URLs to the Preview dock", () => {
    expect(classifyChatLink("https://example.com/docs")).toEqual({ kind: "web", url: "https://example.com/docs" });
  });

  it("keeps a dev-server URL intact so PreviewPanel can proxy it by port", () => {
    expect(classifyChatLink("http://localhost:5173/app")).toEqual({ kind: "web", url: "http://localhost:5173/app" });
  });

  it("routes a workspace-relative path to the Files dock", () => {
    expect(classifyChatLink("ui/web/src/components/MarkdownRenderer.tsx", WORKSPACE)).toEqual({
      kind: "file",
      path: "ui/web/src/components/MarkdownRenderer.tsx",
    });
  });

  it("routes an absolute workspace path to the Files dock as a relative path", () => {
    expect(classifyChatLink(`${WORKSPACE}/README.md`, WORKSPACE)).toEqual({ kind: "file", path: "README.md" });
  });

  it("falls through for other schemes so the anchor keeps its default behaviour", () => {
    expect(classifyChatLink("mailto:someone@example.com")).toBeNull();
    expect(classifyChatLink("javascript:alert(1)")).toBeNull();
    expect(classifyChatLink("data:text/html,hi")).toBeNull();
  });

  it("falls through for paths that leave the workspace", () => {
    expect(classifyChatLink("../outside.md", WORKSPACE)).toBeNull();
    expect(classifyChatLink("/etc/passwd", WORKSPACE)).toBeNull();
    expect(classifyChatLink("file:///etc/passwd", WORKSPACE)).toBeNull();
  });

  it("falls through for empty or fragment-only hrefs", () => {
    expect(classifyChatLink("")).toBeNull();
    expect(classifyChatLink("   ")).toBeNull();
  });
});
