/** Entry point for the spreadsheet previews, and the only place that decides which
 *  one to load.
 *
 *  Why this wrapper exists at all: the two renderers are separate LAZY CHUNKS, and a
 *  static import of either from the panel would fold it into the panel's own chunk —
 *  which is exactly what the size budget forbids. Both are therefore reached only
 *  through `React.lazy(() => import(...))` HERE, and this module itself stays tiny (no
 *  antd import, no parser import).
 *
 *  Dispatch is strictly by file extension (see getSpreadsheetKind): no content
 *  sniffing, because a one-column CSV is indistinguishable from a one-column TSV and
 *  guessing mangles both.
 */

import { Suspense, lazy } from "react";
import { Alert, Spin } from "antd";
import { delimiterForKind, getSpreadsheetKind } from "./spreadsheetKind";

// The two heavy renderers. `React.lazy` + a dynamic import is what keeps them in their
// own chunks: a static import anywhere in the panel's module graph would inline them.
const DelimitedTableView = lazy(() => import("./DelimitedTableView"));
const XlsxTableView = lazy(() => import("./XlsxTableView"));

export interface SpreadsheetPreviewProps {
  /** Workspace-relative path of the selected file (drives the format decision). */
  path: string;
  /** Token-authenticated URL for the raw bytes (`/preview/static/...`). */
  url: string;
  t: (key: string, vars?: Record<string, string | number>) => string;
  /** Bumped by the panel's reload button; forwards to the renderer's fetch effect. */
  reloadKey?: number;
}

export function SpreadsheetPreview({ path, url, t, reloadKey }: SpreadsheetPreviewProps) {
  const kind = getSpreadsheetKind(path);

  // Not a table at all, or a format this preview deliberately does not handle. The `.xls`
  // case is its own message: the legacy binary format cannot be parsed by the mini
  // SheetJS build, and showing its bytes as text is the garbled output this whole change
  // exists to remove.
  if (kind === "xls") {
    return (
      <Alert
        type="info"
        showIcon
        message={t("files.tableFormatUnsupported")}
        description={t("files.tableFormatUnsupportedHint")}
        data-testid="files-spreadsheet-unsupported"
      />
    );
  }
  if (kind !== "csv" && kind !== "tsv" && kind !== "xlsx") {
    return <Alert type="warning" showIcon message={t("files.previewUnsupported")} />;
  }

  return (
    <div style={{ height: "100%", minHeight: 0, display: "flex", flexDirection: "column" }} data-testid={`files-spreadsheet-${kind}`}>
      <Suspense
        fallback={
          <div style={{ display: "grid", height: "100%", placeItems: "center" }}>
            <Spin size="small" description={t("files.tableLoading")} />
          </div>
        }
      >
        {kind === "xlsx" ? (
          <XlsxTableView url={url} t={t} reloadKey={reloadKey} />
        ) : (
          <DelimitedTableView url={url} delimiter={delimiterForKind(kind)} t={t} reloadKey={reloadKey} />
        )}
      </Suspense>
    </div>
  );
}
