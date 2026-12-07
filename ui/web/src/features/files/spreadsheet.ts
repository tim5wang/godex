/** Shared rules for the spreadsheet preview (CSV / TSV / XLSX).
 *
 *  Why this module exists: the CSV/TSV tokenizer (delimited.ts) and the XLSX reader
 *  (xlsxReader.ts) produce rows from two completely different sources, but the panel
 *  must apply the SAME limits and report truncation the same way. Without one shared
 *  definition the two readers would drift, and "silently truncated" is exactly the
 *  failure mode the limits are here to prevent.
 *
 *  Limits are ROW/COLUMN counts, not bytes, because a table preview is bounded by what
 *  can be rendered and read: rendering 100k antd rows freezes the tab, and the peak
 *  memory is proportional to the row objects, not to the file size. The byte cap
 *  (MAX_TABLE_BYTES) is the separate, earlier guard: it stops the download before any
 *  parser sees the bytes (see tableLoad.ts).
 *
 *  The format dispatch itself (extension switch, kind type, separator) lives in
 *  spreadsheetKind.ts: the Files panel needs that decision eagerly to know which preview
 *  to mount, and importing it from here would have dragged this whole module into the
 *  panel's own chunk. It is re-exported below so callers still have one import site for
 *  everything table-related.
 */

import type { SpreadsheetKind } from "./spreadsheetKind";

export {
  delimiterForKind,
  extensionOf,
  getSpreadsheetKind,
  type SpreadsheetKind,
} from "./spreadsheetKind";


/** Rows rendered at most, HEADER ROW INCLUDED. 1000 keeps the initial render cheap
 *  while staying well above what a preview pane can usefully show. */
export const MAX_TABLE_ROWS = 1000;

/** Columns rendered at most. The Excel column limit is 16384; 200 is far more than a
 *  preview pane can show and keeps the antd column set small. */
export const MAX_TABLE_COLS = 200;

/** Bytes accepted for a table preview (8 MiB).
 *
 *  Deliberately NOT FilesPage's MAX_FILE_SIZE (500 KiB): that threshold governs the
 *  text editor, and it does not apply to the binary preview route (verified: the route
 *  streams whatever /preview/static returns, and /files/read has no size limit either).
 *  A real spreadsheet routinely exceeds 500 KiB, so reusing that number would reject
 *  ordinary files; a fixed, documented cap keeps an untrusted XLSX (zip bomb, giant
 *  shared-strings table) from being expanded in the browser at all. */
export const MAX_TABLE_BYTES = 8 * 1024 * 1024;


/** A table ready to render, with everything needed to SAY what was left out. */
export interface TableData {
  /** Column labels (the source's first row). Length === rendered column count. */
  header: string[];
  /** Body rows. Every row is padded to `header.length` so cells never shift. */
  rows: string[][];
  /** Rows present in the source, header row included (exact when the source exposes
   *  its true extent, otherwise the number actually read). */
  totalSourceRows: number;
  /** Widest row in the source, before the column cap. */
  totalSourceColumns: number;
  /** Rows rendered, header row included. */
  shownRows: number;
}

/** True when the source had more rows than were rendered. */
export function rowsTruncated(data: TableData): boolean {
  return data.totalSourceRows > data.shownRows;
}

/** True when the source had more columns than were rendered. */
export function columnsTruncated(data: TableData): boolean {
  return data.totalSourceColumns > data.header.length;
}

export interface BuildTableDataInput {
  /** Source rows with the header first. Callers should already have stopped reading
   *  past the caps; `totalSource*` still describes the whole source. */
  rows: string[][];
  totalSourceRows: number;
  totalSourceColumns: number;
  maxRows?: number;
  maxCols?: number;
}

function padRow(cells: string[], width: number): string[] {
  if (cells.length === width) return cells;
  const out = cells.slice(0, width);
  while (out.length < width) out.push("");
  return out;
}

/**
 * Turn raw source rows into a renderable table.
 *
 * The first row becomes the header (the convention every spreadsheet viewer uses, and
 * the one the previous text preview implied). A file holding only a header therefore
 * renders its column names and no body rows rather than looking empty.
 */
export function buildTableData(input: BuildTableDataInput): TableData {
  const maxRows = Math.max(1, input.maxRows ?? MAX_TABLE_ROWS);
  const maxCols = Math.max(1, input.maxCols ?? MAX_TABLE_COLS);
  // One of the capped rows is the header.
  const maxBodyRows = maxRows - 1;
  const source = input.rows.slice(0, Math.min(input.rows.length, maxRows));
  const headerRow = source[0] ?? [];
  const bodyRows = source.slice(1, 1 + maxBodyRows);

  const sourceColumns = Math.max(input.totalSourceColumns, headerRow.length);
  const width = Math.min(sourceColumns, maxCols);

  return {
    header: padRow(headerRow, width),
    rows: bodyRows.map((row) => padRow(row, width)),
    totalSourceRows: Math.max(input.totalSourceRows, source.length),
    totalSourceColumns: sourceColumns,
    shownRows: source.length,
  };
}
