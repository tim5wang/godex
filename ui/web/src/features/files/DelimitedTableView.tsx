/** CSV / TSV table preview.
 *
 *  This module is a LAZY CHUNK. It pulls in antd's `Table` (via TableGrid) and the
 *  tokenizer, neither of which belongs in the main bundle for a panel that mostly shows
 *  code. Reached only through `SpreadsheetPreview`, which imports it dynamically.
 *
 *  Data comes from the preview static route as BYTES, not from the text reader: the
 *  static route is the one path that returns the file as stored, and the byte cap in
 *  tableLoad.ts then applies to exactly what the parser is about to see.
 */

import { useEffect, useState } from "react";
import { Alert } from "antd";
import { MAX_TABLE_COLS, MAX_TABLE_ROWS, buildTableData, type TableData } from "./spreadsheet";
import { parseDelimited } from "./delimited";
import { TableLoadError, decodeTableText, fetchCappedBytes } from "./tableLoad";
import { TableGrid, TableLoading, TableTruncationNotices } from "./TableGrid";

export interface DelimitedTableViewProps {
  url: string;
  /** `.csv` → comma, `.tsv` → tab. Comes from the extension, never from the content. */
  delimiter: string;
  t: (key: string, vars?: Record<string, string | number>) => string;
  /** Cache-busting token from the panel (the reload button bumps it). */
  reloadKey?: number;
}

type State =
  | { phase: "loading" }
  | { phase: "error"; message: string }
  | { phase: "ready"; table: TableData };

export default function DelimitedTableView({ url, delimiter, t, reloadKey }: DelimitedTableViewProps) {
  const [state, setState] = useState<State>({ phase: "loading" });

  useEffect(() => {
    if (!url) {
      setState({ phase: "error", message: t("files.tableLoadFailed", { message: "no url" }) });
      return;
    }
    let cancelled = false;
    setState({ phase: "loading" });
    fetchCappedBytes(url)
      .then((bytes) => {
        if (cancelled) return;
        const parsed = parseDelimited(decodeTableText(bytes), {
          delimiter,
          maxRows: MAX_TABLE_ROWS,
          maxColumns: MAX_TABLE_COLS,
        });
        setState({
          phase: "ready",
          table: buildTableData({
            rows: parsed.rows,
            totalSourceRows: parsed.totalRows,
            totalSourceColumns: parsed.totalColumns,
            maxRows: MAX_TABLE_ROWS,
            maxCols: MAX_TABLE_COLS,
          }),
        });
      })
      .catch((error: unknown) => {
        if (cancelled) return;
        setState({ phase: "error", message: describeFailure(error, t) });
      });
    return () => {
      cancelled = true;
    };
  }, [url, delimiter, t, reloadKey]);

  if (state.phase === "loading") {
    return <TableLoading label={t("files.tableLoading")} />;
  }
  if (state.phase === "error") {
    return <Alert type="error" showIcon message={t("files.tableLoadFailed")} description={state.message} />;
  }
  return <TableSurface table={state.table} t={t} />;
}

/** The table plus its truncation notices. Shared shape with the XLSX view so the two
 *  previews cannot report limits differently. */
export function TableSurface({ table, t }: { table: TableData; t: DelimitedTableViewProps["t"] }) {
  return (
    <div style={{ padding: 8, overflow: "auto", height: "100%", minHeight: 0 }}>
      <TableTruncationNotices table={table} t={t} />
      <TableGrid data={table} emptyLabel={t("files.tableEmpty")} t={t} />
    </div>
  );
}

/** Turn a load/parse failure into a translatable sentence.
 *
 *  A `TableLoadError` carries a code, and the too-large case gets its own wording
 *  (with the limit in it) because "it was too big" is the one failure the user can act
 *  on. Anything else is reported verbatim: it is usually the parser's own complaint
 *  about a specific byte, and paraphrasing it would hide the cause. */
export function describeFailure(
  error: unknown,
  t: DelimitedTableViewProps["t"],
): string {
  if (error instanceof TableLoadError) {
    if (error.code === "too-large") {
      const limitBytes = error.limit ?? 0;
      return t("files.tableTooLarge", { limit: formatLimit(limitBytes) });
    }
    return error.message;
  }
  if (error instanceof Error) return error.message;
  return String(error);
}

function formatLimit(bytes: number): string {
  if (bytes >= 1024 * 1024) return `${Math.round(bytes / (1024 * 1024))} MB`;
  if (bytes >= 1024) return `${Math.round(bytes / 1024)} KB`;
  return `${bytes} B`;
}
