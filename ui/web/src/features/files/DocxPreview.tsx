/** DOCX preview: a real, paginated DOM render of a .docx.
 *
 *  This module is a LAZY CHUNK, reached only through `OfficePreview`. `docx-preview`
 *  is ~171 KB raw / ~50 KB gzip plus JSZip, and none of that should cost anything to a
 *  session that never opens a Word document.
 *
 *  Rendered as DOM, not canvas: `docx-preview` builds real elements, so text stays
 *  selectable, links stay links, and the page keeps its pagination (`.docx-wrapper` with
 *  one `.docx` per page). Read-only — there is no editing surface here, by design; the
 *  preview reports what the file contains.
 *
 *  Bytes come from the `url`, never from the text reader: a .docx is a zip, and reading
 *  it as text corrupts it irrecoverably.
 */

import { useEffect, useRef, useState } from "react";
import { Alert, Button } from "antd";
import { MAX_OFFICE_BYTES, describeOfficeFailure, loadOfficeBytes } from "./officeBytes";

export interface DocxPreviewProps {
  /** Token-authenticated URL for the raw bytes (`/preview/static/...`). */
  url: string;
  t: (key: string, vars?: Record<string, string | number>) => string;
  /** Bumped by the panel's reload button; re-runs the fetch + render. */
  reloadKey?: number;
  fileName?: string;
}

type State = { phase: "loading" } | { phase: "error"; message: string } | { phase: "ready" };

export default function DocxPreview({ url, t, reloadKey, fileName }: DocxPreviewProps) {
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const styleRef = useRef<HTMLDivElement | null>(null);
  const [state, setState] = useState<State>({ phase: "loading" });

  useEffect(() => {
    if (!url) {
      setState({ phase: "error", message: t("files.officeLoadFailed") });
      return;
    }
    let cancelled = false;
    const controller = new AbortController();
    setState({ phase: "loading" });

    (async () => {
      const bytes = await loadOfficeBytes(url, controller.signal);
      if (cancelled) return;
      // The import is STATIC inside this module on purpose: this module is itself the
      // lazy boundary, so a dynamic import here would only add a second round trip.
      const { renderAsync } = await import("docx-preview");
      if (cancelled || !bodyRef.current || !styleRef.current) return;
      // `renderAsync` parses the package and appends one element per page. Options worth
      // setting explicitly: breakPages keeps real pagination, inWrapper supplies the
      // grey page background that makes page boundaries legible, and the header/footer
      // flags keep the document's own furniture instead of silently dropping it.
      await renderAsync(bytes, bodyRef.current, styleRef.current, {
        breakPages: true,
        inWrapper: true,
        renderHeaders: true,
        renderFooters: true,
        renderFootnotes: true,
        renderEndnotes: true,
        // Changes/comments are annotations, not content: rendering them inline would
        // misrepresent the document as it stands.
        renderChanges: false,
        renderComments: false,
        ignoreLastRenderedPageBreak: false,
        useBase64URL: false,
      });
      if (!cancelled) setState({ phase: "ready" });
    })().catch((error: unknown) => {
      if (cancelled) return;
      // Clearing the host is part of the error path: a half-rendered document (docx-preview
      // appends as it parses) must not sit above the message looking like success.
      if (bodyRef.current) bodyRef.current.innerHTML = "";
      setState({ phase: "error", message: describeOfficeFailure(error, t) });
    });

    return () => {
      cancelled = true;
      controller.abort();
    };
  }, [url, t, reloadKey]);

  return (
    <div
      style={{ height: "100%", minHeight: 0, display: "flex", flexDirection: "column", overflow: "auto" }}
      data-testid="files-docx-preview"
    >
      {state.phase === "error" ? (
        <div style={{ padding: 16 }}>
          <Alert
            type="error"
            showIcon
            message={t("files.officePreviewFailed")}
            description={state.message}
            data-testid="files-docx-error"
            action={
              <Button size="small" href={url} target="_blank" rel="noreferrer">
                {t("files.openInBrowser")}
              </Button>
            }
          />
        </div>
      ) : state.phase === "loading" ? (
        <div
          style={{ display: "grid", height: "100%", placeItems: "center", gap: 8, alignContent: "center" }}
          data-testid="files-docx-loading"
        >
          <span style={{ color: "var(--text-secondary, #8b949e)", fontSize: 12 }}>{t("files.officeLoading")}</span>
        </div>
      ) : null}
      {/* Both containers stay mounted while rendering: docx-preview writes the page
          styles into `styleContainer` and the pages into `bodyContainer`, and it clears
          them itself on every call. */}
      <div ref={styleRef} style={{ display: "contents" }} />
      <div
        ref={bodyRef}
        aria-label={fileName}
        style={{ display: state.phase === "error" ? "none" : "block" }}
      />
    </div>
  );
}

/** Kept for symmetry with the other previews: the byte cap the caller should expect. */
export const DOCX_MAX_BYTES = MAX_OFFICE_BYTES;
