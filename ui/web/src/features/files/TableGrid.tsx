/** The one place a parsed table turns into an antd `Table`.
 *
 *  Shared by the CSV/TSV and the XLSX renderers: both produce the same `TableData`, and
 *  a second copy of this markup would let the two previews drift apart (different
 *  truncation notices, different empty states). It lives OUTSIDE the lazy modules but is
 *  only reachable from them, because both importers are dynamic — so antd's `Table` still
 *  never enters a chunk that would have avoided it.
 *
 *  Rendering is read-only and virtual-free on purpose: the row/column caps keep the
 *  rendered cell count bounded (1000 × 200 worst case, and the caps are enforced when the
 *  data is built), so a plain table is enough and pagination would hide rows the user
 *  just asked to see.
 *
 *  Selection: a spreadsheet preview is only useful if a rectangle of cells can be lifted
 *  out of it, and the browser's own selection cannot do that here — with `scroll.y` antd
 *  renders the header and the body as two SEPARATE containers, so a drag across them
 *  cannot produce one DOM Range. The selection is therefore modelled in cell coordinates
 *  (see tableSelection.ts) and the highlight is applied as a per-cell class. Two encodings
 *  are offered because the paste destinations differ: TSV for Excel / Sheets / a Word
 *  table, and a GFM pipe table for a Markdown document (see tableClipboard.ts).
 */

import { useEffect, useRef, useState } from "react";
import { Alert, Button, Space, Spin, Table } from "antd";
import { writeClipboardText } from "../../lib/clipboard";
import { columnsTruncated, rowsTruncated, type TableData } from "./spreadsheet";
import {
  cellInRange,
  columnBandRange,
  normalizeRange,
  parseCellCoords,
  rangeSize,
  rangesEqual,
  type CellPos,
  type CellRange,
} from "./tableSelection";
import { tableClipboardPayload, type TableCopyFormat } from "./tableClipboard";
import "./tableGrid.css";

/** Centred spinner with a visible label.
 *
 *  antd v6 renders `Spin`'s own description/tip only when the spinner wraps content, so a
 *  bare `<Spin description=… />` shows a spinner with no text. The label is rendered as
 *  its own element instead, which also keeps the text selectable and translatable. */
export function TableLoading({ label }: { label: string }) {
  return (
    <div
      style={{ display: "grid", height: "100%", placeItems: "center", gap: 8, alignContent: "center" }}
      data-testid="files-table-loading"
    >
      <Spin size="small" />
      <span style={{ color: "var(--text-secondary, #8b949e)", fontSize: 12 }}>{label}</span>
    </div>
  );
}

/** Fixed viewport height for the table body.
 *
 *  antd's `virtual` mode requires numeric `scroll.y`, and measuring the flex parent with
 *  a ResizeObserver buys little here: the preview pane is either tall enough for this or
 *  the user scrolls the page. Keeping it a constant also keeps the component renderable
 *  in a test env without layout. */
const TABLE_VIEWPORT_HEIGHT = 420;

/** Cell width estimate used to size columns before any content is laid out. */
const CHAR_PX = 7.4;
const MIN_COL_PX = 72;
const MAX_COL_PX = 320;

function columnWidth(header: string, sample: string[]): number {
  let longest = header.length;
  for (const cell of sample) {
    if (cell.length > longest) longest = cell.length;
    // A long minified blob should not make one column swallow the pane.
    if (longest > 60) break;
  }
  const raw = Math.round(longest * CHAR_PX + 24);
  return Math.min(MAX_COL_PX, Math.max(MIN_COL_PX, raw));
}

interface RowRecord {
  key: string;
  cells: string[];
}

/** `onCell` / `onHeaderCell` props, plus the coordinates the selection reads back.
 *
 *  The coordinates go through `data-*` attributes rather than through the closure so the
 *  event handlers ask the CELL where it is. That keeps one handler for the whole grid and
 *  makes the position survive any future re-ordering, and it is the only reliable route
 *  across the header/body container split antd creates for `scroll.y`. */
type CellDomProps = React.TdHTMLAttributes<HTMLTableCellElement> & {
  "data-row"?: number;
  "data-col"?: number;
};

/** What a drag is growing. A drag that starts on the header selects whole columns, a drag
 *  that starts on a body cell selects a rectangle; keeping the two apart is what makes
 *  "click a header, shift-click a body cell" produce a header-inclusive rectangle. */
type DragState =
  | { kind: "cells"; anchor: CellPos }
  | { kind: "columns"; fromCol: number };

export interface TableGridProps {
  data: TableData;
  /** Shown when the source has no cells at all. Already translated. */
  emptyLabel: string;
  /** Translator, optional so the pure-render tests can mount without one. */
  t?: (key: string, vars?: Record<string, string | number>) => string;
}

/** Copy outcome shown in the toolbar: how much was copied, in which encoding. */
interface CopyNotice {
  rows: number;
  cols: number;
  format: TableCopyFormat;
}

export function TableGrid({ data, emptyLabel, t }: TableGridProps) {
  const headerCount = data.header.length;
  // Grid rows include the header row, which is row 0 of the selection model.
  const gridRowTotal = headerCount === 0 ? 0 : data.rows.length + 1;
  const [range, setRange] = useState<CellRange | null>(null);
  const [anchor, setAnchor] = useState<CellPos | null>(null);
  const [notice, setNotice] = useState<CopyNotice | null>(null);
  const [copyError, setCopyError] = useState<string | null>(null);
  const draggingRef = useRef<DragState | null>(null);
  const wrapperRef = useRef<HTMLDivElement | null>(null);

  const tr = (key: string, fallback: string, vars?: Record<string, string | number>) =>
    t?.(key, vars) || fallback;

  // A different sheet or a reloaded file is a different table: carrying the old rectangle
  // over would highlight — and copy — cells that now belong to another sheet.
  useEffect(() => {
    setRange(null);
    setAnchor(null);
    setNotice(null);
    setCopyError(null);
    draggingRef.current = null;
  }, [data]);

  // The pointer is released outside the table as often as inside it (a drag that overshoots
  // the pane), so the end of a drag has to be observed on the window.
  useEffect(() => {
    const endDrag = () => {
      draggingRef.current = null;
    };
    window.addEventListener("mouseup", endDrag);
    return () => window.removeEventListener("mouseup", endDrag);
  }, []);

  const copy = (format: TableCopyFormat) => {
    const payload = tableClipboardPayload(data, range, format);
    if (payload.text === "") {
      setCopyError(tr("files.tableCopyFailed", "Could not copy to the clipboard."));
      setNotice(null);
      return;
    }
    writeClipboardText(payload.text)
      .then(() => {
        setCopyError(null);
        setNotice({ rows: payload.rows, cols: payload.cols, format });
      })
      .catch(() => {
        setNotice(null);
        setCopyError(tr("files.tableCopyFailed", "Could not copy to the clipboard."));
      });
  };

  // Cmd/Ctrl+C writes the NATIVE encoding, because that is the one the user expects from
  // the keyboard shortcut (Word, Excel, Sheets). The Markdown variant has no shortcut
  // equivalent and is only a toolbar button. The handler is scoped to the grid so it can
  // never steal a copy from the editor or from an unrelated field on the same page.
  //
  // The listener is registered ONCE and reads the latest closure through a ref: with a
  // per-render effect it would be torn down and re-added on every mouse move of a drag,
  // since each of those re-renders the grid.
  const copyRef = useRef(copy);
  copyRef.current = copy;
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (!(event.metaKey || event.ctrlKey) || event.key.toLowerCase() !== "c") return;
      const wrapper = wrapperRef.current;
      if (!wrapper) return;
      const target = event.target instanceof Node ? event.target : null;
      const focus = document.activeElement;
      const inside =
        (target !== null && wrapper.contains(target)) || (focus !== null && wrapper.contains(focus));
      if (!inside) return;
      // A text field inside the preview keeps its own copy behaviour.
      const field = target instanceof HTMLElement ? target.closest("input, textarea, [contenteditable='true']") : null;
      if (field) return;
      event.preventDefault();
      copyRef.current("tsv");
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);

  if (headerCount === 0) {
    return <div style={{ padding: 16, color: "var(--text-secondary, #8b949e)" }}>{emptyLabel}</div>;
  }

  const apply = (next: CellRange | null, nextAnchor: CellPos | null) => {
    setRange(next);
    setAnchor(nextAnchor);
    setNotice(null);
    setCopyError(null);
  };

  const cellPos = (element: HTMLElement | EventTarget): CellPos | null => {
    if (!(element instanceof HTMLElement)) return null;
    return parseCellCoords(element.dataset.row, element.dataset.col);
  };

  const startOnCell = (event: React.MouseEvent<HTMLTableCellElement>) => {
    if (event.button !== 0) return;
    const pos = cellPos(event.currentTarget);
    if (pos === null) return;
    // Suppresses the browser's own text selection: the highlight is the selection, and a
    // native one would paint a second, misleading band over the cells.
    event.preventDefault();
    wrapperRef.current?.focus();
    if (event.shiftKey && anchor !== null) {
      // Shift extends from the existing anchor, keeping it fixed so the rectangle can be
      // re-shaped as often as the user likes.
      draggingRef.current = { kind: "cells", anchor };
      apply(normalizeRange(anchor, pos), anchor);
      return;
    }
    draggingRef.current = { kind: "cells", anchor: pos };
    apply(normalizeRange(pos, pos), pos);
  };

  const startOnHeader = (event: React.MouseEvent<HTMLTableCellElement>) => {
    if (event.button !== 0) return;
    const pos = cellPos(event.currentTarget);
    if (pos === null) return;
    event.preventDefault();
    wrapperRef.current?.focus();
    // A header ALWAYS selects whole columns, so its drag stays a column drag for its whole
    // life; only the starting column depends on whether shift extends an existing anchor.
    const fromCol = event.shiftKey && anchor !== null ? anchor.col : pos.col;
    draggingRef.current = { kind: "columns", fromCol };
    const nextAnchor = event.shiftKey && anchor !== null ? anchor : { row: 0, col: pos.col };
    apply(columnBandRange(fromCol, pos.col, gridRowTotal), nextAnchor);
  };

  const dragOverCell = (event: React.MouseEvent<HTMLTableCellElement>) => {
    const drag = draggingRef.current;
    const pos = cellPos(event.currentTarget);
    if (drag === null || pos === null) return;
    const next = drag.kind === "cells" ? normalizeRange(drag.anchor, pos) : columnBandRange(drag.fromCol, pos.col, gridRowTotal);
    // A mouse move inside the SAME cell lands here repeatedly; re-rendering 1000 × 200 cells
    // for a rectangle that did not change would make dragging feel like scrolling. The
    // clear notice too: a growing selection has not been copied yet.
    if (next !== null && range !== null && rangesEqual(next, range)) return;
    if (next !== null) {
      setRange(next);
      if (notice !== null) setNotice(null);
      if (copyError !== null) setCopyError(null);
    }
  };

  const dragOverHeader = (event: React.MouseEvent<HTMLTableCellElement>) => {
    const drag = draggingRef.current;
    const pos = cellPos(event.currentTarget);
    if (drag === null || pos === null) return;
    // Dragging up from the body into the header row: the header becomes part of the
    // rectangle like any other row, which is the whole point of coordinate modelling.
    const next =
      drag.kind === "columns"
        ? columnBandRange(drag.fromCol, pos.col, gridRowTotal)
        : normalizeRange(drag.anchor, { row: 0, col: pos.col });
    if (next !== null && range !== null && rangesEqual(next, range)) return;
    if (next !== null) {
      setRange(next);
      if (notice !== null) setNotice(null);
      if (copyError !== null) setCopyError(null);
    }
  };

  const highlighted = (row: number, col: number) => range !== null && cellInRange(range, row, col);

  // Only a sample is measured: the widest cell in a 1000-row column does not justify a
  // second pass over every row, and `ellipsis` plus the tooltip cover the rest.
  const sample = data.rows.slice(0, 50);
  const columns = data.header.map((label, index) => ({
    title: label === "" ? " " : label,
    key: `c${index}`,
    width: columnWidth(label, sample.map((row) => row[index] ?? "")),
    ellipsis: true,
    render: (_: unknown, record: RowRecord) => record.cells[index] ?? "",
    // The header cell is row 0 of the selection model, so a header click can produce a
    // range that spans it and the body below (two containers, one rectangle).
    onHeaderCell: (): CellDomProps => ({
      "data-row": 0,
      "data-col": index,
      className: [
        highlighted(0, index) ? "files-table-cell-selected" : "",
        anchor !== null && anchor.row === 0 && anchor.col === index ? "files-table-cell-anchor" : "",
      ]
        .filter(Boolean)
        .join(" "),
      onMouseDown: startOnHeader,
      onMouseEnter: dragOverHeader,
    }),
    onCell: (_record: RowRecord, rowIndex?: number): CellDomProps => {
      // Body row `i` is grid row `i + 1`: row 0 is the header row the user sees on top.
      const gridRow = (rowIndex ?? 0) + 1;
      return {
        "data-row": gridRow,
        "data-col": index,
        className: [
          highlighted(gridRow, index) ? "files-table-cell-selected" : "",
          anchor !== null && anchor.row === gridRow && anchor.col === index ? "files-table-cell-anchor" : "",
        ]
          .filter(Boolean)
          .join(" "),
        onMouseDown: startOnCell,
        onMouseEnter: dragOverCell,
      };
    },
  }));

  const totalWidth = columns.reduce((sum, column) => sum + column.width, 0);
  const dataSource: RowRecord[] = data.rows.map((cells, index) => ({ key: `r${index}`, cells }));

  const status = copyError
    ? copyError
    : notice !== null
      ? tr(
          notice.format === "markdown" ? "files.tableCopiedMarkdown" : "files.tableCopiedExcel",
          `Copied ${notice.rows} × ${notice.cols} cells`,
          { rows: notice.rows, cols: notice.cols },
        )
      : range !== null
        ? tr("files.tableSelectionSize", `Selected ${rangeSize(range).rows} × ${rangeSize(range).cols}`, {
            rows: rangeSize(range).rows,
            cols: rangeSize(range).cols,
          })
        : tr("files.tableNoSelection", "No cells selected — copying the whole table.");

  return (
    <div className="files-table-grid" ref={wrapperRef} tabIndex={0} data-testid="files-table-grid">
      {/* Both encodings are buttons, not a menu: without them the only copy path would be
          Cmd+C, whose payload the browser dictates, so the Markdown form could not exist. */}
      <div className="files-table-toolbar">
        <Space size={8}>
          <Button size="small" onClick={() => copy("tsv")} data-testid="files-table-copy-excel">
            {tr("files.tableCopyExcel", "Copy (Excel)")}
          </Button>
          <Button size="small" onClick={() => copy("markdown")} data-testid="files-table-copy-markdown">
            {tr("files.tableCopyMarkdown", "Copy (Markdown)")}
          </Button>
        </Space>
        <span className="files-table-toolbar-status" data-testid="files-table-copy-status" role="status">
          {status}
        </span>
      </div>
      <Table<RowRecord>
        size="small"
        bordered
        // The caps guarantee at most MAX_TABLE_ROWS × MAX_TABLE_COLS cells, so paging the
        // data would only add a control without protecting anything.
        pagination={false}
        columns={columns}
        dataSource={dataSource}
        scroll={{ x: totalWidth, y: TABLE_VIEWPORT_HEIGHT }}
        // Row numbers are the single most useful affordance in a preview: they let the
        // reader relate a cell back to the source without counting.
        rowClassName={(_, index) => (index % 2 === 1 ? "files-table-row-alt" : "")}
      />
    </div>
  );
}

/** Returns the truncation warning, or null when nothing was left out.
 *
 *  Exported and separate from the markup so a test can assert the notice appears
 *  whenever the data was clipped — the requirement is "never truncate silently", and
 *  that is a property of this decision, not of the JSX. */
export function tableTruncationMessages(
  data: TableData,
  rowsTemplate: string,
  columnsTemplate: string,
): string[] {
  const messages: string[] = [];
  if (rowsTruncated(data)) {
    messages.push(
      rowsTemplate.replace("{shown}", String(data.shownRows)).replace("{total}", String(data.totalSourceRows)),
    );
  }
  if (columnsTruncated(data)) {
    messages.push(
      columnsTemplate.replace("{shown}", String(data.header.length)).replace("{total}", String(data.totalSourceColumns)),
    );
  }
  return messages;
}

/** Visible notices for a clipped table.
 *
 *  Rendered ABOVE the table rather than as a footnote, because "only the first N rows"
 *  changes how the reader must interpret everything below it. Nothing is shown when
 *  nothing was clipped, so an ordinary small file has no warning clutter. */
export function TableTruncationNotices({
  table,
  t,
}: {
  table: TableData;
  t: (key: string, vars?: Record<string, string | number>) => string;
}) {
  const messages = tableTruncationMessages(
    table,
    t("files.tableTruncatedRows") || "Showing the first {shown} of {total} rows",
    t("files.tableTruncatedColumns") || "Showing the first {shown} of {total} columns",
  );
  if (messages.length === 0) return null;
  return (
    <div style={{ marginBottom: 8 }}>
      {messages.map((message) => (
        <Alert key={message} type="warning" showIcon banner message={message} style={{ marginBottom: 4 }} />
      ))}
    </div>
  );
}
