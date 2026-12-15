import { describe, expect, it } from "vitest";
import { toolIntent, toolOutcomeNote, toolSubject, toolVerb } from "./toolIntent";

describe("toolSubject", () => {
  it("uses the command for a shell call — it is what identifies the call", () => {
    expect(toolSubject("bash", { command: "go test ./internal/tools" })).toBe("go test ./internal/tools");
  });

  it("keeps a multi-line command to one readable line", () => {
    expect(toolSubject("bash", { command: "cat <<'EOF'\nbody\nEOF" })).toBe("cat <<'EOF'");
  });

  it("pairs a search pattern with where it searched", () => {
    expect(toolSubject("grep", { pattern: "TODO", path: "internal/tools" })).toBe("TODO in internal/tools");
    expect(toolSubject("grep", { pattern: "TODO" })).toBe("TODO");
  });

  it("pairs a glob with where it looked", () => {
    expect(toolSubject("find", { pattern: "**/*_test.go", path: "ui/web" })).toBe("**/*_test.go in ui/web");
  });

  it("uses the path for a file call", () => {
    expect(toolSubject("read_file", { path: "agent/agent.go" })).toBe("agent/agent.go");
  });

  it("uses the url for a fetch", () => {
    expect(toolSubject("web_fetch", { url: "https://example.com/doc" })).toBe("https://example.com/doc");
  });

  it("returns nothing rather than guessing when the input carries no subject", () => {
    expect(toolSubject("read_file", {})).toBe("");
    expect(toolSubject("read_file", undefined)).toBe("");
    expect(toolSubject("read_file", { offset: 10 })).toBe("");
  });
});

describe("toolVerb", () => {
  it("turns identifiers into verbs a reader scans", () => {
    expect(toolVerb("read_file")).toBe("Read");
    expect(toolVerb("write_file")).toBe("Wrote");
    expect(toolVerb("edit_file")).toBe("Edited");
    expect(toolVerb("grep")).toBe("Searched");
    expect(toolVerb("bash")).toBe("Ran");
  });

  it("stays empty for a tool this build has never seen, so the row shows its name", () => {
    expect(toolVerb("some_future_tool")).toBe("");
    expect(toolVerb("")).toBe("");
  });
});

describe("toolIntent", () => {
  it("combines verb and subject", () => {
    expect(toolIntent("read_file", { path: "a.go" })).toEqual({ verb: "Read", subject: "a.go", label: "Read a.go" });
  });

  it("still says what it did when the subject is missing", () => {
    expect(toolIntent("read_file", {}).label).toBe("Read");
  });

  it("falls back to the tool name when neither is known", () => {
    expect(toolIntent("mystery", {})).toEqual({ verb: "", subject: "", label: "mystery" });
  });

  it("shows the subject alone for an unknown tool that still names a target", () => {
    expect(toolIntent("mystery", { path: "x.log" }).label).toBe("x.log");
  });
});

describe("toolOutcomeNote", () => {
  it("counts a JSON array result", () => {
    expect(toolOutcomeNote({}, '[{"a":1},{"a":2}]', "")).toBe("2 items");
  });

  it("counts a named collection in a JSON envelope", () => {
    expect(toolOutcomeNote({}, JSON.stringify({ matches: [1, 2, 3] }), "")).toBe("3 matches");
  });

  it("falls back to a line count for plain text", () => {
    expect(toolOutcomeNote({}, "a\nb\nc", "")).toBe("3 lines");
  });

  it("says nothing for a single line or an error — the error has its own place", () => {
    expect(toolOutcomeNote({}, "done", "")).toBe("");
    expect(toolOutcomeNote({}, "", "boom")).toBe("");
    expect(toolOutcomeNote({}, "a\nb", "boom")).toBe("");
  });
});
