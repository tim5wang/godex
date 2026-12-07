import type { Extension } from "@codemirror/state";
import { localCompletion } from "./wordCompletion";

/**
 * Language identity for the Files editor.
 *
 * These are deliberately finer than "one loader per file group": TypeScript,
 * TSX, JavaScript and JSX are four different parses. Before, `ts`/`tsx` were
 * both mapped onto `javascript()` with no `typescript` flag, so TS syntax
 * (`: Type` annotations, `interface`, generics) highlighted as if it were JS —
 * generics in particular re-parsed as comparisons.
 */
export type EditorLanguageId =
  | "go"
  | "gomod"
  | "makefile"
  | "shell"
  | "properties"
  | "typescript"
  | "tsx"
  | "javascript"
  | "jsx"
  | "json"
  | "markdown"
  | "yaml"
  | "css"
  | "html"
  | "python"
  | "sql"
  | "text";

const EXTENSION_LANGUAGES: Record<string, EditorLanguageId> = {
  go: "go",
  // TypeScript family — must NOT fall through to javascript().
  ts: "typescript",
  mts: "typescript",
  cts: "typescript",
  tsx: "tsx",
  // JavaScript family.
  js: "javascript",
  mjs: "javascript",
  cjs: "javascript",
  jsx: "jsx",
  json: "json",
  jsonc: "json",
  md: "markdown",
  mdx: "markdown",
  markdown: "markdown",
  yaml: "yaml",
  yml: "yaml",
  css: "css",
  // SCSS/LESS are close enough to CSS that the CSS parser is far more useful
  // than plain text; it degrades to unhighlighted text past the first $/@ mixin.
  scss: "css",
  less: "css",
  html: "html",
  htm: "html",
  py: "python",
  sql: "sql",
  sh: "shell",
  bash: "shell",
  zsh: "shell",
  env: "shell",
  mk: "makefile",
  ini: "properties",
  properties: "properties",
  txt: "text",
  text: "text",
};

export const EDITOR_LANGUAGES: EditorLanguageId[] = [
  "text", "go", "gomod", "makefile", "shell", "properties", "typescript", "tsx",
  "javascript", "jsx", "json", "markdown", "yaml", "css", "html", "python", "sql",
];

export function languageLabel(id: EditorLanguageId): string {
  return id === "gomod" ? "go.mod (basic)" : id === "makefile" ? "Makefile (basic)" : id;
}

/** File names first, extensions second; unknown formats stay text (no guessing). */
export function detectLanguage(path: string): EditorLanguageId {
  const base = (path.split(/[\\/]/).pop() ?? path).toLowerCase();
  if (base === "go.mod" || base === "go.work") return "gomod";
  if (/^(?:gnu)?makefile(?:\..+)?$/.test(base)) return "makefile";
  if (base === ".env" || base.startsWith(".env.")) return "shell";
  const dot = base.lastIndexOf(".");
  // A dotfile (".gitignore") has no extension; only a dot past index 0 counts.
  const ext = dot > 0 ? base.slice(dot + 1).toLowerCase() : "";
  return EXTENSION_LANGUAGES[ext] ?? "text";
}

/** True when the language has no parser and the editor shows plain text. */
export function isPlainTextLanguage(id: EditorLanguageId): boolean {
  return id === "text";
}

/**
 * Load the CodeMirror language support for `id`.
 *
 * Every branch is a dynamic import so the language parsers stay out of the
 * entry chunk (the editor itself is lazy for the same reason).
 *
 * Each branch also appends `localCompletion(...)` AFTER the language's own support.
 * `EditorState.languageDataAt` collects `autocomplete` providers in extension order, so
 * appending keeps the buffer-derived sources below the language's own: they can only add
 * candidates it did not offer. `keys: true` is set for JSON and YAML because those two
 * packages register no `autocomplete` data at all (checked against the installed
 * packages, not assumed), so the document's own `key:` names are the only structure
 * available there; YAML additionally boosts keys at the cursor's indentation level.
 */
export async function loadLanguageSupport(id: EditorLanguageId): Promise<Extension | null> {
  switch (id) {
    case "go":
    case "gomod":
      // Basic Go tokens, not a full module-file grammar. Indentation supplies
      // folding for require/replace/use blocks independently of the parser.
      // lang-go registers its own keyword/snippet and local-variable sources; the
      // word source below is only a fallback under them.
      return [(await import("@codemirror/lang-go")).go(), localCompletion()];
    case "makefile":
    case "shell": {
      // Make recipes share shell tokens (comments, strings, variables). This is
      // deliberately labelled basic, not a complete GNU Make grammar.
      const { StreamLanguage } = await import("@codemirror/language");
      return [StreamLanguage.define((await import("@codemirror/legacy-modes/mode/shell")).shell), localCompletion()];
    }
    case "properties": {
      const { StreamLanguage } = await import("@codemirror/language");
      return [StreamLanguage.define((await import("@codemirror/legacy-modes/mode/properties")).properties), localCompletion()];
    }
    case "typescript":
      return [(await import("@codemirror/lang-javascript")).javascript({ typescript: true }), localCompletion()];
    case "tsx":
      // TSX needs BOTH flags: typescript for the type syntax, jsx for the
      // element syntax. Setting only one makes half the file parse as errors.
      return [(await import("@codemirror/lang-javascript")).javascript({ typescript: true, jsx: true }), localCompletion()];
    case "jsx":
      return [(await import("@codemirror/lang-javascript")).javascript({ jsx: true }), localCompletion()];
    case "javascript":
      return [(await import("@codemirror/lang-javascript")).javascript(), localCompletion()];
    case "json":
      // lang-json registers no autocomplete data: the document's own keys are the only
      // source until card B exposes the backend LSP to the frontend.
      return [(await import("@codemirror/lang-json")).json(), localCompletion({ keys: true })];
    case "markdown":
      return [(await import("@codemirror/lang-markdown")).markdown(), localCompletion()];
    case "yaml":
      // Sibling keys first: a key at the cursor's own indentation is the likely intent,
      // not one from an unrelated (deeper or shallower) block.
      return [(await import("@codemirror/lang-yaml")).yaml(), localCompletion({ keys: true, preferSameLevel: true })];
    case "css":
      return [(await import("@codemirror/lang-css")).css(), localCompletion()];
    case "html":
      return [(await import("@codemirror/lang-html")).html(), localCompletion()];
    case "python":
      return [(await import("@codemirror/lang-python")).python(), localCompletion()];
    case "sql":
      // sql() already registers keywordCompletionSource for its dialect (plus schema
      // completion when a schema is passed; this repo passes none). Verified rather than
      // assumed: editorLanguage.test.ts asserts real keyword options come back.
      return [(await import("@codemirror/lang-sql")).sql(), localCompletion()];
    case "text":
      // Plain text has no parser, but it is exactly where buffer-derived completion is
      // the only option, so it gets the generic source instead of nothing.
      return localCompletion();
    default:
      return null;
  }
}
