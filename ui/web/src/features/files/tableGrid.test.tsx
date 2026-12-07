import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { MAX_TABLE_COLS, buildTableData } from "./spreadsheet";
import { tableTruncationMessages } from "./TableGrid";

// The requirement is "never truncate silently". That is a property of the notice
// decision, so it is asserted here directly rather than through a rendered antd table
// (which needs a DOM and would only re-assert that antd draws what it is given).

const ROWS = "Showing the first {shown} of {total} rows";
const COLS = "Showing the first {shown} of {total} columns";

describe("tableTruncationMessages", () => {
  it("says nothing when the whole table fits", () => {
    const table = buildTableData({
      rows: [
        ["a", "b"],
        ["1", "2"],
      ],
      totalSourceRows: 2,
      totalSourceColumns: 2,
    });
    expect(tableTruncationMessages(table, ROWS, COLS)).toEqual([]);
  });

  it("reports the exact row counts when rows were clipped", () => {
    const rows = [["h"]];
    for (let i = 1; i < 1500; i += 1) rows.push([String(i)]);
    const table = buildTableData({ rows, totalSourceRows: 1500, totalSourceColumns: 1 });
    const [message] = tableTruncationMessages(table, ROWS, COLS);
    expect(message).toBe("Showing the first 1000 of 1500 rows");
  });

  it("reports the exact column counts when columns were clipped", () => {
    const wide = Array.from({ length: MAX_TABLE_COLS + 5 }, (_, i) => `c${i}`);
    const table = buildTableData({ rows: [wide], totalSourceRows: 1, totalSourceColumns: wide.length });
    const [message] = tableTruncationMessages(table, ROWS, COLS);
    expect(message).toBe(`Showing the first ${MAX_TABLE_COLS} of ${MAX_TABLE_COLS + 5} columns`);
  });

  it("reports both limits when both were hit", () => {
    const wide = Array.from({ length: MAX_TABLE_COLS + 2 }, (_, i) => `c${i}`);
    const rows = [wide];
    for (let i = 1; i < 1200; i += 1) rows.push(wide);
    const table = buildTableData({ rows, totalSourceRows: 1200, totalSourceColumns: wide.length });
    expect(tableTruncationMessages(table, ROWS, COLS)).toHaveLength(2);
  });

  it("never leaves a placeholder unsubstituted", () => {
    const rows = [["h"]];
    for (let i = 1; i < 1200; i += 1) rows.push([String(i)]);
    const table = buildTableData({ rows, totalSourceRows: 1200, totalSourceColumns: 1 });
    for (const message of tableTruncationMessages(table, ROWS, COLS)) {
      expect(message).not.toContain("{");
    }
  });
});

describe("TableLoading", () => {
  it("renders its label as visible text", async () => {
    // A bare <Spin description> shows no text in antd v6, which is why this wrapper
    // exists; the assertion is that the label reaches the markup at all.
    const { TableLoading } = await import("./TableGrid");
    const html = renderToStaticMarkup(<TableLoading label="Loading table…" />);
    expect(html).toContain("Loading table…");
  });
});

describe("TableGrid rendering", () => {
  it("renders the header cells and body cells, padded to the same width", async () => {
    const { TableGrid } = await import("./TableGrid");
    const table = buildTableData({
      rows: [
        ["name", "qty", "note"],
        ["apple", "3", ""],
        ["pear", "5", "ripe"],
      ],
      totalSourceRows: 3,
      totalSourceColumns: 3,
    });
    const html = renderToStaticMarkup(<TableGrid data={table} emptyLabel="empty" />);
    // Header
    expect(html).toContain("name");
    expect(html).toContain("qty");
    expect(html).toContain("note");
    // Body (antd renders each cell's content)
    expect(html).toContain("apple");
    expect(html).toContain("ripe");
    // The empty cell is still a cell, so columns cannot shift.
    expect((html.match(/<td/g) ?? []).length).toBeGreaterThanOrEqual(9);
  });

  it("renders the empty label instead of a table when there are no cells", async () => {
    const { TableGrid } = await import("./TableGrid");
    const table = buildTableData({ rows: [], totalSourceRows: 0, totalSourceColumns: 0 });
    const html = renderToStaticMarkup(<TableGrid data={table} emptyLabel="This table has no cells." />);
    expect(html).toContain("This table has no cells.");
    expect(html).not.toContain("<table");
  });
});
