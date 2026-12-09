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

describe("TableGrid selection affordances", () => {
  const TABLE = buildTableData({
    rows: [
      ["name", "qty"],
      ["apple", "3"],
      ["pear", "5"],
    ],
    totalSourceRows: 3,
    totalSourceColumns: 2,
  });

  it("tags every cell with its grid coordinates, header row included", async () => {
    // The coordinates are what the drag handlers read back from the DOM. Row 0 is the
    // header, so the header cells and the body cells can be addressed as one rectangle
    // even though antd renders them in two separate containers.
    const { TableGrid } = await import("./TableGrid");
    const html = renderToStaticMarkup(<TableGrid data={TABLE} emptyLabel="empty" />);
    expect(html).toContain('data-row="0" data-col="0"');
    expect(html).toContain('data-row="0" data-col="1"');
    expect(html).toContain('data-row="1" data-col="0"');
    expect(html).toContain('data-row="2" data-col="1"');
  });

  it("offers a copy button for each encoding", async () => {
    const { TableGrid } = await import("./TableGrid");
    const html = renderToStaticMarkup(<TableGrid data={TABLE} emptyLabel="empty" />);
    expect(html).toContain('data-testid="files-table-copy-excel"');
    expect(html).toContain('data-testid="files-table-copy-markdown"');
    expect(html).toContain("Copy (Excel)");
    expect(html).toContain("Copy (Markdown)");
  });

  it("uses the supplied translator for the toolbar and the status line", async () => {
    const { TableGrid } = await import("./TableGrid");
    const t = (key: string, _vars?: Record<string, string | number>) =>
      ({ "files.tableCopyExcel": "复制（Excel）", "files.tableNoSelection": "未选择单元格。" })[key] ?? "";
    const html = renderToStaticMarkup(<TableGrid data={TABLE} emptyLabel="empty" t={t} />);
    expect(html).toContain("复制（Excel）");
    expect(html).toContain("未选择单元格。");
    // A missing key must fall back to the built-in English, never to a raw key or "".
    expect(html).toContain("Copy (Markdown)");
  });

  it("keeps the alternating row class and the empty state intact", async () => {
    const { TableGrid } = await import("./TableGrid");
    const html = renderToStaticMarkup(<TableGrid data={TABLE} emptyLabel="empty" />);
    // Row 1 of the body is odd → striped, row 0 is not.
    expect(html).toContain("files-table-row-alt");
    expect(html).toContain("ant-table-cell-ellipsis");

    const empty = buildTableData({ rows: [], totalSourceRows: 0, totalSourceColumns: 0 });
    const emptyHtml = renderToStaticMarkup(<TableGrid data={empty} emptyLabel="Nothing here." t={() => ""} />);
    expect(emptyHtml).toContain("Nothing here.");
    // No toolbar and no copy buttons for a table that holds nothing to copy.
    expect(emptyHtml).not.toContain("files-table-copy-excel");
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
