import { describe, expect, it } from "vitest";
import { MAX_TABLE_COLS, MAX_TABLE_ROWS } from "./spreadsheet";
import { SpreadsheetParseError, looksLikeZip, readWorkbookTable } from "./xlsxReader";

// These tests build REAL .xlsx bytes with SheetJS and parse them with the same mini
// build the app uses. A hand-written fixture would not prove the mini bundle can read
// what a spreadsheet application writes, which is the only thing that matters here.

/** Minimal API surface for the fixture builder (the writer is not in the app path). */
type FixtureApi = {
  utils: {
    book_new(): unknown;
    aoa_to_sheet(rows: unknown[][]): unknown;
    book_append_sheet(book: unknown, sheet: unknown, name: string): void;
  };
  write(book: unknown, options: { type: "array"; bookType: "xlsx" }): ArrayBuffer;
};

async function fixtureApi(): Promise<FixtureApi> {
  const mod = (await import("xlsx/dist/xlsx.mini.min.js")) as unknown as { default?: FixtureApi };
  const api = mod.default ?? (mod as unknown as FixtureApi);
  return api;
}

/** Build an xlsx from `sheets` (name → rows) and return its bytes. */
async function buildWorkbook(sheets: Array<{ name: string; rows: unknown[][] }>): Promise<Uint8Array> {
  const xlsx = await fixtureApi();
  const book = xlsx.utils.book_new();
  for (const sheet of sheets) {
    xlsx.utils.book_append_sheet(book, xlsx.utils.aoa_to_sheet(sheet.rows), sheet.name);
  }
  const bytes = xlsx.write(book, { type: "array", bookType: "xlsx" });
  return new Uint8Array(bytes);
}

describe("looksLikeZip", () => {
  it("accepts a zip signature", () => {
    expect(looksLikeZip(new Uint8Array([0x50, 0x4b, 0x03, 0x04]))).toBe(true);
  });

  it("rejects a text file renamed to .xlsx", () => {
    expect(looksLikeZip(new TextEncoder().encode("a,b\n1,2"))).toBe(false);
  });

  it("rejects an empty buffer", () => {
    expect(looksLikeZip(new Uint8Array([]))).toBe(false);
  });
});

describe("readWorkbookTable", () => {
  it("reads a sheet's header and rows", async () => {
    const bytes = await buildWorkbook([
      { name: "Sheet1", rows: [["name", "qty"], ["apple", 3], ["pear", 5]] },
    ]);
    const workbook = await readWorkbookTable(bytes);
    expect(workbook.sheets).toHaveLength(1);
    const table = workbook.sheets[0].table;
    expect(table.header).toEqual(["name", "qty"]);
    expect(table.rows).toEqual([
      ["apple", "3"],
      ["pear", "5"],
    ]);
  });

  it("keeps every sheet and its name", async () => {
    const bytes = await buildWorkbook([
      { name: "第一页", rows: [["a"], ["1"]] },
      { name: "Summary", rows: [["b"], ["2"]] },
    ]);
    const workbook = await readWorkbookTable(bytes);
    expect(workbook.sheets.map((s) => s.name)).toEqual(["第一页", "Summary"]);
  });

  it("preserves CJK values and embedded quotes", async () => {
    const bytes = await buildWorkbook([
      { name: "S", rows: [["名称", "备注"], ["苹果", '含 "引号"'], ["香蕉", "多行\n文本"]] },
    ]);
    const table = (await readWorkbookTable(bytes)).sheets[0].table;
    expect(table.rows[0]).toEqual(["苹果", '含 "引号"']);
    expect(table.rows[1]).toEqual(["香蕉", "多行\n文本"]);
  });

  it("keeps empty cells aligned under their own column", async () => {
    const bytes = await buildWorkbook([
      { name: "S", rows: [["a", "b", "c"], ["1", "", "3"]] },
    ]);
    const table = (await readWorkbookTable(bytes)).sheets[0].table;
    expect(table.header).toEqual(["a", "b", "c"]);
    expect(table.rows[0]).toEqual(["1", "", "3"]);
  });

  it("reports the TRUE row count when the sheet is larger than the cap", async () => {
    // The whole point of reading `!fullref`: the UI must be able to say "first N of M",
    // and M has to be the real total even though `sheetRows` stopped the parse.
    const totalRows = MAX_TABLE_ROWS + 500;
    const rows: unknown[][] = [["n"]];
    for (let i = 1; i < totalRows; i += 1) rows.push([i]);
    const bytes = await buildWorkbook([{ name: "Big", rows }]);

    const table = (await readWorkbookTable(bytes)).sheets[0].table;
    expect(table.shownRows).toBe(MAX_TABLE_ROWS);
    expect(table.rows).toHaveLength(MAX_TABLE_ROWS - 1);
    expect(table.totalSourceRows).toBe(totalRows);
  });

  it("reports the TRUE column count when the sheet is wider than the cap", async () => {
    const totalCols = MAX_TABLE_COLS + 20;
    const wide = Array.from({ length: totalCols }, (_, i) => `c${i}`);
    const bytes = await buildWorkbook([{ name: "Wide", rows: [wide, wide] }]);

    const table = (await readWorkbookTable(bytes)).sheets[0].table;
    expect(table.header).toHaveLength(MAX_TABLE_COLS);
    expect(table.totalSourceColumns).toBe(totalCols);
  });

  it("rejects bytes that are not a zip container", async () => {
    const error = await readWorkbookTable(new TextEncoder().encode("a,b\n1,2")).catch((e) => e);
    expect(error).toBeInstanceOf(SpreadsheetParseError);
  });

  it("rejects a zip that is not a workbook", async () => {
    // A valid zip header with no workbook inside: the parse must fail with an error the
    // component can show, not an unhandled rejection.
    const fake = new Uint8Array([0x50, 0x4b, 0x03, 0x04, 0x00, 0x00, 0x00, 0x00]);
    const error = await readWorkbookTable(fake).catch((e) => e);
    expect(error).toBeInstanceOf(SpreadsheetParseError);
  });
});
