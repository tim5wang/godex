import { apiURL, authHeaders } from "../../lib/apiClient";
import { apiUrl } from "../../lib/previewUrl";

/**
 * Workspace file download, from the browser's side.
 *
 * Why this is not `request()`: that helper parses JSON and bounds every call with a
 * 60 s AbortSignal. A multi-GB file legitimately takes longer than that, and its body
 * is not JSON. So the download uses raw `fetch` and streams the body to disk.
 *
 * Why it is not `listFiles`-style: those go through `apiProduct.relayPrefix`, which
 * only knows the EXPLICIT `relayNode` prop. The Files app (FilesPage) passes no
 * relay node and reaches the active node through the global node context instead
 * (`apiURL`'s nodeProxyPath). Both shapes must work here, so the URL is built with
 * the explicit relay prefix when there is one and `apiURL` otherwise — mirroring how
 * the two surfaces already address /files/read.
 */

/** The File System Access API is not in this project's TS lib (`lib.dom` at this
 *  TypeScript version has no `showSaveFilePicker`), and it is the only way to stream
 *  a large download straight to disk instead of buffering the whole file in memory.
 *  Declared structurally, so it disappears on browsers that do not implement it. */
interface SaveFilePickerOptions {
  suggestedName?: string;
}
interface FileSystemFileHandleLike {
  createWritable(): Promise<WritableStream<Uint8Array>>;
}
type SaveFilePicker = (options?: SaveFilePickerOptions) => Promise<FileSystemFileHandleLike>;

function saveFilePicker(): SaveFilePicker | null {
  const picker = (globalThis as unknown as { showSaveFilePicker?: SaveFilePicker }).showSaveFilePicker;
  return typeof picker === "function" ? picker.bind(globalThis) : null;
}

export interface DownloadFileOptions {
  token: string | null;
  /** Workspace-relative path of the file to download. */
  path: string;
  /** Workspace root (`?root=`); omitted means the server's default workspace. */
  root?: string;
  /** Relay target for a remote node; empty means this (local) instance. */
  relayNode?: string;
}

/** URL of the download route, in whichever shape the current mode needs. */
export function fileDownloadUrl(opts: { path: string; root?: string; relayNode?: string }): string {
  const query = new URLSearchParams();
  query.set("path", opts.path);
  if (opts.root?.trim()) {
    query.set("root", opts.root.trim());
  }
  const route = `/files/download?${query.toString()}`;
  // With an explicit relay node the path is already `/api/control/...`-prefixed, so it
  // must NOT be handed to apiURL (which would leave it alone but adds nothing); without
  // one, apiURL is what applies the global node context for the Files app.
  return opts.relayNode ? apiUrl({ path: route, relayNode: opts.relayNode }) : apiURL(route);
}

/** Failure classes the user can act on differently. Each maps to one i18n key. */
export type DownloadFailureKind =
  | "node_offline"
  | "not_found"
  | "permission"
  | "directory"
  | "timeout"
  | "unauthorized"
  | "relay"
  | "network"
  | "cancelled"
  | "failed";

export class DownloadError extends Error {
  readonly kind: DownloadFailureKind;
  readonly status?: number;

  constructor(kind: DownloadFailureKind, message: string, status?: number) {
    super(message);
    this.name = "DownloadError";
    this.kind = kind;
    this.status = status;
  }
}

/** i18n key for one failure class. Kept next to the type so a new class cannot be
 *  added without a visible place to name it. */
export function downloadFailureMessageKey(kind: DownloadFailureKind): string {
  return `files.downloadFailed_${kind}`;
}

/**
 * Map an HTTP refusal onto the class the user needs.
 *
 * The relay's own failure body already carries a `kind` (`node_offline`, `timeout`, …),
 * and the node's route answers plain HTTP statuses (404 / 403 / 400-directory). Both
 * are read here so the UI never shows one generic "download failed" for a node that is
 * offline, a file that is gone, and a folder that cannot be downloaded.
 */
export function classifyDownloadFailure(status: number, body: unknown): DownloadFailureKind {
  const record = body && typeof body === "object" ? (body as Record<string, unknown>) : {};
  const relayKind = typeof record.kind === "string" ? record.kind : "";
  const text = typeof record.error === "string" ? record.error.toLowerCase() : "";
  if (relayKind === "node_offline") return "node_offline";
  if (relayKind === "timeout") return "timeout";
  if (relayKind === "body_too_large") return "failed";
  if (status === 401) return "unauthorized";
  if (status === 403) return "permission";
  if (status === 404) return "not_found";
  if (status === 400 && text.includes("directory")) return "directory";
  if (status === 503) return "node_offline";
  if (status === 504) return "timeout";
  // 502 is the relay's generic hop failure: the node may have run and refused, or the
  // link may have broken. Retrying may help, so it must not read as "file missing".
  if (status === 502) return "relay";
  return "failed";
}

/**
 * Filename from a Content-Disposition header.
 *
 * RFC 5987 (`filename*=utf-8''…`) is preferred because it is the only form that
 * round-trips a non-ASCII name; Go's `mime.FormatMediaType` emits it for exactly that
 * reason. The quoted and bare forms are kept as fallbacks for other servers.
 */
export function parseContentDispositionFilename(header: string | null | undefined): string | null {
  if (!header) return null;
  const extended = /filename\*\s*=\s*utf-8''([^;]+)/i.exec(header);
  if (extended) {
    try {
      return decodeURIComponent(extended[1].trim());
    } catch {
      // Malformed percent-encoding: fall through to the plain forms rather than throw.
    }
  }
  const quoted = /filename\s*=\s*"((?:[^"\\]|\\.)*)"/i.exec(header);
  if (quoted) return quoted[1].replace(/\\(.)/g, "$1");
  const bare = /filename\s*=\s*([^;]+)/i.exec(header);
  if (bare) return bare[1].trim();
  return null;
}

/** Leaf name of a workspace-relative path, for the suggested filename. */
export function downloadLeafName(path: string): string {
  const trimmed = path.replace(/[/\\]+$/, "");
  const idx = Math.max(trimmed.lastIndexOf("/"), trimmed.lastIndexOf("\\"));
  const leaf = idx >= 0 ? trimmed.slice(idx + 1) : trimmed;
  return leaf && leaf !== "." ? leaf : "download";
}

async function failureFrom(response: Response): Promise<DownloadError> {
  const body = await response.json().catch(() => null);
  const kind = classifyDownloadFailure(response.status, body);
  const serverMessage =
    body && typeof body === "object" && typeof (body as Record<string, unknown>).error === "string"
      ? String((body as Record<string, unknown>).error)
      : response.statusText;
  return new DownloadError(kind, serverMessage || `HTTP ${response.status}`, response.status);
}

/** Counts the bytes that pass through, so the caller can report the real size. */
function countingStream(): { stream: TransformStream<Uint8Array, Uint8Array>; bytes: () => number } {
  let total = 0;
  const stream = new TransformStream<Uint8Array, Uint8Array>({
    transform(chunk, controller) {
      total += chunk.byteLength;
      controller.enqueue(chunk);
    },
  });
  return { stream, bytes: () => total };
}

export interface DownloadResult {
  fileName: string;
  bytes: number;
  /** true when the body went straight to disk; false for the in-memory fallback. */
  streamed: boolean;
}

/**
 * Download one workspace file and save it through the browser.
 *
 * The GET is issued FIRST and its headers act as the preflight: a node that is
 * offline, a missing path and a folder all fail on the headers, so the user sees WHY
 * before any save dialog appears — and no empty file is created for a request that
 * could never have succeeded. Nothing is written until createWritable(), which happens
 * only after a 200.
 *
 * One request, not HEAD-then-GET: the second round trip would buy nothing and would
 * double the wait on a large file.
 */
export async function downloadWorkspaceFile(opts: DownloadFileOptions): Promise<DownloadResult> {
  const url = fileDownloadUrl(opts);
  const headers = authHeaders(opts.token);

  let response: Response;
  try {
    response = await fetch(url, { headers });
  } catch (err) {
    // fetch rejects only on a network-level failure (offline browser, DNS, CORS).
    throw new DownloadError("network", err instanceof Error ? err.message : String(err));
  }
  if (!response.ok) {
    throw await failureFrom(response);
  }
  const fileName =
    parseContentDispositionFilename(response.headers.get("Content-Disposition")) ?? downloadLeafName(opts.path);

  const picker = saveFilePicker();
  if (picker) {
    let handle: FileSystemFileHandleLike | null = null;
    try {
      handle = await picker({ suggestedName: fileName });
    } catch (err) {
      // A dismissed dialog is a decision, not a failure: report it as cancellation and
      // never fall back to the in-memory path (that would save the file anyway).
      if (err instanceof DOMException && err.name === "AbortError") {
        throw new DownloadError("cancelled", "download cancelled by the user");
      }
      // Any other picker error — most likely a lost transient activation, because the
      // response headers were awaited first — degrades to the in-memory path below
      // rather than failing a download the user did ask for.
    }
    if (handle) {
      if (!response.body) throw new DownloadError("failed", "response has no body");
      const writable = await handle.createWritable();
      const counter = countingStream();
      try {
        await response.body.pipeThrough(counter.stream).pipeTo(writable);
      } catch (err) {
        // The writable is closed by pipeTo's failure path, so a half-written file is not
        // left open; the partial bytes do remain on disk, which is what the "no resume"
        // note warns about.
        throw new DownloadError("network", err instanceof Error ? err.message : String(err));
      }
      return { fileName, bytes: counter.bytes(), streamed: true };
    }
  }

  // Fallback for browsers without the File System Access API (Safari, Firefox, and any
  // non-secure context). Holds the whole file in memory: correct for small files, and
  // the reason the streaming path above is preferred.
  const blob = await response.blob();
  const objectURL = URL.createObjectURL(blob);
  try {
    const anchor = document.createElement("a");
    anchor.href = objectURL;
    anchor.download = fileName;
    document.body.appendChild(anchor);
    anchor.click();
    anchor.remove();
  } finally {
    // Revoking immediately after click() can cancel the download in some browsers, so
    // the URL is released on a delay instead of blocking the caller.
    window.setTimeout(() => URL.revokeObjectURL(objectURL), 60_000);
  }
  return { fileName, bytes: blob.size, streamed: false };
}
