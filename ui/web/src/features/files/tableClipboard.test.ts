import { describe, expect, it } from "vitest";
import { buildTableData, type TableData } from "./spreadsheet";
import {
  gridRowCount,
  markdownCell,
  selectionGrid,
  tableClipboardPayload,
  tableRowValues,
  toMarkdownTable,
  toTsv,
  tsvCell,
} from "./tableClipboard";

// Every assertion below compares the FULL output string, tabs and pipes included, because
// the failure this feature exists to prevent is a silent column shift: "contains 'a'" is
// still true when the encoder drops a quote or forgets to escape a pipe, so only an exact
// comparison can catch it.

function tableOf(rows: string[][]): TableData {
  return buildTableData({
    rows,
    totalSourceRows: rows.length,
    totalSourceColumns: rows.reduce((widest, row) => Math.max(widest, row.length), 0),
  });
}

const SMALL = tableOf([
  ["name", "qty", "note"],
  ["apple", "3", "ripe"],
  ["pear", "5", ""],
]);

describe("tsvCell (RFC 4180 quoting)", () => {
  it("leaves an ordinary value unquoted", () => {
    expect(tsvCell("apple")).toBe("apple");
  });

  it("leaves values containing only a pipe or a comma alone", () => {
    // Neither is a TSV delimiter, so quoting them would make Excel show the quotes.
    expect(tsvCell("a|b")).toBe("a|b");
    expect(tsvCell("a,b")).toBe("a,b");
  });

  it("leaves an empty value empty", () => {
    expect(tsvCell("")).toBe("");
  });

  it("quotes a value containing a tab", () => {
    expect(tsvCell("a\tb")).toBe('"a\tb"');
  });

  it("quotes a value containing a newline", () => {
    expect(tsvCell("a\nb")).toBe('"a\nb"');
  });

  it("quotes a value containing a carriage return", () => {
    expect(tsvCell("a\r\nb")).toBe('"a\r\nb"');
  });

  it("quotes a bare double quote and doubles it", () => {
    expect(tsvCell('say "hi"')).toBe('"say ""hi"""');
  });

  it("doubles quotes inside an otherwise ordinary quoted value", () => {
    expect(tsvCell('a\t"b"')).toBe('"a\t""b"""');
  });
});

describe("toTsv", () => {
  it("separates cells with tabs and records with newlines", () => {
    expect(toTsv([["a", "b"], ["1", "2"]])).toBe("a\tb\n1\t2");
  });

  it("emits the exact bytes for a whole table, header first", () => {
    expect(
      toTsv(selectionGrid(SMALL, null)),
    ).toBe("name\tqty\tnote\napple\t3\tripe\npear\t5\t");
  });

  it("has no trailing newline, so no empty record is pasted", () => {
    expect(toTsv([["a"], ["b"]]).endsWith("\n")).toBe(false);
  });

  it("keeps a quoted tab inside its cell instead of splitting it", () => {
    const table = tableOf([
      ["k", "v"],
      ["a\tb", "x"],
    ]);
    expect(toTsv(selectionGrid(table, null))).toBe('k\tv\n"a\tb"\tx');
  });

  it("keeps a quoted newline inside its cell", () => {
    const table = tableOf([
      ["k", "v"],
      ["line1\nline2", "x"],
    ]);
    // Exactly two records: the newline inside the quotes must not start a third.
    expect(toTsv(selectionGrid(table, null))).toBe('k\tv\n"line1\nline2"\tx');
  });

  it("renders empty cells as adjacent separators", () => {
    expect(toTsv([["a", "", "c"]])).toBe("a\t\tc");
  });
});

describe("markdownCell (GFM escaping)", () => {
  it("escapes a pipe as backslash-pipe", () => {
    expect(markdownCell("a|b")).toBe("a\\|b");
  });

  it("uses inline HTML for a newline, which a table row cannot hold", () => {
    expect(markdownCell("a\nb")).toBe("a<br>b");
    expect(markdownCell("a\r\nb")).toBe("a<br>b");
    expect(markdownCell("a\rb")).toBe("a<br>b");
  });

  it("handles pipes and newlines in the same cell", () => {
    expect(markdownCell("x|y\nz")).toBe("x\\|y<br>z");
  });

  it("leaves ordinary text untouched", () => {
    expect(markdownCell("plain text")).toBe("plain text");
  });
});

describe("toMarkdownTable", () => {
  it("emits the header, a separator line and the data rows", () => {
    expect(toMarkdownTable([["a", "b"], ["1", "2"]])).toBe("| a | b |\n| --- | --- |\n| 1 | 2 |");
  });

  it("always emits the separator row, even with a single row", () => {
    expect(toMarkdownTable([["only"]])).toBe("| only |\n| --- |");
  });

  it("emits nothing for nothing", () => {
    expect(toMarkdownTable([])).toBe("");
  });

  it("emits the exact bytes for the whole table", () => {
    expect(toMarkdownTable(selectionGrid(SMALL, null))).toBe(
      "| name | qty | note |\n| --- | --- | --- |\n| apple | 3 | ripe |\n| pear | 5 |  |",
    );
  });

  it("escapes a pipe in the data so columns do not shift", () => {
    const table = tableOf([
      ["k", "v"],
      ["a|b", "x"],
    ]);
    expect(toMarkdownTable(selectionGrid(table, null))).toBe("| k | v |\n| --- | --- |\n| a\\|b | x |");
  });

  it("escapes a pipe in the HEADER too", () => {
    const table = tableOf([
      ["k|x", "v"],
      ["1", "2"],
    ]);
    expect(toMarkdownTable(selectionGrid(table, null))).toBe("| k\\|x | v |\n| --- | --- |\n| 1 | 2 |");
  });

  it("turns an embedded newline into <br> instead of breaking the row", () => {
    const table = tableOf([
      ["k", "v"],
      ["a\nb", "x"],
    ]);
    expect(toMarkdownTable(selectionGrid(table, null))).toBe("| k | v |\n| --- | --- |\n| a<br>b | x |");
  });
});

describe("selectionGrid range handling", () => {
  it("exports the whole table, header included, when there is no selection", () => {
    expect(selectionGrid(SMALL, null)).toEqual([
      ["name", "qty", "note"],
      ["apple", "3", "ripe"],
      ["pear", "5", ""],
    ]);
  });

  it("exports only the selected rectangle when there is one", () => {
    // Rows 1..2, columns 1..1: the qty column, body only.
    expect(selectionGrid(SMALL, { r0: 1, r1: 2, c0: 1, c1: 1 })).toEqual([["3"], ["5"]]);
  });

  it("exports the header as an ordinary row when the selection covers it", () => {
    // Rows 0..1: the header row plus one body row, columns 0..1.
    expect(selectionGrid(SMALL, { r0: 0, r1: 1, c0: 0, c1: 1 })).toEqual([
      ["name", "qty"],
      ["apple", "3"],
    ]);
  });

  it("keeps a header-only selection", () => {
    expect(toTsv(selectionGrid(SMALL, { r0: 0, r1: 0, c0: 0, c1: 2 }))).toBe("name\tqty\tnote");
  });

  it("returns nothing for an empty table", () => {
    const empty = buildTableData({ rows: [], totalSourceRows: 0, totalSourceColumns: 0 });
    expect(selectionGrid(empty, null)).toEqual([]);
  });
});

describe("gridRowCount / tableRowValues", () => {
  it("counts the header as a row", () => {
    expect(gridRowCount(SMALL)).toBe(3);
  });

  it("counts nothing when the table has no cells", () => {
    expect(gridRowCount(buildTableData({ rows: [], totalSourceRows: 0, totalSourceColumns: 0 }))).toBe(0);
  });

  it("maps grid row 0 to the header and row i to body row i-1", () => {
    expect(tableRowValues(SMALL, 0)).toEqual(["name", "qty", "note"]);
    expect(tableRowValues(SMALL, 1)).toEqual(["apple", "3", "ripe"]);
    expect(tableRowValues(SMALL, 2)).toEqual(["pear", "5", ""]);
  });
});

describe("tableClipboardPayload", () => {
  it("reports the whole table's dimensions when nothing is selected", () => {
    expect(tableClipboardPayload(SMALL, null, "tsv")).toEqual({
      text: "name\tqty\tnote\napple\t3\tripe\npear\t5\t",
      rows: 3,
      cols: 3,
    });
  });

  it("reports the selection's dimensions when a range is given", () => {
    expect(tableClipboardPayload(SMALL, { r0: 1, r1: 2, c0: 0, c1: 2 }, "tsv")).toEqual({
      text: "apple\t3\tripe\npear\t5\t",
      rows: 2,
      cols: 3,
    });
  });

  it("produces the markdown encoding for the same range", () => {
    expect(tableClipboardPayload(SMALL, { r0: 1, r1: 1, c0: 0, c1: 2 }, "markdown")).toEqual({
      text: "| apple | 3 | ripe |\n| --- | --- | --- |",
      rows: 1,
      cols: 3,
    });
  });

  it("picks the encoding from the format, not from the data", () => {
    const tsv = tableClipboardPayload(SMALL, null, "tsv").text;
    const md = tableClipboardPayload(SMALL, null, "markdown").text;
    expect(tsv).toContain("\t");
    expect(tsv).not.toContain("| --- |");
    expect(md).not.toContain("\t");
    expect(md).toContain("| --- | --- | --- |");
  });

  it("still yields a valid markdown table for a selection without the header row", () => {
    // GFM needs a header line, so the first exported row takes that role even when the
    // user did not select the real header; the separator row is what makes it render.
    expect(tableClipboardPayload(SMALL, { r0: 1, r1: 2, c0: 0, c1: 1 }, "markdown")).toEqual({
      text: "| apple | 3 |\n| --- | --- |\n| pear | 5 |",
      rows: 2,
      cols: 2,
    });
  });

  it("reports what was actually exported when the range was clamped away", () => {
    // Rows 0..2 exist; asking for 0..99 exports the three real rows, and the count says so
    // rather than echoing the impossible request back to the user.
    expect(tableClipboardPayload(SMALL, { r0: 0, r1: 99, c0: 0, c1: 0 }, "tsv")).toEqual({
      text: "name\napple\npear",
      rows: 3,
      cols: 1,
    });
  });
});
