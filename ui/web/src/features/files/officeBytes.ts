/** Byte loading for the Office previews (DOCX / PPTX), plus the container sniffing
 *  that turns "the parser threw" into a message a user can act on.
 *
 *  Two reasons this is shared rather than inlined in each renderer:
 *
 *  1. The cap. A .docx/.pptx is a zip archive written by somebody else, so handing an
 *     unbounded body to JSZip is the same zip-bomb path the spreadsheet loader guards
 *     against. `fetchCappedBytes` already enforces the cap WHILE the body streams (and
 *     honours `Content-Length` first), so this reuses it instead of writing a second,
 *     subtly different limiter.
 *
 *  2. The format sniff. "Could not read this document" is unhelpful when the actual
 *     cause is a password-protected file or a 1997-era binary that merely has a .docx
 *     name — both are OLE2 containers, and both are indistinguishable from corruption
 *     unless the first bytes are inspected. Detecting them up front is what makes the
 *     difference between "your file is broken" and "remove the password".
 */

import { TableLoadError, fetchCappedBytes } from "./tableLoad";

/** Maximum size of an Office file we will unzip and render in the browser.
 *
 *  20 MiB, not the 500 KiB text-editor threshold: Office documents carry embedded
 *  media, and 1–10 MB is ordinary. 20 MiB leaves room above that without letting a
 *  single click unzip hundreds of megabytes into the tab — the failure mode is a few
 *  seconds of parse plus this message, not a frozen page. */
export const MAX_OFFICE_BYTES = 20 * 1024 * 1024;

/** What the first bytes say about the container. */
export type OfficeContainer = "zip" | "ole2" | "unknown";

/** Inspect the magic number.
 *
 *  `PK\x03\x04` — an OOXML package (what .docx/.pptx actually are).
 *  `\xD0\xCF\x11\xE0` — an OLE2 compound file: the pre-2007 binary format, AND what a
 *  password-protected .docx/.pptx is (Office encrypts by wrapping the package in OLE2
 *  encryption). Neither can be parsed by the renderers. */
export function detectOfficeContainer(bytes: Uint8Array): OfficeContainer {
  const head = (offset: number, signature: number[]) =>
    bytes.length >= offset + signature.length && signature.every((byte, i) => bytes[offset + i] === byte);
  if (head(0, [0x50, 0x4b, 0x03, 0x04]) || head(0, [0x50, 0x4b, 0x05, 0x06])) return "zip";
  if (head(0, [0xd0, 0xcf, 0x11, 0xe0])) return "ole2";
  return "unknown";
}

/** Why a preview could not be produced. The renderers translate this; no locale lives
 *  in the loader. */
export type OfficeFailureCode =
  | "too-large"
  | "network"
  | "http-error"
  | "not-ooxml"
  | "legacy-binary"
  | "parse";

export class OfficeFailure extends Error {
  readonly code: OfficeFailureCode;
  readonly limit?: number;
  readonly status?: number;

  constructor(code: OfficeFailureCode, message: string, extra?: { limit?: number; status?: number }) {
    super(message);
    this.name = "OfficeFailure";
    this.code = code;
    this.limit = extra?.limit;
    this.status = extra?.status;
  }
}

/** Download an Office file and verify it looks like an OOXML package before any parser
 *  sees it. `signal` lets a component abort on unmount, so switching files mid-download
 *  cannot render into a detached node. */
export async function loadOfficeBytes(url: string, signal?: AbortSignal): Promise<Uint8Array> {
  let bytes: Uint8Array;
  try {
    bytes = await fetchCappedBytes(url, { maxBytes: MAX_OFFICE_BYTES, signal });
  } catch (error) {
    if (error instanceof TableLoadError) {
      throw new OfficeFailure(error.code === "too-large" ? "too-large" : error.code === "http-error" ? "http-error" : "network", error.message, {
        limit: error.limit,
        status: error.status,
      });
    }
    throw new OfficeFailure("network", error instanceof Error ? error.message : String(error));
  }
  const container = detectOfficeContainer(bytes);
  if (container === "ole2") throw new OfficeFailure("legacy-binary", "OLE2 container is not an OOXML package");
  if (container === "unknown") throw new OfficeFailure("not-ooxml", "missing the OOXML zip signature");
  return bytes;
}

/** Human-readable, translated reason. Every branch names a cause the user can act on;
 *  no branch falls through to a blank pane. */
export function describeOfficeFailure(
  error: unknown,
  t: (key: string, vars?: Record<string, string | number>) => string,
): string {
  if (error instanceof OfficeFailure) {
    if (error.code === "too-large") {
      const bytes = error.limit ?? MAX_OFFICE_BYTES;
      const limit = bytes >= 1024 * 1024 ? `${Math.round(bytes / (1024 * 1024))} MB` : `${bytes} B`;
      return t("files.officeTooLarge", { limit });
    }
    if (error.code === "legacy-binary") return t("files.officeLegacyBinaryHint");
    if (error.code === "not-ooxml") return t("files.officeNotOoxmlHint");
    if (error.code === "http-error") return t("files.officeFetchFailed", { status: String(error.status ?? "") });
    return t("files.officeFetchFailed", { status: error.message });
  }
  // Anything the renderer itself threw: corrupt zip, unsupported part, encrypted-but-
  // still-zip package. The hint covers all three without pretending to know which.
  return t("files.officeParseFailedHint");
}
