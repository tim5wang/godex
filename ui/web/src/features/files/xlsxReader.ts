/** Read an XLSX (Office Open XML) workbook into renderable tables.
 *
 *  Why this module is separate from the component: parsing is the part that can fail
 *  on untrusted input, and it must be testable without React or a DOM. The component
 *  only deals with "show this or show that error".
 *
 *  Why `xlsx/dist/xlsx.mini.min.js` and not `import * as XLSX from "xlsx"`: the default
 *  entry is the FULL build, which bundles every codepage table (~430 KB minified,
 *  ~5 MB in the unminified distribution) so legacy `.xls` files in any CJK encoding can
 *  be decoded. The mini build is ~243 KB minified and covers xlsx, which is what this
 *  preview targets. The size difference is the entire reason this import path is
 *  spelled out, so nothing here should ever switch back to the bare specifier.
 *
 *  Security notes, because an XLSX is a zip of XML written by a stranger:
 *   * the caller size-caps the bytes BEFORE calling in (MAX_TABLE_BYTES), so a zip
 *     bomb cannot even reach this parser;
 *   * `sheetRows` bounds the row scan inside the parser, which is what stops a
 *     "50 million empty rows" sheet from being materialised;
 *   * `cellHTML`/`cellStyles`/`cellFormula` are off: they are extra XML parsing for
 *     data this read-only preview never shows;
 *   * `.xls` and other non-xlsx formats are rejected by extension before this point
 *     (the mini build cannot parse them at all).
 */

import {
  MAX_TABLE_COLS,
  MAX_TABLE_ROWS,
  buildTableData,
  type TableData,
} from "./spreadsheet";

/** The subset of the SheetJS API this reader uses, taken from the module's own types. */
type MiniXlsxApi = typeof import("xlsx/dist/xlsx.mini.min.js").default;

/** One sheet of a parsed workbook. */
export interface WorkbookSheet {
  name: string;
  table: TableData;
}

export interface WorkbookTable {
  sheets: WorkbookSheet[];
}

export class SpreadsheetParseError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "SpreadsheetParseError";
  }
}

/** Cheap "is this really a zip container" check.
 *
 *  An xlsx file is a zip, so it starts with `PK\x03\x04`. Checking it first turns a
 *  mislabelled file (a CSV renamed to .xlsx, an HTML error page saved by a browser)
 *  into a clear message instead of a parser exception with a byte offset in it. */
export function looksLikeZip(bytes: Uint8Array): boolean {
  return bytes.length >= 4 && bytes[0] === 0x50 && bytes[1] === 0x4b && bytes[2] === 0x03 && bytes[3] === 0x04;
}

function isCellRange(value: unknown): value is { s: { r: number; c: number }; e: { r: number; c: number } } {
  if (!value || typeof value !== "object") return false;
  const range = value as { s?: unknown; e?: unknown };
  return !!range.s && !!range.e;
}

/** Decode a worksheet's used range.
 *
 *  SheetJS stores `!ref` / `!fullref` as A1 NOTATION STRINGS (`"A1:C10"`) by default; the
 *  decoded `{s,e}` object form only appears with its `ranges` option. Handling just the
 *  object form silently lost the true extent and made the row total fall back to the
 *  number of rows `sheetRows` had already clipped — i.e. the "only the first N of M"
 *  notice would have under-reported M. Both forms are accepted so the option cannot
 *  break this again. */
function decodeUsedRange(
  XLSX: MiniXlsxApi,
  value: unknown,
): { s: { r: number; c: number }; e: { r: number; c: number } } | null {
  if (typeof value === "string" && value !== "") {
    try {
      return XLSX.utils.decode_range(value);
    } catch {
      return null;
    }
  }
  return isCellRange(value) ? value : null;
}

/**
 * Parse workbook bytes into capped tables, one per sheet.
 *
 * `sheetRows` is set to MAX_TABLE_ROWS + 1 because SheetJS counts data rows it reads,
 * and the preview needs one spare row to tell "exactly at the limit" from "there was
 * more". The true extent still comes from the worksheet's `!fullref`, which SheetJS
 * keeps even when `sheetRows` stops the read — that is what makes an exact
 * "only the first N of M rows" notice possible.
 */
export async function readWorkbookTable(bytes: Uint8Array): Promise<WorkbookTable> {
  if (!looksLikeZip(bytes)) {
    throw new SpreadsheetParseError("not a zip container (an .xlsx file starts with PK)");
  }

  // Loaded here (not at module top level) so the ~243 KB parser is only fetched when a
  // workbook is actually opened. The component is lazy too; this keeps the chunk from
  // being pulled in by anything that merely imports this module.
  const mod = (await import("xlsx/dist/xlsx.mini.min.js")) as unknown as {
    default?: MiniXlsxApi;
    read?: MiniXlsxApi["read"];
    utils?: MiniXlsxApi["utils"];
  };
  // The browser build is UMD: the ESM namespace exposes ONLY `default` (verified at
  // runtime), so reading `mod.read` would be undefined.
  const XLSX = mod.default ?? (mod as unknown as MiniXlsxApi);

  let workbook;
  try {
    workbook = XLSX.read(bytes, {
      type: "array",
      // +1 row: enough to distinguish "exactly the cap" from "truncated".
      sheetRows: MAX_TABLE_ROWS + 1,
      cellFormula: false,
      cellHTML: false,
      cellStyles: false,
      cellNF: false,
      cellDates: true,
      // Empty cells stay absent instead of becoming placeholder objects, which keeps
      // memory proportional to the data rather than to the used range.
      sheetStubs: false,
    });
  } catch (error) {
    throw new SpreadsheetParseError(error instanceof Error ? error.message : String(error));
  }

  const sheetNames = workbook?.SheetNames ?? [];
  if (sheetNames.length === 0) {
    throw new SpreadsheetParseError("workbook contains no sheets");
  }

  const sheets: WorkbookSheet[] = [];
  for (const name of sheetNames) {
    const sheet = workbook.Sheets[name];
    if (!sheet) continue;
    // `!fullref` is the source range before `sheetRows` clipped it; `!ref` is the
    // clipped one. Prefer the former so the row total is the real one.
    const fullRange = decodeUsedRange(XLSX, sheet["!fullref"]) ?? decodeUsedRange(XLSX, sheet["!ref"]);

    let raw: unknown[] = [];
    try {
      raw = XLSX.utils.sheet_to_json(sheet, {
        header: 1,
        // `raw: false` formats numbers/dates the way the cell displays them, which is
        // what a preview must show (0.30000000000000004 is not a useful cell).
        raw: false,
        defval: "",
        blankrows: true,
      });
    } catch (error) {
      throw new SpreadsheetParseError(
        `sheet ${JSON.stringify(name)}: ${error instanceof Error ? error.message : String(error)}`,
      );
    }

    // Every row from sheet_to_json is an array under `header: 1`; coercion below keeps
    // a stray non-array (a malformed sheet) from crashing the whole preview.
    const rows: string[][] = raw.map((row) => (Array.isArray(row) ? row.map((cell) => (cell == null ? "" : String(cell))) : []));

    const totalSourceRows = fullRange ? Math.max(0, fullRange.e.r - fullRange.s.r + 1) : rows.length;
    const totalSourceColumns = fullRange ? Math.max(0, fullRange.e.c - fullRange.s.c + 1) : Math.max(0, ...rows.map((r) => r.length));

    sheets.push({
      name,
      table: buildTableData({
        rows,
        totalSourceRows,
        totalSourceColumns,
        maxRows: MAX_TABLE_ROWS,
        maxCols: MAX_TABLE_COLS,
      }),
    });
  }

  if (sheets.length === 0) {
    throw new SpreadsheetParseError("no readable sheets in this workbook");
  }
  return { sheets };
}
