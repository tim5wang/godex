/** Rectangular cell selection for the table preview, as pure data.
 *
 *  Why coordinates and not the DOM: with `scroll.y` set, antd (via @rc-component/table)
 *  renders the header and the body as two SEPARATE `<table>` containers, so a native
 *  drag across a header and a data row cannot produce one DOM Range — the browser stops
 *  the selection at the container boundary. A spreadsheet-style selection therefore has
 *  to be modelled as (row, column) pairs and the visual highlight applied per cell. This
 *  module holds the whole coordinate model so it can be tested without a DOM.
 *
 *  ROW 0 IS THE HEADER ROW. Body row `i` of `TableData.rows` is grid row `i + 1`. That is
 *  the same numbering the user sees (every spreadsheet numbers the header as a row), and
 *  it is what makes "a selection that spans the header exports the header as an ordinary
 *  row" a simple slice instead of a special case.
 */

/** One cell, addressed by grid row and column (both zero-based). */
export interface CellPos {
  row: number;
  col: number;
}

/** An inclusive rectangle of cells. Always normalised: `r0 <= r1` and `c0 <= c1`. */
export interface CellRange {
  r0: number;
  r1: number;
  c0: number;
  c1: number;
}

/** The rectangle spanned by the press point (anchor) and the current pointer (focus).
 *
 *  Order-independent on purpose: dragging up-left is as legitimate as dragging down-right,
 *  and the anchor stays where the press happened so a drag can be reversed without
 *  restarting. */
export function normalizeRange(anchor: CellPos, focus: CellPos): CellRange {
  return {
    r0: Math.min(anchor.row, focus.row),
    r1: Math.max(anchor.row, focus.row),
    c0: Math.min(anchor.col, focus.col),
    c1: Math.max(anchor.col, focus.col),
  };
}

/** Cut a rectangle down to the cells that actually exist, or null when none do.
 *
 *  Defensive rather than decorative: the pointer can be released after the table shrank
 *  (a reload brought a shorter file), and a stale range must not be exported or used to
 *  look up cells that are no longer there. A range that OVERLAPS the table is clamped to
 *  it; a range that lies entirely outside is rejected outright, because exporting the
 *  last row of a shorter table would claim the user copied something they did not. */
export function clampRange(range: CellRange, rowCount: number, colCount: number): CellRange | null {
  if (rowCount <= 0 || colCount <= 0) return null;
  if (range.r0 >= rowCount || range.c0 >= colCount) return null;
  if (range.r1 < 0 || range.c1 < 0) return null;
  return {
    r0: Math.max(0, Math.min(range.r0, rowCount - 1)),
    r1: Math.max(0, Math.min(range.r1, rowCount - 1)),
    c0: Math.max(0, Math.min(range.c0, colCount - 1)),
    c1: Math.max(0, Math.min(range.c1, colCount - 1)),
  };
}

export function cellInRange(range: CellRange, row: number, col: number): boolean {
  return row >= range.r0 && row <= range.r1 && col >= range.c0 && col <= range.c1;
}

export function rangesEqual(a: CellRange, b: CellRange): boolean {
  return a.r0 === b.r0 && a.r1 === b.r1 && a.c0 === b.c0 && a.c1 === b.c1;
}

/** Dimensions of a selection, as reported to the user after a copy. */
export function rangeSize(range: CellRange): { rows: number; cols: number } {
  return { rows: range.r1 - range.r0 + 1, cols: range.c1 - range.c0 + 1 };
}

/** The rectangle covering every rendered cell, header row included. */
export function wholeTableRange(rowCount: number, colCount: number): CellRange | null {
  if (rowCount <= 0 || colCount <= 0) return null;
  return { r0: 0, r1: rowCount - 1, c0: 0, c1: colCount - 1 };
}

/** The full height of the given columns — what a header click selects. */
export function columnBandRange(firstCol: number, lastCol: number, rowCount: number): CellRange | null {
  if (rowCount <= 0) return null;
  return {
    r0: 0,
    r1: rowCount - 1,
    c0: Math.min(firstCol, lastCol),
    c1: Math.max(firstCol, lastCol),
  };
}

/** Read a cell's `data-row` / `data-col` dataset values into a position.
 *
 *  Kept separate from the event handlers so the "is this really a coordinate" rule is
 *  testable: anything non-numeric or negative is rejected instead of being coerced by
 *  `Number()` into NaN or a bogus 0. */
export function parseCellCoords(
  rowText: string | null | undefined,
  colText: string | null | undefined,
): CellPos | null {
  const row = parseIndex(rowText);
  const col = parseIndex(colText);
  if (row === null || col === null) return null;
  return { row, col };
}

function parseIndex(text: string | null | undefined): number | null {
  if (typeof text !== "string" || text === "") return null;
  if (!/^\d+$/.test(text)) return null;
  const value = Number(text);
  return Number.isSafeInteger(value) ? value : null;
}
