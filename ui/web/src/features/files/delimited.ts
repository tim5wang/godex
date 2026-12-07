/** A character-level CSV / TSV reader for the table preview.
 *
 *  Why hand-written instead of a dependency: the formats people open in a file
 *  browser use a small, well-defined slice of RFC 4180, and the whole reader is
 *  shorter than the glue a library would need. It also keeps the preview's bundle
 *  cost at zero: this module is pure TypeScript with no imports.
 *
 *  The rules implemented here are the ones that actually break naive
 *  `line.split(",")` readers:
 *
 *    * a separator inside a quoted field is DATA, not a column break
 *      (`"a,b",c` is two cells);
 *    * `""` inside a quoted field is an escaped quote (`"say ""hi"""`);
 *    * a newline inside a quoted field is DATA, not a row break — the classic
 *      "one address cell spilled over three lines" case;
 *    * CRLF, lone CR and lone LF all end a row;
 *    * a trailing newline does not invent an extra empty row.
 *
 *  Deliberately NOT done: deducing the separator from the content. A one-column
 *  file (`value\n1\n2`) is indistinguishable from a TSV of one column, and guessing
 *  would mangle it. Callers pass the separator from the file extension.
 */

import { MAX_TABLE_COLS, MAX_TABLE_ROWS } from "./spreadsheet";

export interface DelimitedParseOptions {
  /** Field separator. `,` for CSV, `\t` for TSV. */
  delimiter: string;
  /** Rows kept in the result, header row included. */
  maxRows?: number;
  /** Fields kept per row. */
  maxColumns?: number;
}

export interface DelimitedParseResult {
  /** Stored rows (header first), already truncated to the caps. */
  rows: string[][];
  /** Every record in the source, header included — counted even past the caps so
   *  the UI can say exactly how much was left out instead of "1000+". */
  totalRows: number;
  /** Widest record in the source, counted past the column cap for the same reason. */
  totalColumns: number;
}

/**
 * Parse `text` into rows of cells.
 *
 * Scanning continues after the caps are hit (cells are simply not stored) so the
 * truncation notices can report real totals. The cost is one linear pass over text
 * that the caller has already size-capped, so it stays bounded.
 */
export function parseDelimited(text: string, options: DelimitedParseOptions): DelimitedParseResult {
  const delimiter = options.delimiter;
  if (!delimiter) {
    throw new Error("parseDelimited requires a delimiter");
  }
  const maxRows = Math.max(1, options.maxRows ?? MAX_TABLE_ROWS);
  const maxColumns = Math.max(1, options.maxColumns ?? MAX_TABLE_COLS);

  // A UTF-8 BOM would otherwise become the first header cell's first character.
  // TextDecoder normally strips it, but a caller-passed string need not have.
  const source = text.charCodeAt(0) === 0xfeff ? text.slice(1) : text;

  const rows: string[][] = [];
  let row: string[] = [];
  let field = "";
  let columnIndex = 0;
  let rowFieldCount = 0;
  let totalRows = 0;
  let totalColumns = 0;
  let storingRow = true;
  let index = 0;
  const length = source.length;

  const endField = () => {
    if (storingRow && columnIndex < maxColumns) {
      row.push(field);
    }
    field = "";
    columnIndex += 1;
    rowFieldCount += 1;
  };

  const endRow = () => {
    endField();
    totalRows += 1;
    if (rowFieldCount > totalColumns) {
      totalColumns = rowFieldCount;
    }
    if (storingRow) {
      rows.push(row);
    }
    row = [];
    columnIndex = 0;
    rowFieldCount = 0;
    storingRow = totalRows < maxRows;
  };

  while (index < length) {
    const char = source[index];

    if (char === '"' && field === "") {
      // Quoted field: everything up to the closing quote is literal, including
      // separators and newlines.
      index += 1;
      while (index < length) {
        const inner = source[index];
        if (inner === '"') {
          if (source[index + 1] === '"') {
            field += '"';
            index += 2;
            continue;
          }
          index += 1; // closing quote
          break;
        }
        if (inner === "\r") {
          // Normalise CRLF (and a lone CR) inside the field: the cell is shown on
          // one line, so a stray \r would render as a control character.
          if (source[index + 1] === "\n") index += 1;
          field += "\n";
          index += 1;
          continue;
        }
        field += inner;
        index += 1;
      }
      // Lenient about junk between a closing quote and the separator (`"a"b,`):
      // it is appended rather than rejected, so one bad row cannot hide a file.
      while (index < length) {
        const trailing = source[index];
        if (trailing === delimiter || trailing === "\n" || trailing === "\r") break;
        field += trailing;
        index += 1;
      }
      continue;
    }

    if (char === delimiter) {
      endField();
      index += 1;
      continue;
    }

    if (char === "\n" || char === "\r") {
      endRow();
      index += char === "\r" && source[index + 1] === "\n" ? 2 : 1;
      continue;
    }

    field += char;
    index += 1;
  }

  // The loop leaves the final record pending. A file ending in a newline has
  // nothing pending beyond an empty cell, and finalising that would add a phantom
  // row to every well-formed file.
  const pendingIsPhantom = rowFieldCount === 0 && field === "" && row.length === 0;
  if (!pendingIsPhantom) {
    endRow();
  }

  return { rows, totalRows, totalColumns };
}
