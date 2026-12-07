/** Minimal typings for SheetJS's "mini" bundle.
 *
 *  `xlsx` ships no `exports` map, so TypeScript cannot resolve the deep path
 *  `xlsx/dist/xlsx.mini.min.js` even though Vite bundles it fine. The mini bundle is
 *  the ONLY build we import: the default entry pulls the full codepage tables
 *  (~430 KB minified, including every CJK codepage) while the mini build is ~243 KB
 *  minified. Declaring just the handful of members the reader uses keeps the choice
 *  from drifting back to the heavy entry.
 */
declare module "xlsx/dist/xlsx.mini.min.js" {
  /** A worksheet: cell addresses (`A1`) plus `!`-prefixed metadata keys. */
  export interface MiniWorkSheet {
    [cell: string]: unknown;
  }

  export interface MiniWorkBook {
    SheetNames: string[];
    Sheets: Record<string, MiniWorkSheet>;
  }

  export interface MiniCellRange {
    s: { r: number; c: number };
    e: { r: number; c: number };
  }

  export interface MiniReadOptions {
    type: "array" | "buffer" | "binary" | "string";
    /** Stop reading after N rows: the in-parser guard against enormous sheets. */
    sheetRows?: number;
    /** Keep only these sheet names. */
    sheets?: string | string[];
    cellFormula?: boolean;
    cellHTML?: boolean;
    cellStyles?: boolean;
    cellNF?: boolean;
    cellDates?: boolean;
    sheetStubs?: boolean;
  }

  export interface MiniSheetToJsonOptions {
    header?: 1;
    raw?: boolean;
    defval?: string;
    blankrows?: boolean;
    range?: MiniCellRange;
  }

  export const version: string;

  export function read(data: ArrayBuffer | Uint8Array, options: MiniReadOptions): MiniWorkBook;

  export const utils: {
    sheet_to_json(sheet: MiniWorkSheet, options: MiniSheetToJsonOptions): unknown[];
    /** Decodes A1 notation (`"A1:C10"`). Present under `utils` at runtime on the mini
     *  build; there is NO top-level `decode_range` export (verified at runtime). */
    decode_range(range: string): MiniCellRange;
  };

  /** Present at runtime; the mini build does not include every writer. */
  const _default: {
    version: string;
    read: typeof read;
    utils: typeof utils;
  };
  export default _default;
}
