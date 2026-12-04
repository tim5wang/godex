/** Creating a file or folder from the Files UI needs the same decision everywhere: what the
 *  typed name is allowed to be, and which absolute-in-workspace path it becomes.
 *
 *  Why this is its own module: the two Files surfaces (the dock panel and the full page)
 *  each used their own inline string concatenation, so "new file" in one place validated
 *  nothing while the other rejected empty input only by accident. The rule that matters is
 *  that a name can never escape the directory the user right-clicked: a name is a SINGLE path
 *  segment, so a separator is refused rather than silently turned into a nested path the user
 *  did not ask for. */

export type NewEntryKind = "file" | "folder";

/** Refusal reasons are codes, not sentences: the caller owns the locale. */
export type NewEntryRefusal = "empty" | "separator" | "parentRef" | "reserved";

export type NewEntryResult =
  | { ok: true; name: string; path: string }
  | { ok: false; reason: NewEntryRefusal };

/** Reserved device names Windows refuses; accepting them would create a folder that cannot
 *  be opened on a client, so they are refused up front rather than failing at write time. */
const WINDOWS_RESERVED = /^(con|prn|aux|nul|com[1-9]|lpt[1-9])(\.|$)/i;

/**
 * validateNewEntry turns a user-typed name into the path to create, or a refusal code.
 *
 * `parentDir` is the directory the action applies to ("." means the workspace root), and is
 * caller-validated — it comes from the tree node that was right-clicked, never from the input.
 * A single trailing dot is allowed inside a name ("notes.md" is fine) but a name that is only
 * dots ("." / "..") is the parent reference itself and must be refused.
 */
export function validateNewEntry(kind: NewEntryKind, parentDir: string, rawName: string): NewEntryResult {
  const name = rawName.trim();
  if (!name) {
    return { ok: false, reason: "empty" };
  }
  // A separator would make this a multi-level path; the UI states the name is one segment,
  // so accepting it would create directories the user never saw in the dialog.
  if (name.includes("/") || name.includes("\\")) {
    return { ok: false, reason: "separator" };
  }
  // "." and ".." name the parent directory itself; appending either would write over the
  // directory the user selected (or escape upward with "..").
  if (name === "." || name === ".." || /^\.+$/.test(name)) {
    return { ok: false, reason: "parentRef" };
  }
  // NUL truncates paths at the syscall boundary and control characters corrupt the tree
  // label. Both are refused as reserved rather than written and rendered.
  if (/[\u0000-\u001f]/.test(name)) {
    return { ok: false, reason: "reserved" };
  }
  if (WINDOWS_RESERVED.test(name)) {
    return { ok: false, reason: "reserved" };
  }
  const dir = normalizeParentDir(parentDir);
  return { ok: true, name, path: dir === "." ? name : `${dir}/${name}` };
}

/** normalizeParentDir collapses the spellings of "the workspace root" to "." so the join
 *  below never produces "/name" or "./name". */
export function normalizeParentDir(parentDir: string): string {
  const trimmed = (parentDir ?? "").trim().replace(/^\/+/, "").replace(/\/+$/, "");
  if (!trimmed || trimmed === ".") {
    return ".";
  }
  return trimmed;
}

/** entryKindOf tells the caller whether a created path should be opened as a file. Folders
 *  have no content to preview, so only files become the selection. */
export function isCreatedFile(kind: NewEntryKind): boolean {
  return kind === "file";
}
