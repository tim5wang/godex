/** Format dispatch for the spreadsheet preview: the smallest possible module.
 *
 *  Why this is separate from spreadsheet.ts: the Files panel decides *whether* a file is
 *  a table to know which preview to mount, and that decision has to be available BEFORE
 *  any table code loads. When this logic lived in spreadsheet.ts, the panel's eager
 *  import dragged the whole row/column builder (and its constants) into the panel's own
 *  chunk — the mandatory "no main-bundle growth from this feature" check caught it.
 *  Keeping the extension switch alone here means the panel imports a few hundred bytes
 *  and every table-building function stays behind the dynamic import.
 *
 *  Dispatch is strictly by extension. No content sniffing anywhere: a one-column CSV is
 *  indistinguishable from a one-column TSV, and guessing mangles ordinary files.
 */

export type SpreadsheetKind = "csv" | "tsv" | "xlsx" | "xls";

/** Lower-cased extension of a path's last segment. Dotfiles have no extension. */
export function extensionOf(path: string | null | undefined): string {
  if (!path) return "";
  const base = path.split(/[\\/]/).pop() ?? "";
  const dot = base.lastIndexOf(".");
  if (dot <= 0) return "";
  return base.slice(dot + 1).toLowerCase();
}

/** Which table preview a path needs, or null when it is not a table at all. */
export function getSpreadsheetKind(path: string | null | undefined): SpreadsheetKind | null {
  switch (extensionOf(path)) {
    case "csv":
      return "csv";
    case "tsv":
      return "tsv";
    case "xlsx":
      return "xlsx";
    case "xls":
      return "xls";
    default:
      return null;
  }
}

/** Field separator, decided by extension alone (`.tsv` → tab, everything else comma). */
export function delimiterForKind(kind: SpreadsheetKind): string {
  return kind === "tsv" ? "\t" : ",";
}
