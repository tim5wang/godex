/** PPTX preview: a real DOM render of each slide, with echarts stubbed out.
 *
 *  This module is a LAZY CHUNK, reached only through `OfficePreview`.
 *
 *  On echarts: `pptx-preview` imports it statically and lists it as a plain dependency,
 *  so a naive build carries 1044 KB raw / 348 KB gzip of charting engine for the rare
 *  slide that contains a chart. `vite.config.ts` aliases the module onto
 *  `src/vendor/echartsStub.ts`, which turns the three calls pptx-preview makes into
 *  no-ops — the slide still renders, its chart area is simply empty. Sizes are measured
 *  in the task card; the stub is what makes the "剥 echarts" number real.
 *
 *  Bytes come from `url`, never from the text reader: a .pptx is a zip.
 */

import { useEffect, useRef, useState } from "react";
import { Alert, Button } from "antd";
import { describeOfficeFailure, loadOfficeBytes } from "./officeBytes";

export interface PptxPreviewProps {
  /** Token-authenticated URL for the raw bytes (`/preview/static/...`). */
  url: string;
  t: (key: string, vars?: Record<string, string | number>) => string;
  reloadKey?: number;
  fileName?: string;
}

type State = { phase: "loading" } | { phase: "error"; message: string } | { phase: "ready" };

/** Narrowest sensible slide width. Below this the slide text becomes unreadable, so a
 *  very narrow dock panel gets a horizontally scrollable slide instead of a squeezed one. */
const MIN_SLIDE_WIDTH = 320;

/** Slide width used when the host has no measurable width yet. 960 is the conventional
 *  16:9 stage width pptx-preview's own demos use. */
const FALLBACK_SLIDE_WIDTH = 960;

/** Copy the bytes into a standalone ArrayBuffer.
 *
 *  `Uint8Array#buffer` is not necessarily the whole thing (a view can start at an offset),
 *  and handing JSZip a buffer that is larger than the data would make it read trailing
 *  garbage. Slicing the exact range is cheap relative to the parse that follows. */
function toArrayBuffer(bytes: Uint8Array): ArrayBuffer {
  return bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength) as ArrayBuffer;
}

export default function PptxPreview({ url, t, reloadKey, fileName }: PptxPreviewProps) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const previewerRef = useRef<{ destroy: () => void } | null>(null);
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
      if (cancelled || !hostRef.current) return;
      // Static-in-module dynamic import: this module IS the lazy boundary, so importing
      // the library here only resolves the already-fetched chunk.
      const { init } = await import("pptx-preview");
      const host = hostRef.current;
      if (cancelled || !host) return;
      host.innerHTML = "";
      const width = Math.max(
        MIN_SLIDE_WIDTH,
        Math.floor(host.clientWidth || host.parentElement?.clientWidth || FALLBACK_SLIDE_WIDTH),
      );
      // `mode: "list"` stacks every slide vertically, which is what a preview pane wants:
      // the user scrolls the deck instead of clicking through one slide at a time.
      const previewer = init(host, { width, mode: "list" });
      previewerRef.current = previewer;
      await previewer.preview(toArrayBuffer(bytes));
      if (!cancelled) setState({ phase: "ready" });
    })().catch((error: unknown) => {
      if (cancelled) return;
      // A partially rendered deck must not stay on screen under the error alert.
      if (hostRef.current) hostRef.current.innerHTML = "";
      setState({ phase: "error", message: describeOfficeFailure(error, t) });
    });

    return () => {
      cancelled = true;
      controller.abort();
      // `destroy()` unregisters pptx-preview's global chart/slide listeners; the DOM node
      // is ours to clear.
      try {
        previewerRef.current?.destroy();
      } catch {
        // A previewer that never finished loading has nothing to destroy.
      }
      previewerRef.current = null;
      if (hostRef.current) hostRef.current.innerHTML = "";
    };
  }, [url, t, reloadKey]);

  return (
    <div
      style={{ height: "100%", minHeight: 0, display: "flex", flexDirection: "column", overflow: "auto" }}
      data-testid="files-pptx-preview"
    >
      {state.phase === "error" ? (
        <div style={{ padding: 16 }}>
          <Alert
            type="error"
            showIcon
            message={t("files.officePreviewFailed")}
            description={state.message}
            data-testid="files-pptx-error"
            action={
              <Button size="small" href={url} target="_blank" rel="noreferrer">
                {t("files.openInBrowser")}
              </Button>
            }
          />
        </div>
      ) : null}
      {state.phase === "loading" ? (
        <div
          style={{ display: "grid", placeItems: "center", gap: 8, alignContent: "center", padding: 16 }}
          data-testid="files-pptx-loading"
        >
          <span style={{ color: "var(--text-secondary, #8b949e)", fontSize: 12 }}>{t("files.officeLoading")}</span>
        </div>
      ) : null}
      <div ref={hostRef} aria-label={fileName} data-testid="files-pptx-host" />
      {state.phase === "ready" ? (
        // Said out loud rather than hidden: a deck whose charts are blank looks like a
        // rendering bug, and "charts are not drawn in this preview" is the honest answer.
        <div style={{ padding: "4px 12px", fontSize: 12, color: "var(--text-secondary, #8b949e)" }} data-testid="files-pptx-chart-note">
          {t("files.pptxChartsUnavailable")}
        </div>
      ) : null}
    </div>
  );
}
