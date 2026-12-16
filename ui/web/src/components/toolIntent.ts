/**
 * What a tool call was FOR, in one short phrase, for the chat log.
 *
 * Two sources, in strict priority order:
 *
 *  1. The model's own `description` argument. This is the best source and the
 *     reason the bash schema asks for one: a program can see that a command
 *     exists, but only the model knows what it was trying to find out. "Find
 *     TODOs in the internal packages" is a sentence a reader understands; the
 *     `cd ... && grep ...` it actually ran is not.
 *  2. A subject derived from the tool name and its input, for every call whose
 *     tool does not ask for a description (or which predates one).
 *
 * Two rules keep this honest:
 *
 *  - Never invent. A tool whose input carries nothing addressable returns an
 *    empty intent, and the row then shows its plain name rather than a
 *    confident-sounding guess.
 *  - Prefer the subject over the verb. A reader scanning a log already knows
 *    what `bash` is; what the call was about is the part that identifies it
 *    among a hundred others.
 */

type Input = Record<string, unknown> | undefined;

/** Trimmed non-empty string, or undefined. */
function str(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() ? value.trim() : undefined;
}

/** First present key, in the caller's priority order. */
function first(input: Input, keys: string[]): string | undefined {
  if (!input) {
    return undefined;
  }
  for (const key of keys) {
    const value = str(input[key]);
    if (value) {
      return value;
    }
  }
  return undefined;
}

/**
 * A command collapsed to one readable line.
 *
 * Two normalisations, both about removing what the reader already knows:
 *
 *  - A leading `cd <workspace> && ` is dropped. The workspace is shown elsewhere
 *    and is the same for every call in the session, so keeping it spent the whole
 *    width of the row on identical text — which is exactly how a log of eleven
 *    distinct commands came out looking like eleven identical ones.
 *  - Multi-line commands (heredocs, `&&` chains) are cut at the first line break:
 *    the row is one line, and the full command is one click away.
 */
function oneLine(command: string, limit = 96): string {
  const flattened = command.split("\n")[0].replace(/\s+/g, " ").trim();
  const withoutCd = flattened.replace(/^cd\s+(?:"[^"]*"|'[^']*'|\S+)\s*(?:&&|;)\s*/, "").trim();
  const text = withoutCd || flattened;
  return text.length > limit ? `${text.slice(0, limit - 1).trimEnd()}…` : text;
}

/**
 * The line the model wrote about its own call.
 *
 * This is the highest-quality subject available and the reason the bash schema
 * asks for a `description`: a program can see that a command exists, but only the
 * model knows what it was trying to find out. "Find TODOs in the internal
 * packages" is a sentence a reader understands; the `cd ... && grep ...` it ran
 * is not.
 *
 * Any tool may carry one; tools that do not are unaffected.
 */
export function modelDescription(input: Input): string {
  return first(input, ["description", "purpose", "intent"]) ?? "";
}

/**
 * The subject of a call: the file, path, pattern or command that makes this call
 * distinct from every other call to the same tool.
 */
export function toolSubject(name: string, input: Input): string {
  const tool = (name || "").toLowerCase();

  // A description beats every heuristic below, whatever the tool.
  const described = modelDescription(input);
  if (described) {
    return described;
  }

  // Shell: the command itself is the subject.
  if (tool === "bash" || tool === "shell" || tool === "sh") {
    const command = first(input, ["command", "cmd", "script"]);
    return command ? oneLine(command) : "";
  }

  // Content search: the pattern, scoped by where it was searched.
  if (tool === "grep" || tool === "search" || tool === "ripgrep") {
    const pattern = first(input, ["pattern", "query", "q"]);
    const scope = first(input, ["path", "root", "dir", "glob"]);
    if (pattern && scope) {
      return `${pattern} in ${scope}`;
    }
    return pattern || scope || "";
  }

  // File discovery: the glob, scoped by where it looked.
  if (tool === "find" || tool === "glob") {
    const pattern = first(input, ["pattern", "glob", "query"]);
    const scope = first(input, ["path", "root", "dir"]);
    if (pattern && scope) {
      return `${pattern} in ${scope}`;
    }
    return pattern || scope || "";
  }

  // Web: the URL or the query.
  if (tool === "web_fetch" || tool === "fetch") {
    return first(input, ["url", "href", "link"]) || "";
  }
  if (tool === "web_search" || tool === "lightpanda_search") {
    return first(input, ["query", "q", "pattern"]) || "";
  }

  // Everything else is addressed by path, then by whatever names the target.
  return (
    first(input, [
      "path",
      "file",
      "file_path",
      "target",
      "dir",
      "directory",
      "name",
      "url",
      "query",
      "pattern",
      "command",
    ]) || ""
  );
}

/**
 * Tools whose subject is a path, glob or command rather than prose.
 *
 * The distinction is typographic, not semantic: a path is read character by
 * character (a slash, a flag or a dot matters), so it wants the monospace face,
 * while a delegated task or a search query reads as a sentence and wants the text
 * face. Getting this wrong by applying monospace everywhere made every row look
 * like a terminal dump — which is part of why the old log was tiring to scan.
 */
const TECHNICAL_SUBJECT_TOOLS = new Set([
  "bash",
  "shell",
  "sh",
  "read_file",
  "read",
  "write_file",
  "write",
  "edit_file",
  "edit",
  "patch",
  "grep",
  "search",
  "ripgrep",
  "find",
  "glob",
  "ls",
  "list_dir",
  "attach_file",
]);

/** Should this tool's subject be set in the monospace face? */
export function isTechnicalSubject(name: string, input?: Input): boolean {
  // A model-written description is prose whatever the tool: setting it in
  // monospace would present a sentence as if it were a path.
  if (input && modelDescription(input)) {
    return false;
  }
  return TECHNICAL_SUBJECT_TOOLS.has((name || "").toLowerCase());
}

/**
 * A verb for the tool, so a row can read "Edited · src/app.ts" instead of
 * "edit_file · src/app.ts".
 *
 * Returns "" for tools without a known verb: the row then shows the raw tool name,
 * which is the correct behaviour for a name this build has never seen.
 */
export function toolVerb(name: string): string {
  switch ((name || "").toLowerCase()) {
    case "bash":
    case "shell":
    case "sh":
      return "Ran";
    case "read_file":
    case "read":
      return "Read";
    case "write_file":
    case "write":
      return "Wrote";
    case "edit_file":
    case "edit":
    case "patch":
      return "Edited";
    case "grep":
    case "search":
    case "ripgrep":
      return "Searched";
    case "find":
    case "glob":
      return "Found";
    case "ls":
    case "list_dir":
      return "Listed";
    case "web_fetch":
    case "fetch":
      return "Fetched";
    case "web_search":
    case "lightpanda_search":
      return "Searched web";
    case "attach_file":
      return "Attached";
    case "todo_write":
      return "Planned";
    case "task":
      return "Delegated";
    default:
      return "";
  }
}

export interface ToolIntent {
  /** Verb phrase, or "" when the tool is unknown. */
  verb: string;
  /** Subject: file, pattern, command. Empty when the input carries none. */
  subject: string;
  /**
   * What a one-line row should show in place of a bare tool name. Falls back to
   * the tool name so a row is never blank.
   */
  label: string;
}

/**
 * The phrase the log row leads with.
 *
 * The verb is aimed at a reader who is scanning rather than reading: it turns
 * "read_file" into "Read", which is the same information without asking them to
 * decode an identifier. The subject is kept separate so the row can weight and
 * truncate the two differently — the verb is set-back chrome, the subject is the
 * content.
 */
export function toolIntent(name: string, input: Input): ToolIntent {
  const verb = toolVerb(name);
  // The model's own line beats anything derived here: it is the only source that
  // knows why the call was made, and it is already written for a human.
  const described = modelDescription(input);
  const subject = described || toolSubject(name, input);
  if (!verb && !subject) {
    return { verb: "", subject: "", label: name || "" };
  }
  if (verb) {
    return { verb, subject, label: subject ? `${verb} ${subject}` : verb };
  }
  return { verb: "", subject, label: subject };
}

/**
 * A short "what it produced" note for the row's trailing edge, used only when the
 * tool reports a countable result. Deliberately terse: this is a size, not a
 * summary, and the full output is one click away.
 */
export function toolOutcomeNote(_input: Input, output: string | undefined, error: string | undefined): string {
  if (error && error.trim()) {
    return "";
  }
  const text = (output || "").trim();
  if (!text) {
    return "";
  }
  // Small JSON payloads are often result envelopes with a count in them; reading
  // the count is far more useful than a character length.
  if (text.startsWith("{") || text.startsWith("[")) {
    try {
      const parsed: unknown = JSON.parse(text);
      if (Array.isArray(parsed)) {
        return `${parsed.length} item${parsed.length === 1 ? "" : "s"}`;
      }
      if (parsed && typeof parsed === "object") {
        const record = parsed as Record<string, unknown>;
        for (const key of ["matches", "entries", "items", "results", "files"]) {
          const value = record[key];
          if (Array.isArray(value)) {
            return `${value.length} ${key}`;
          }
        }
      }
    } catch {
      // Not JSON after all: fall through to the line count.
    }
  }
  void output;
  const lines = text.split("\n").length;
  return lines > 1 ? `${lines} lines` : "";
}
