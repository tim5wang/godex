import { describe, expect, it } from "vitest";
import { validateNewEntry, normalizeParentDir, isCreatedFile } from "./newEntry";

// The create dialog is the only place a user can name a new path, so the rules that keep that
// path inside the selected directory live here and are asserted directly. Two of these cases
// were live bugs before this module existed: both surfaces concatenated `${dir}/${name}`
// without checking anything, so a name of "../x" wrote outside the folder the user picked and
// an empty name produced "dir/" (a request the API rejects with a bare error).

describe("newEntry name validation", () => {
  it("joins a plain name under the selected directory", () => {
    expect(validateNewEntry("file", "src/app", "main.go")).toEqual({ ok: true, name: "main.go", path: "src/app/main.go" });
    expect(validateNewEntry("folder", "src", "components")).toEqual({ ok: true, name: "components", path: "src/components" });
  });

  it("joins against the workspace root without a leading slash", () => {
    expect(validateNewEntry("file", ".", "README.md")).toEqual({ ok: true, name: "README.md", path: "README.md" });
    // "" and "/" both mean the root in the callers; neither may yield "/name".
    expect(validateNewEntry("file", "", "README.md")).toEqual({ ok: true, name: "README.md", path: "README.md" });
    expect(validateNewEntry("file", "/", "README.md")).toEqual({ ok: true, name: "README.md", path: "README.md" });
  });

  it("trims surrounding whitespace instead of creating ' x '", () => {
    expect(validateNewEntry("file", ".", "  notes.md  ")).toEqual({ ok: true, name: "notes.md", path: "notes.md" });
  });

  it("refuses an empty or blank name", () => {
    expect(validateNewEntry("file", ".", "")).toEqual({ ok: false, reason: "empty" });
    expect(validateNewEntry("folder", ".", "   ")).toEqual({ ok: false, reason: "empty" });
  });

  it("refuses a name containing a path separator", () => {
    // A separator would silently create a nested path the dialog never showed.
    expect(validateNewEntry("file", "src", "a/b.txt")).toEqual({ ok: false, reason: "separator" });
    expect(validateNewEntry("file", "src", "a\\b.txt")).toEqual({ ok: false, reason: "separator" });
    expect(validateNewEntry("folder", "src", "a/b")).toEqual({ ok: false, reason: "separator" });
  });

  it("refuses the parent-directory references", () => {
    // ".." is the escape itself: it must never reach the API inside a joined path.
    expect(validateNewEntry("file", "src", "..")).toEqual({ ok: false, reason: "parentRef" });
    expect(validateNewEntry("file", "src", ".")).toEqual({ ok: false, reason: "parentRef" });
    expect(validateNewEntry("folder", "src", "...")).toEqual({ ok: false, reason: "parentRef" });
  });

  it("refuses control characters and reserved device names", () => {
    expect(validateNewEntry("file", ".", "a\u0000b")).toEqual({ ok: false, reason: "reserved" });
    expect(validateNewEntry("file", ".", "con")).toEqual({ ok: false, reason: "reserved" });
    expect(validateNewEntry("file", ".", "LPT1.txt")).toEqual({ ok: false, reason: "reserved" });
  });

  it("allows dots and spaces that are part of a real file name", () => {
    // A stricter rule than this would reject ".env", ".gitignore" and "my notes.md".
    expect(validateNewEntry("file", ".", ".env")).toEqual({ ok: true, name: ".env", path: ".env" });
    expect(validateNewEntry("file", ".", ".gitignore")).toEqual({ ok: true, name: ".gitignore", path: ".gitignore" });
    expect(validateNewEntry("file", ".", "my notes.md")).toEqual({ ok: true, name: "my notes.md", path: "my notes.md" });
    expect(validateNewEntry("file", ".", "console.log")).toEqual({ ok: true, name: "console.log", path: "console.log" });
  });

  it("never produces a path that escapes the selected directory", () => {
    // The invariant behind the individual cases: whatever comes back, it starts with the
    // normalized parent and carries no ".." segment of its own.
    const parents = [".", "src", "src/app", "/", ""];
    const names = ["a.txt", "..", "../x", "a/b", ".", " ", "ok-name.md"];
    for (const parent of parents) {
      for (const raw of names) {
        const result = validateNewEntry("file", parent, raw);
        if (!result.ok) continue;
        expect(result.path.startsWith("..")).toBe(false);
        expect(result.path.includes("/../")).toBe(false);
        expect(result.path.endsWith("/")).toBe(false);
        const dir = normalizeParentDir(parent);
        if (dir !== ".") expect(result.path.startsWith(`${dir}/`)).toBe(true);
      }
    }
  });
});

describe("normalizeParentDir", () => {
  it("collapses the spellings of the workspace root to '.'", () => {
    expect(normalizeParentDir("")).toBe(".");
    expect(normalizeParentDir(".")).toBe(".");
    expect(normalizeParentDir("/")).toBe(".");
    expect(normalizeParentDir("///")).toBe(".");
  });

  it("keeps a nested directory and drops only the outer slashes", () => {
    expect(normalizeParentDir("src/app")).toBe("src/app");
    expect(normalizeParentDir("/src/app/")).toBe("src/app");
  });
});

describe("isCreatedFile", () => {
  it("opens only files, never folders", () => {
    expect(isCreatedFile("file")).toBe(true);
    expect(isCreatedFile("folder")).toBe(false);
  });
});
