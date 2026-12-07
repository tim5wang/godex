/** Fetch a raster/office file's bytes for the table preview, with a hard size cap.
 *
 *  Why a dedicated loader instead of reusing the text reader: the preview route hands
 *  back the raw file, and an XLSX is a zip archive written by somebody else. Handing an
 *  unbounded body to the parser is the zip-bomb path, so the cap has to be enforced
 *  BEFORE the parser runs — while the body is still streaming, not after it is in
 *  memory. `Content-Length` is checked first when the server sends one, and the stream
 *  is counted as a fallback because a handler that writes a large body chunked (which
 *  Go does) sends no length at all.
 *
 *  Failures carry a CODE, not a sentence: the message has to be translated, and the
 *  loader has no locale.
 */

import { MAX_TABLE_BYTES } from "./spreadsheet";

export type TableLoadErrorCode = "too-large" | "http-error" | "network" | "unsupported";

export class TableLoadError extends Error {
  readonly code: TableLoadErrorCode;
  /** Byte limit, for `too-large`. */
  readonly limit?: number;
  /** HTTP status, for `http-error`. */
  readonly status?: number;

  constructor(code: TableLoadErrorCode, message: string, extra?: { limit?: number; status?: number }) {
    super(message);
    this.name = "TableLoadError";
    this.code = code;
    this.limit = extra?.limit;
    this.status = extra?.status;
  }
}

export interface FetchCappedOptions {
  maxBytes?: number;
  /** Injected for tests; defaults to the global fetch. */
  fetchImpl?: typeof fetch;
  signal?: AbortSignal;
}

/**
 * Download `url`, refusing to return more than `maxBytes`.
 *
 * A declared `Content-Length` over the limit fails immediately (no bytes read); a body
 * that grows past the limit mid-stream is cancelled, so the whole archive never lands
 * in memory.
 */
export async function fetchCappedBytes(url: string, options: FetchCappedOptions = {}): Promise<Uint8Array> {
  const maxBytes = options.maxBytes ?? MAX_TABLE_BYTES;
  const doFetch = options.fetchImpl ?? fetch;

  let response: Response;
  try {
    response = await doFetch(url, { signal: options.signal });
  } catch (error) {
    if (options.signal?.aborted) throw error;
    throw new TableLoadError("network", error instanceof Error ? error.message : String(error));
  }

  if (!response.ok) {
    throw new TableLoadError("http-error", `HTTP ${response.status}`, { status: response.status });
  }

  const declared = Number(response.headers.get("content-length") ?? "");
  if (Number.isFinite(declared) && declared > maxBytes) {
    throw new TableLoadError("too-large", `declared ${declared} bytes exceeds ${maxBytes}`, { limit: maxBytes });
  }

  if (!response.body) {
    const buffer = new Uint8Array(await response.arrayBuffer());
    if (buffer.byteLength > maxBytes) {
      throw new TableLoadError("too-large", `received ${buffer.byteLength} bytes exceeds ${maxBytes}`, { limit: maxBytes });
    }
    return buffer;
  }

  const reader = response.body.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      if (!value) continue;
      total += value.byteLength;
      if (total > maxBytes) {
        await reader.cancel().catch(() => undefined);
        throw new TableLoadError("too-large", `body exceeded ${maxBytes} bytes`, { limit: maxBytes });
      }
      chunks.push(value);
    }
  } finally {
    reader.releaseLock?.();
  }

  const out = new Uint8Array(total);
  let offset = 0;
  for (const chunk of chunks) {
    out.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return out;
}

/** Decode text bytes as UTF-8.
 *
 *  Non-UTF-8 input decodes with replacement characters rather than throwing: a CSV
 *  exported in GBK should still show its numbers, and "you cannot preview this" would
 *  be worse than a few wrong characters. The BOM is stripped by TextDecoder.
 */
export function decodeTableText(bytes: Uint8Array): string {
  return new TextDecoder("utf-8").decode(bytes);
}
