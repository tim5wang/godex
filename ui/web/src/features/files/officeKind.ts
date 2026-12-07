/** Extension → which Office preview to mount.
 *
 *  Deliberately its own tiny module, for the same reason as spreadsheetKind.ts: the
 *  Files panel has to make this decision EAGERLY (to pick a preview branch and to
 *  decide the default Render/Source mode), while the renderers themselves are lazy
 *  chunks. Importing the decision from a module that also imports a renderer would
 *  fold that renderer into the panel's own chunk and silently undo the lazy loading.
 *
 *  `.doc` / `.ppt` are recognised but NOT supported: they are the pre-2007 binary
 *  formats, which neither `docx-preview` nor `pptx-preview` can read. They are listed
 *  here so the panel can show "this format cannot be previewed" instead of dumping the
 *  bytes into the code editor, where they render as mojibake.
 */

export type OfficeKind = "docx" | "pptx" | "doc" | "ppt";

/** Kinds this preview can actually render. */
export type RenderableOfficeKind = Extract<OfficeKind, "docx" | "pptx">;

const EXTENSION_KINDS: Record<string, OfficeKind> = {
  docx: "docx",
  pptx: "pptx",
  doc: "doc",
  ppt: "ppt",
};

/** Last dot segment, lower-cased. Mirrors spreadsheetKind/editorLanguage. */
export function extensionOf(path: string): string {
  const base = path.slice(path.lastIndexOf("/") + 1);
  const dot = base.lastIndexOf(".");
  return dot > 0 ? base.slice(dot + 1).toLowerCase() : "";
}

/** The Office kind for a path, or null when this is not an Office file at all. */
export function getOfficeKind(path?: string | null): OfficeKind | null {
  if (!path) return null;
  return EXTENSION_KINDS[extensionOf(path)] ?? null;
}

/** True only for the kinds that have a real renderer (`.docx`, `.pptx`).
 *  Used for the Render/Source toggle and the default view mode: an unsupported legacy
 *  file must not advertise a "Render" mode it cannot honour. */
export function isRenderableOfficeKind(kind: OfficeKind | null): kind is RenderableOfficeKind {
  return kind === "docx" || kind === "pptx";
}
