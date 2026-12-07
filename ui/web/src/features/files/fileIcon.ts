import type { ComponentType } from "react";
import {
  BgColorsOutlined,
  CodeOutlined,
  FileImageOutlined,
  FileMarkdownOutlined,
  FileOutlined,
  FileTextOutlined,
  FileZipOutlined,
  LockOutlined,
  SafetyCertificateOutlined,
  SettingOutlined,
  ToolOutlined,
} from "@ant-design/icons";

/**
 * Per-file icons for the Files tree.
 *
 * Before, every file rendered the same `FileOutlined` regardless of type, so a tree
 * of 200 entries carried no type information at all. The mapping is deliberately
 * split out of `FileTree.tsx` and depends on nothing but the path string, so it is
 * unit-testable without rendering antd.
 *
 * Only `@ant-design/icons` icons are used (no new dependency), and shapes — not
 * just tints — differ between categories: `</>` for code, a palette for styles, a
 * gear for config, a zip for archives, a wrench for build files, a padlock for
 * lockfiles, and so on.
 *
 * Colours are NOT decided here: the category is handed to the component as a CSS
 * class (`files-tree-icon--code`), so the palette lives in `fileTree.css` next to
 * the rest of the theme and can flip with light/dark without touching TS.
 */
export type FileIconCategory =
  | "code"
  | "style"
  | "data"
  | "doc"
  | "markdown"
  | "image"
  | "archive"
  | "build"
  | "lock"
  | "license"
  | "generic";

/** Props an antd icon accepts from us: a class hook and nothing else. */
export type FileIconComponent = ComponentType<{ className?: string }>;

export interface FileIconSpec {
  Icon: FileIconComponent;
  category: FileIconCategory;
}

const CATEGORY_ICONS: Record<FileIconCategory, FileIconComponent> = {
  code: CodeOutlined,
  style: BgColorsOutlined,
  data: SettingOutlined,
  doc: FileTextOutlined,
  markdown: FileMarkdownOutlined,
  image: FileImageOutlined,
  archive: FileZipOutlined,
  build: ToolOutlined,
  lock: LockOutlined,
  license: SafetyCertificateOutlined,
  generic: FileOutlined,
};

/**
 * Extensions, lower-case, without the leading dot.
 *
 * Multi-level extensions need no special casing: only the last dot segment is read,
 * so `types.d.ts` lands on `ts` (code) and `backup.tar.gz` on `gz` (archive).
 */
const EXTENSION_CATEGORIES: Record<string, FileIconCategory> = {
  // Code. The editor (editorLanguage.ts) knows a finer split; an icon only needs
  // "this is source", so every language shares the `</>` glyph.
  ts: "code", tsx: "code", mts: "code", cts: "code",
  js: "code", jsx: "code", mjs: "code", cjs: "code",
  py: "code", pyi: "code", go: "code", rs: "code", java: "code",
  c: "code", h: "code", cc: "code", cpp: "code", cxx: "code", hpp: "code", hxx: "code", hh: "code",
  cs: "code", rb: "code", php: "code", swift: "code", kt: "code", kts: "code",
  scala: "code", sh: "code", bash: "code", zsh: "code", fish: "code",
  lua: "code", pl: "code", pm: "code", r: "code", dart: "code",
  ex: "code", exs: "code", erl: "code", hrl: "code", hs: "code", ml: "code",
  clj: "code", cljs: "code", vue: "code", svelte: "code",
  sql: "code", proto: "code", graphql: "code", gql: "code", sol: "code",
  mk: "code", gradle: "code",
  // Stylesheets.
  css: "style", scss: "style", sass: "style", less: "style", styl: "style",
  // Structured data / config.
  json: "data", jsonc: "data", json5: "data",
  yaml: "data", yml: "data", toml: "data",
  ini: "data", cfg: "data", conf: "data", properties: "data",
  env: "data", xml: "data", csv: "data", tsv: "data",
  // Prose.
  md: "markdown", markdown: "markdown", mdx: "markdown",
  txt: "doc", text: "doc", rst: "doc", log: "doc",
  // Word / PowerPoint documents. They share the prose glyph because they are documents,
  // not data: the tree only needs to say "this is a document", the preview says which.
  docx: "doc", doc: "doc", pptx: "doc", ppt: "doc",
  // Media.
  png: "image", jpg: "image", jpeg: "image", gif: "image", svg: "image",
  webp: "image", ico: "image", bmp: "image", avif: "image", tif: "image", tiff: "image",
  // Archives.
  zip: "archive", tar: "archive", gz: "archive", tgz: "archive", bz2: "archive",
  xz: "archive", rar: "archive", "7z": "archive", zst: "archive",
  // Lockfiles that are named `*.<ext>`.
  lock: "lock",
};

/**
 * Whole-name matches (already lower-cased).
 *
 * These are the files whose meaning is the name, not an extension: `Makefile`,
 * `Dockerfile`, `go.mod`, `.env`, `.gitignore`, `LICENSE`. Missing them would fall
 * back to the generic page icon, which is the bug this table exists to prevent.
 */
const NAME_CATEGORIES: Record<string, FileIconCategory> = {
  "go.mod": "build",
  "go.sum": "build",
  "go.work": "build",
  "cmakelists.txt": "build",
  containerfile: "build",
  ".dockerignore": "build",
  "package-lock.json": "lock",
  "npm-shrinkwrap.json": "lock",
  "yarn.lock": "lock",
  "pnpm-lock.yaml": "lock",
  "cargo.lock": "lock",
  "poetry.lock": "lock",
  "pipfile.lock": "lock",
  "composer.lock": "lock",
  "gemfile.lock": "lock",
  "uv.lock": "lock",
  ".gitignore": "data",
  ".gitattributes": "data",
  ".gitmodules": "data",
  ".npmignore": "data",
  ".editorconfig": "data",
  ".prettierrc": "data",
  ".eslintrc": "data",
  ".babelrc": "data",
  "license": "license",
  "license.md": "license",
  "license.txt": "license",
  "licence": "license",
  "copying": "license",
  "copying.txt": "license",
  "notice": "license",
  "unlicense": "license",
};

/** `Makefile`, `Makefile.am`, `gnu-makefile`, `Dockerfile`, `Dockerfile.dev`. */
const MAKEFILE_RE = /^(?:gnu-?)?makefile(?:\..+)?$/;
const DOCKERFILE_RE = /^dockerfile(?:\..+)?$/;

/** Classic lockfile names where the "extension" is the tool: `yarn.lock`, `a.lock`. */
function isLockName(base: string): boolean {
  return base.endsWith(".lock") && base.length > ".lock".length;
}

/**
 * Category for a file path. Accepts a bare name or any path; the directory part is
 * ignored. Case-insensitive (`App.TSX` === `app.tsx`).
 */
export function fileIconCategory(filePath: string): FileIconCategory {
  const parts = filePath.split(/[\\/]/);
  const base = (parts[parts.length - 1] ?? "").trim().toLowerCase();
  if (!base || base === "." || base === "..") return "generic";

  const byName = NAME_CATEGORIES[base];
  if (byName) return byName;
  if (MAKEFILE_RE.test(base) || DOCKERFILE_RE.test(base)) return "build";
  // `.env`, `.env.local`, `.env.production` — dotfiles, so no extension is parsed
  // below (dot index 0 never counts as a separator).
  if (base === ".env" || base.startsWith(".env.")) return "data";
  if (isLockName(base)) return "lock";

  const dot = base.lastIndexOf(".");
  // A dotfile (".gitignore") has no extension; only a dot past index 0 counts.
  const ext = dot > 0 ? base.slice(dot + 1) : "";
  if (!ext) return "generic";
  return EXTENSION_CATEGORIES[ext] ?? "generic";
}

/** Icon + category + CSS colour class for a file path. */
export function fileIcon(filePath: string): FileIconSpec & { className: string } {
  const category = fileIconCategory(filePath);
  return {
    Icon: CATEGORY_ICONS[category],
    category,
    className: `files-tree-icon files-tree-icon--${category}`,
  };
}
