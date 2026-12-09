/** Turning a (possibly partial) table selection into clipboard text, in two formats.
 *
 *  Two destinations need two encodings, and neither can be produced by the browser's own
 *  Cmd+C: the native one must survive a paste into Excel / Google Sheets / a Word table,
 *  the Markdown one must survive a paste into a Markdown document. So both live here as
 *  pure string builders, away from React, and the component only decides WHICH range and
 *  which format.
 *
 *  The grid row model matches tableSelection.ts: row 0 is the header row, body row `i`
 *  is grid row `i + 1`. A selection is exported exactly as it is — including the header
 *  row when the selection covers it, which is then just one more ordinary row. Dropping
 *  it silently would make a copied selection disagree with what the user highlighted.
 */

import type { TableData } from "./spreadsheet";
import {
  clampRange,
  rangeSize,
  wholeTableRange,
  type CellRange,
} from "./tableSelection";

/** Which clipboard encoding to produce. */
export type TableCopyFormat = "tsv" | "markdown";

/** One exported cell row, in grid order (index 0 is the header row when it is included). */
export function tableRowValues(table: TableData, gridRow: number): string[] {
  if (gridRow === 0) return table.header;
  return table.rows[gridRow - 1] ?? [];
}

/** Total grid rows: the header plus the body. */
export function gridRowCount(table: TableData): number {
  return table.header.length === 0 ? 0 : table.rows.length + 1;
}

/** The cells the copy should contain, as a rectangle of strings.
 *
 *  `range === null` means "no selection": the whole table, header included. Returns an
 *  empty array when there is nothing to export, so callers cannot accidentally emit a
 *  headerless Markdown table from an empty rectangle. */
export function selectionGrid(table: TableData, range: CellRange | null): string[][] {
  const rowCount = gridRowCount(table);
  const colCount = table.header.length;
  const wanted = range ?? wholeTableRange(rowCount, colCount);
  if (wanted === null) return [];
  const clamped = clampRange(wanted, rowCount, colCount);
  if (clamped === null) return [];

  const out: string[][] = [];
  for (let row = clamped.r0; row <= clamped.r1; row += 1) {
    const values = tableRowValues(table, row);
    const cells: string[] = [];
    for (let col = clamped.c0; col <= clamped.c1; col += 1) {
      cells.push(values[col] ?? "");
    }
    out.push(cells);
  }
  return out;
}

/** Quote one TSV cell per RFC 4180, but only when it has to be quoted.
 *
 *  A spreadsheet paste treats a TAB as the field separator and a newline as the record
 *  separator, so those two characters inside a value MUST be quoted or the value silently
 *  becomes several cells. A double quote is quoted as well because the quoting convention
 *  demands it, doubling each internal quote. Everything else is emitted verbatim —
 *  quoting an ordinary value would make Excel show the quotes as part of the text. */
export function tsvCell(value: string): string {
  if (!/[\t\n\r"]/.test(value)) return value;
  return `"${value.replace(/"/g, '""')}"`;
}

/** Rows → tab-separated text, one record per line, no trailing newline.
 *
 *  No trailing newline on purpose: a stray final record would give a spreadsheet an extra
 *  empty row at the bottom of every paste. */
export function toTsv(rows: string[][]): string {
  return rows.map((cells) => cells.map(tsvCell).join("\t")).join("\n");
}

/** Escape one cell for a GFM pipe table.
 *
 *  A raw `|` would end the cell early and shift every following column, so it becomes
 *  `\|`. A newline cannot exist inside a GFM table row at all (the table ends at the
 *  first blank line, and a single newline terminates the row), so any line break is
 *  turned into `<br>` — inline HTML, which is what GFM renderers accept there. */
export function markdownCell(value: string): string {
  return value.replace(/\r\n|\r|\n/g, "<br>").replace(/\|/g, "\\|");
}

/** Rows → a complete GFM pipe table.
 *
 *  The FIRST exported row becomes the header line and a separator line of the same width
 *  follows it, because GFM does not recognise a table without one — a "headerless" export
 *  would render as a paragraph of pipes. Remaining rows are the data lines. */
export function toMarkdownTable(rows: string[][]): string {
  if (rows.length === 0) return "";
  const width = rows[0]?.length ?? 0;
  if (width === 0) return "";
  const line = (cells: string[]) => `| ${pad(cells, width).map(markdownCell).join(" | ")} |`;
  const separator = `| ${Array.from({ length: width }, () => "---").join(" | ")} |`;
  const [header, ...body] = rows;
  return [line(header ?? []), separator, ...body.map(line)].join("\n");
}

function pad(cells: string[], width: number): string[] {
  if (cells.length >= width) return cells.slice(0, width);
  const out = cells.slice();
  while (out.length < width) out.push("");
  return out;
}

export interface TableClipboardPayload {
  /** The exact text to put on the clipboard. */
  text: string;
  /** Latitude/longitude of the export, for the "copied N × M" confirmation. */
  rows: number;
  cols: number;
}

/** Build the clipboard text for a selection (null = whole table) in one format. */
export function tableClipboardPayload(
  table: TableData,
  range: CellRange | null,
  format: TableCopyFormat,
): TableClipboardPayload {
  const grid = selectionGrid(table, range);
  const text = format === "markdown" ? toMarkdownTable(grid) : toTsv(grid);
  const effective = range === null ? wholeTableRange(gridRowCount(table), table.header.length) : range;
  const size = effective === null ? { rows: 0, cols: 0 } : rangeSize(effective);
  // A selection can be clamped away by a reload; report what was actually exported.
  return {
    text,
    rows: grid.length,
    cols: grid[0]?.length ?? (size.cols === 0 ? 0 : size.cols),
  };
}
