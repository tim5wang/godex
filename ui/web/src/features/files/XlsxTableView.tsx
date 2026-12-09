/** XLSX table preview with per-sheet switching.
 *
 *  This module is a LAZY CHUNK: opening a .xlsx is what pulls in the SheetJS mini
 *  bundle (~243 KB minified) plus antd's `Table`. Neither should cost anything to a
 *  session that never opens a workbook.
 *
 *  Read-only by design: the preview only reports what is in the file. Editing a
 *  spreadsheet in a preview pane is a different (and much larger) product decision.
 */

import { useEffect, useState } from "react";
import { Alert, Segmented } from "antd";
import type { TableData } from "./spreadsheet";
import { TableLoadError, fetchCappedBytes } from "./tableLoad";
import { SpreadsheetParseError, readWorkbookTable } from "./xlsxReader";
import { TableGrid, TableLoading, TableTruncationNotices } from "./TableGrid";

export interface XlsxTableViewProps {
  url: string;
  t: (key: string, vars?: Record<string, string | number>) => string;
  reloadKey?: number;
}

interface SheetState {
  name: string;
  table: TableData;
}

type State =
  | { phase: "loading" }
  | { phase: "error"; message: string }
  | { phase: "ready"; sheets: SheetState[] };

export default function XlsxTableView({ url, t, reloadKey }: XlsxTableViewProps) {
  const [state, setState] = useState<State>({ phase: "loading" });
  const [selectedSheet, setSelectedSheet] = useState(0);

  useEffect(() => {
    if (!url) {
      setState({ phase: "error", message: t("files.tableLoadFailed", { message: "no url" }) });
      return;
    }
    let cancelled = false;
    setState({ phase: "loading" });
    fetchCappedBytes(url)
      .then((bytes) => readWorkbookTable(bytes))
      .then((workbook) => {
        if (cancelled) return;
        setSelectedSheet(0);
        setState({ phase: "ready", sheets: workbook.sheets });
      })
      .catch((error: unknown) => {
        if (cancelled) return;
        setState({ phase: "error", message: describeXlsxFailure(error, t) });
      });
    return () => {
      cancelled = true;
    };
  }, [url, t, reloadKey]);

  if (state.phase === "loading") {
    return <TableLoading label={t("files.tableLoading")} />;
  }
  if (state.phase === "error") {
    return (
      <Alert
        type="error"
        showIcon
        message={t("files.xlsxParseFailed")}
        description={state.message}
        data-testid="files-xlsx-error"
      />
    );
  }

  const activeIndex = Math.min(selectedSheet, state.sheets.length - 1);
  const active = state.sheets[activeIndex];

  return (
    <div style={{ display: "flex", flexDirection: "column", height: "100%", minHeight: 0 }}>
      {state.sheets.length > 1 ? (
        <div style={{ padding: "4px 8px", borderBottom: "1px solid var(--border)", flex: "0 0 auto" }}>
          <Segmented
            size="small"
            value={active.name}
            onChange={(value) => {
              const index = state.sheets.findIndex((sheet) => sheet.name === value);
              if (index >= 0) setSelectedSheet(index);
            }}
            options={state.sheets.map((sheet) => ({ value: sheet.name, label: sheet.name }))}
            data-testid="files-xlsx-sheet-tabs"
          />
        </div>
      ) : null}
      <div style={{ padding: 8, overflow: "auto", flex: "1 1 auto", minHeight: 0 }}>
        <TableTruncationNotices table={active.table} t={t} />
        <TableGrid data={active.table} emptyLabel={t("files.tableEmpty")} t={t} />
      </div>
    </div>
  );
}

/** Translate a workbook failure. The zip/parse distinction matters to the user: a file
 *  that is not really an .xlsx is a wrong-file problem, while a truncated archive is a
 *  damaged-file problem, and only one of them is worth retrying. */
export function describeXlsxFailure(
  error: unknown,
  t: XlsxTableViewProps["t"],
): string {
  if (error instanceof TableLoadError) {
    if (error.code === "too-large") {
      const bytes = error.limit ?? 0;
      const limit = bytes >= 1024 * 1024 ? `${Math.round(bytes / (1024 * 1024))} MB` : `${bytes} B`;
      return t("files.tableTooLarge", { limit });
    }
    return error.message;
  }
  if (error instanceof SpreadsheetParseError) {
    return error.message;
  }
  if (error instanceof Error) return error.message;
  return String(error);
}
