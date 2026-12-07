import { describe, expect, it } from "vitest";
import { parseDelimited } from "./delimited";

/** Shorthand: parse CSV with the default caps and return just the rows. */
function csv(text: string, delimiter = ","): string[][] {
  return parseDelimited(text, { delimiter }).rows;
}

describe("parseDelimited — plain rows", () => {
  it("splits on the separator", () => {
    expect(csv("a,b,c\n1,2,3")).toEqual([
      ["a", "b", "c"],
      ["1", "2", "3"],
    ]);
  });

  it("splits on tabs for TSV", () => {
    expect(csv("a\tb\n1\t2", "\t")).toEqual([
      ["a", "b"],
      ["1", "2"],
    ]);
  });

  it("keeps empty cells in the middle and at the end", () => {
    expect(csv("a,,c\n,,")).toEqual([
      ["a", "", "c"],
      ["", "", ""],
    ]);
  });

  it("does not invent a row for a trailing newline", () => {
    // The failure mode: every well-formed file gaining a phantom empty last row.
    expect(csv("a,b\n1,2\n")).toEqual([
      ["a", "b"],
      ["1", "2"],
    ]);
  });

  it("does not invent a row for several trailing newlines", () => {
    // Blank lines that were actually written ARE records; only the newline that
    // terminates the last record is not.
    expect(csv("a,b\n1,2\n\n")).toEqual([
      ["a", "b"],
      ["1", "2"],
      [""],
    ]);
  });

  it("parses a file that ends without a newline", () => {
    expect(csv("a,b\n1,2")).toEqual([
      ["a", "b"],
      ["1", "2"],
    ]);
  });

  it("returns nothing for empty input", () => {
    expect(csv("")).toEqual([]);
  });

  it("treats a single separator-only line as one wide record", () => {
    expect(csv(",")).toEqual([["", ""]]);
  });
});

describe("parseDelimited — CRLF and lone CR", () => {
  it("ends rows on CRLF without leaving \\r in the cell", () => {
    expect(csv("a,b\r\n1,2\r\n")).toEqual([
      ["a", "b"],
      ["1", "2"],
    ]);
  });

  it("ends rows on a lone CR", () => {
    expect(csv("a,b\r1,2")).toEqual([
      ["a", "b"],
      ["1", "2"],
    ]);
  });
});

describe("parseDelimited — quotes", () => {
  it("keeps a separator inside a quoted field", () => {
    expect(csv('"a,b",c')).toEqual([["a,b", "c"]]);
  });

  it("unescapes a doubled quote", () => {
    expect(csv('"say ""hi""",x')).toEqual([['say "hi"', "x"]]);
  });

  it("keeps a newline inside a quoted field", () => {
    // The classic "one address cell spilled over three lines" case: it must stay ONE
    // cell of one row, not become three rows.
    expect(csv('id,address\n1,"1 Main St\nApt 2\nSpringfield"')).toEqual([
      ["id", "address"],
      ["1", "1 Main St\nApt 2\nSpringfield"],
    ]);
  });

  it("normalises CRLF inside a quoted field to a single newline", () => {
    expect(csv('a,"x\r\ny"')).toEqual([["a", "x\ny"]]);
  });

  it("handles a quoted field holding only a separator", () => {
    expect(csv('",",","')).toEqual([[",", ","]]);
  });

  it("handles an empty quoted field", () => {
    expect(csv('"",b')).toEqual([["", "b"]]);
  });

  it("keeps a trailing separator after a quoted field", () => {
    expect(csv('"a",')).toEqual([["a", ""]]);
  });

  it("appends junk between a closing quote and the separator instead of dropping it", () => {
    // Lenient by design: one malformed row must not hide the rest of the file.
    expect(csv('"a"zz,b')).toEqual([["azz", "b"]]);
  });

  it("keeps an unterminated quoted field's content", () => {
    expect(csv('a,"unterminated')).toEqual([["a", "unterminated"]]);
  });
});

describe("parseDelimited — BOM", () => {
  it("strips a leading UTF-8 BOM from the first header cell", () => {
    expect(csv("\uFEFFname,value\n1,2")[0]).toEqual(["name", "value"]);
  });
});

describe("parseDelimited — caps and totals", () => {
  it("counts every record even when storing stops at the cap", () => {
    const text = ["h", "1", "2", "3", "4"].join("\n");
    const result = parseDelimited(text, { delimiter: ",", maxRows: 3 });
    expect(result.rows).toHaveLength(3);
    // Not 3: the UI must be able to say "of 5", so the scan continues past the cap.
    expect(result.totalRows).toBe(5);
  });

  it("counts every column even when storing stops at the cap", () => {
    const result = parseDelimited("a,b,c,d\n1,2,3,4", { delimiter: ",", maxColumns: 2 });
    expect(result.rows[0]).toEqual(["a", "b"]);
    expect(result.totalColumns).toBe(4);
  });

  it("reports the widest row, not the first row's width", () => {
    const result = parseDelimited("a\n1,2,3\n4", { delimiter: "," });
    expect(result.totalColumns).toBe(3);
    expect(result.rows[1]).toEqual(["1", "2", "3"]);
  });

  it("counts a row spanned by an embedded newline as ONE record", () => {
    const result = parseDelimited('h\n"x\ny"\nz', { delimiter: "," });
    expect(result.totalRows).toBe(3);
  });
});
