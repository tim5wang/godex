import { describe, expect, it } from "vitest";
import {
  MAX_TABLE_BYTES,
  MAX_TABLE_COLS,
  MAX_TABLE_ROWS,
  buildTableData,
  columnsTruncated,
  delimiterForKind,
  extensionOf,
  getSpreadsheetKind,
  rowsTruncated,
} from "./spreadsheet";

describe("getSpreadsheetKind — dispatch by extension", () => {
  it("maps the supported extensions", () => {
    expect(getSpreadsheetKind("a.csv")).toBe("csv");
    expect(getSpreadsheetKind("dir/a.tsv")).toBe("tsv");
    expect(getSpreadsheetKind("dir/sub/a.xlsx")).toBe("xlsx");
    expect(getSpreadsheetKind("a.xls")).toBe("xls");
  });

  it("is case insensitive and ignores the directory", () => {
    expect(getSpreadsheetKind("dir/MyData.CSV")).toBe("csv");
    expect(getSpreadsheetKind("/abs/path/DATA.XLSX")).toBe("xlsx");
  });

  it("returns null for non-table files", () => {
    for (const path of ["a.ts", "a.md", "a.json", "a.xlsx.bak", "csv", "a.csvx", ""]) {
      expect(getSpreadsheetKind(path), path).toBeNull();
    }
  });

  it("treats a dotfile as having no extension", () => {
    expect(getSpreadsheetKind(".csv")).toBeNull();
    expect(getSpreadsheetKind("dir/.tsv")).toBeNull();
  });

  it("handles a null path", () => {
    expect(getSpreadsheetKind(null)).toBeNull();
    expect(getSpreadsheetKind(undefined)).toBeNull();
  });
});

describe("extensionOf", () => {
  it("lower-cases the extension of the last segment", () => {
    expect(extensionOf("a/b/c.TXT")).toBe("txt");
  });

  it("ignores a dot in a directory name", () => {
    expect(extensionOf("dir.md/file")).toBe("");
  });
});

describe("delimiterForKind — strict by extension, no sniffing", () => {
  it("uses a tab for tsv and a comma for everything else", () => {
    expect(delimiterForKind("tsv")).toBe("\t");
    expect(delimiterForKind("csv")).toBe(",");
  });
});

describe("caps", () => {
  it("is 1000 rows by 200 columns", () => {
    expect(MAX_TABLE_ROWS).toBe(1000);
    expect(MAX_TABLE_COLS).toBe(200);
  });

  it("caps the parse size at 8 MiB", () => {
    expect(MAX_TABLE_BYTES).toBe(8 * 1024 * 1024);
  });
});

describe("buildTableData", () => {
  it("uses the first row as the header", () => {
    const table = buildTableData({
      rows: [
        ["name", "qty"],
        ["apple", "3"],
      ],
      totalSourceRows: 2,
      totalSourceColumns: 2,
    });
    expect(table.header).toEqual(["name", "qty"]);
    expect(table.rows).toEqual([["apple", "3"]]);
    expect(table.shownRows).toBe(2);
    expect(rowsTruncated(table)).toBe(false);
  });

  it("pads short rows so cells cannot shift under the wrong header", () => {
    const table = buildTableData({
      rows: [["a", "b", "c"], ["1"], ["", "2", "3", "extra"]],
      totalSourceRows: 3,
      totalSourceColumns: 4,
    });
    // Width comes from the widest row (4), so every row has 4 cells.
    for (const row of table.rows) {
      expect(row).toHaveLength(4);
    }
    expect(table.rows[0]).toEqual(["1", "", "", ""]);
  });

  it("keeps a header-only file's column names and no body rows", () => {
    const table = buildTableData({ rows: [["a", "b"]], totalSourceRows: 1, totalSourceColumns: 2 });
    expect(table.header).toEqual(["a", "b"]);
    expect(table.rows).toEqual([]);
  });

  it("handles an empty file", () => {
    const table = buildTableData({ rows: [], totalSourceRows: 0, totalSourceColumns: 0 });
    expect(table.header).toEqual([]);
    expect(table.rows).toEqual([]);
    expect(rowsTruncated(table)).toBe(false);
  });

  describe("row cap", () => {
    const totalRows = MAX_TABLE_ROWS + 500;
    const rows = [["h"]];
    for (let i = 1; i < totalRows; i += 1) rows.push([String(i)]);
    const table = buildTableData({ rows, totalSourceRows: totalRows, totalSourceColumns: 1 });

    it("renders at most the row cap, header included", () => {
      expect(table.header).toHaveLength(1);
      expect(table.rows).toHaveLength(MAX_TABLE_ROWS - 1);
      expect(table.shownRows).toBe(MAX_TABLE_ROWS);
    });

    it("reports the true total so the UI can say what was left out", () => {
      expect(table.totalSourceRows).toBe(totalRows);
      expect(rowsTruncated(table)).toBe(true);
    });
  });

  describe("column cap", () => {
    const totalCols = MAX_TABLE_COLS + 25;
    const header = Array.from({ length: totalCols }, (_, i) => `c${i}`);
    const table = buildTableData({ rows: [header, header], totalSourceRows: 2, totalSourceColumns: totalCols });

    it("renders at most the column cap", () => {
      expect(table.header).toHaveLength(MAX_TABLE_COLS);
      expect(table.rows[0]).toHaveLength(MAX_TABLE_COLS);
    });

    it("reports the true total so the UI can say what was left out", () => {
      expect(table.totalSourceColumns).toBe(totalCols);
      expect(columnsTruncated(table)).toBe(true);
    });
  });

  it("does not flag truncation when the source is exactly at the cap", () => {
    const header = Array.from({ length: MAX_TABLE_COLS }, (_, i) => `c${i}`);
    const table = buildTableData({
      rows: [header],
      totalSourceRows: 1,
      totalSourceColumns: MAX_TABLE_COLS,
    });
    expect(columnsTruncated(table)).toBe(false);
    expect(rowsTruncated(table)).toBe(false);
  });

  it("does not flag row truncation when the source is exactly at the cap", () => {
    const rows: string[][] = [];
    for (let i = 0; i < MAX_TABLE_ROWS; i += 1) rows.push([String(i)]);
    const table = buildTableData({ rows, totalSourceRows: MAX_TABLE_ROWS, totalSourceColumns: 1 });
    expect(table.shownRows).toBe(MAX_TABLE_ROWS);
    expect(rowsTruncated(table)).toBe(false);
  });

  it("honours explicit smaller caps (used by tests and any future setting)", () => {
    const table = buildTableData({
      rows: [["a", "b", "c"], ["1", "2", "3"]],
      totalSourceRows: 2,
      totalSourceColumns: 3,
      maxRows: 2,
      maxCols: 2,
    });
    expect(table.header).toEqual(["a", "b"]);
    expect(table.rows).toEqual([["1", "2"]]);
    expect(columnsTruncated(table)).toBe(true);
    expect(rowsTruncated(table)).toBe(false);
  });
});
