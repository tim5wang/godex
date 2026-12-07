/** Entry point for the Office previews, and the only place that decides which one to load.
 *
 *  Same shape (and same reason) as SpreadsheetPreview: the two renderers are separate
 *  LAZY CHUNKS, so a static import of either from the panel would fold it into the
 *  panel's chunk — which is what the size budget forbids. Both are reached through
 *  `React.lazy(() => import(...))` HERE, and this module itself stays tiny (no antd
 *  table, no parser).
 *
 *  Dispatch is strictly by file extension (see getOfficeKind). No content sniffing: the
 *  extension is what the user chose and what the toggle in the tree shows.
 */

import { Suspense, lazy } from "react";
import { Alert } from "antd";
import { getOfficeKind, isRenderableOfficeKind } from "./officeKind";

const DocxPreview = lazy(() => import("./DocxPreview"));
const PptxPreview = lazy(() => import("./PptxPreview"));

export interface OfficePreviewProps {
  /** Workspace-relative path of the selected file (drives the format decision). */
  path: string;
  /** Token-authenticated URL for the raw bytes (`/preview/static/...`). */
  url: string;
  t: (key: string, vars?: Record<string, string | number>) => string;
  /** Bumped by the panel's reload button; forwards to the renderer's load effect. */
  reloadKey?: number;
}

export function OfficePreview({ path, url, t, reloadKey }: OfficePreviewProps) {
  const kind = getOfficeKind(path);
  const fileName = path.slice(path.lastIndexOf("/") + 1);

  // `.doc` / `.ppt` are the pre-2007 binary formats. They cannot be parsed here, and
  // showing their bytes as text is mojibake — so they get a message instead of a
  // garbage pane. This is the branch that keeps "unsupported" from looking like "broken".
  if (kind === "doc" || kind === "ppt") {
    return (
      <Alert
        type="info"
        showIcon
        message={t("files.officeFormatUnsupported")}
        description={t("files.officeFormatUnsupportedHint")}
        data-testid="files-office-unsupported"
      />
    );
  }
  if (!isRenderableOfficeKind(kind)) {
    return <Alert type="warning" showIcon message={t("files.previewUnsupported")} />;
  }

  return (
    <div
      style={{ height: "100%", minHeight: 0, display: "flex", flexDirection: "column" }}
      data-testid={`files-office-${kind}`}
    >
      <Suspense
        fallback={
          <div style={{ display: "grid", height: "100%", placeItems: "center" }}>
            <span style={{ color: "var(--text-secondary, #8b949e)", fontSize: 12 }}>{t("files.officeLoading")}</span>
          </div>
        }
      >
        {kind === "docx" ? (
          <DocxPreview url={url} t={t} reloadKey={reloadKey} fileName={fileName} />
        ) : (
          <PptxPreview url={url} t={t} reloadKey={reloadKey} fileName={fileName} />
        )}
      </Suspense>
    </div>
  );
}
