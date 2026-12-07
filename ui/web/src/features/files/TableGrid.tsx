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
 */

import { Alert, Spin, Table } from "antd";
import { columnsTruncated, rowsTruncated, type TableData } from "./spreadsheet";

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

export interface TableGridProps {
  data: TableData;
  /** Shown when the source has no cells at all. Already translated. */
  emptyLabel: string;
}

export function TableGrid({ data, emptyLabel }: TableGridProps) {
  const headerCount = data.header.length;
  if (headerCount === 0) {
    return <div style={{ padding: 16, color: "var(--text-secondary, #8b949e)" }}>{emptyLabel}</div>;
  }

  // Only a sample is measured: the widest cell in a 1000-row column does not justify a
  // second pass over every row, and `ellipsis` plus the tooltip cover the rest.
  const sample = data.rows.slice(0, 50);
  const columns = data.header.map((label, index) => ({
    title: label === "" ? " " : label,
    key: `c${index}`,
    width: columnWidth(label, sample.map((row) => row[index] ?? "")),
    ellipsis: true,
    render: (_: unknown, record: RowRecord) => record.cells[index] ?? "",
  }));

  const totalWidth = columns.reduce((sum, column) => sum + column.width, 0);
  const dataSource: RowRecord[] = data.rows.map((cells, index) => ({ key: `r${index}`, cells }));

  return (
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
