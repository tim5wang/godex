import { EditorState, type Extension, type Text } from "@codemirror/state";
import type { Completion, CompletionContext, CompletionResult, CompletionSource } from "@codemirror/autocomplete";
import { request } from "../../lib/apiClient";

/**
 * Language-server completion for the Files editor (card B, frontend half).
 *
 * The backend route `POST /files/completion` (internal/runtime/httpapi/
 * routes_files_completion.go) reaches the language servers the agent tools already
 * own (gopls / typescript-language-server / pyright / rust-analyzer). This module is
 * the CodeMirror side of that contract.
 *
 * Four properties drive the design, and every one of them exists because the caller
 * runs on the keystroke path:
 *
 *  1. The BUFFER is sent, not a path to re-read. `CompleteWithContent` in
 *     internal/tools/lsp.go deliberately never touches the disk, so an unsaved edit
 *     is completed against what the user actually sees. `state.doc.toString()` is
 *     therefore part of the request body, not an optimisation.
 *
 *  2. Nothing here may surface an error. No server installed, still indexing, a dead
 *     socket, a 500 — all of them resolve to `null`, which makes
 *     `@codemirror/autocomplete` fall through to the local sources. A rejection would
 *     reach the popup runner as a broken query; an Alert on every keystroke is the
 *     failure mode this rule prevents.
 *
 *  3. A slow answer is worse than a local one. The request is debounced, timed out,
 *     and aborted when the query is abandoned — see {@link LSP_DEBOUNCE_MS},
 *     {@link LSP_TIMEOUT_MS} and the abort wiring in `run` below.
 *
 *  4. It layers ON TOP of scheme A. `wordCompletion.ts` keeps its own providers
 *     (JSON/YAML/plain text) untouched: this extension only APPENDS one more
 *     `autocomplete` provider, so a missing/slow server simply means the local
 *     candidates are all that shows.
 */

/**
 * Shortest typed identifier prefix that triggers a request, unless the user asked
 * explicitly (Ctrl-Space). One or two characters match almost everything the server
 * knows, and the round trip would be spent filtering hundreds of items the popup
 * throws away anyway.
 */
export const LSP_MIN_PREFIX = 3;

/**
 * Quiet period before the request leaves the browser.
 *
 * `autocompletion()` already waits `activateOnTypingDelay` (100 ms) before opening at
 * all, so this is the second, larger step: it absorbs the burst of queries a fast
 * typist produces and keeps a cold workspace from spawning gopls on the first letter.
 */
export const LSP_DEBOUNCE_MS = 250;

/**
 * Client-side cap on ONE request. Deliberately below `apiClient`'s 60 s default and
 * slightly under the route's own 2 s `completionRequestTimeout`: the browser gives up
 * a little earlier than the server so the popup is never left waiting on a request
 * the server has already abandoned.
 */
export const LSP_TIMEOUT_MS = 1500;

/** Candidate cap sent as `limit`. Matches the route's own default (100). */
export const LSP_LIMIT = 100;

/**
 * Documents past this many characters are not sent at all.
 *
 * The route refuses anything over 500 KiB (`content-too-large`) with `available:false`,
 * so a larger buffer can never produce a result — skipping it here saves serialising
 * and uploading a megabyte just to be told no.
 */
export const LSP_MAX_CONTENT_CHARS = 400_000;

/**
 * Center-proxy prefix for relay sessions, identical in shape to the private
 * `relayPrefix` in lib/apiProduct.ts (not exported, and this card is scoped to
 * `features/files/**`).
 *
 * Empty for the local center, and the path is then left WITHOUT an `/api` prefix on
 * purpose: `apiURL` only applies `nodeProxyPath` to paths that do not already start
 * with `/api/`, so writing `/api/files/completion` here would silently skip the node
 * proxy that FilesPage depends on (it has no relay prop and reaches the active node
 * through the global node context). This is exactly how `readFile`/`writeFile` are
 * addressed.
 */
function relayPrefix(relayNode?: string): string {
  return relayNode ? `/api/control/nodes/${encodeURIComponent(relayNode)}/proxy` : "";
}

/**
 * Extensions the backend actually has a language server for.
 *
 * Mirrors `lspConfigs` in internal/tools/lsp.go (gopls / typescript-language-server /
 * pyright / rust-analyzer). This is not a guess at the route's behaviour — it is the
 * GATE for whether a query is sent at all. Any other extension would only earn an
 * `unsupported-language` answer after a full round trip, and the round trip is the
 * problem: a provider that returns a pending promise makes `autocompletion()` hold the
 * popup, so `wordCompletion.ts`'s local sources would wait on the debounce before they
 * could show. Gating here means JSON/YAML/SQL/Markdown/plain text behave EXACTLY as
 * they did before this card (instant local candidates, zero requests).
 */
export const LSP_EXTENSIONS = [
  ".go",
  ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts",
  ".py", ".pyi",
  ".rs",
];

/** True when the backend has a language server for `path`'s extension. */
export function supportsLspCompletion(path: string): boolean {
  const base = path.split(/[\\/]/).pop() ?? path;
  const dot = base.lastIndexOf(".");
  if (dot <= 0) return false;
  return LSP_EXTENSIONS.includes(base.slice(dot).toLowerCase());
}

/**
 * Identifier immediately before the cursor — the range the chosen item replaces.
 *
 * `apply` is a plain string (see `toOptions`), and `@codemirror/autocomplete` replaces
 * `from..cursor` with it, so `from` must sit where the typed word started.
 */
const PREFIX = /[A-Za-z_$][A-Za-z0-9_$]*$/;

/**
 * Keeps a delivered result usable while the user keeps typing the same word: the popup
 * re-filters the existing options instead of asking again on every character.
 */
const VALID_FOR = /^[A-Za-z0-9_$]*$/;

/** One item, exactly as `tools.LSPCompletionItem` serialises it. */
export interface LspCompletionItem {
  label: string;
  detail?: string;
  insertText?: string;
  documentation?: string;
}

/** The route's body. `reason` is observability only — see the module note. */
export interface LspCompletionResponse {
  available: boolean;
  reason?: string;
  language?: string;
  items?: LspCompletionItem[];
}

export interface LspCompletionOptions {
  /** Workspace root (`root` in the body). Empty/undefined = the server's own workspace. */
  root?: string;
  /** Workspace-relative path of the open file. Required by the route. */
  path: string;
  /** Web token; null on a deployment without one. */
  token?: string | null;
  /** Relay target: the request goes through the center proxy to that node. */
  relayNode?: string;
  /** Overrides {@link LSP_DEBOUNCE_MS} (tests). */
  debounceMs?: number;
  /** Overrides {@link LSP_TIMEOUT_MS} (tests). */
  timeoutMs?: number;
  /** Overrides {@link LSP_LIMIT} (tests). */
  limit?: number;
}

/** Request body. `root` is omitted when empty so the server resolves its own workspace. */
interface CompletionRequestBody {
  root?: string;
  path: string;
  content: string;
  line: number;
  character: number;
  limit: number;
}

/**
 * LSP items → CodeMirror options.
 *
 * `apply` comes from `insertText` and falls back to `label`, because the server may
 * legitimately send an empty `insertText` (the backend only fills it from `insertText`
 * or `textEdit.newText`). Inserting nothing would make picking a suggestion delete the
 * typed prefix.
 *
 * No `boost` and no `type` are set: `sortOptions` merges two adjacent options only when
 * label, detail, type, apply and boost all compare equal, and `wordCompletion.ts`
 * documents how an explicit `boost: 0` breaks exactly that merge. Ranking comes from
 * `score()` instead — a string `apply` is worth +10 and `info` +5, so an LSP row still
 * outranks a bare `{ label }` fallback without any boost.
 *
 * Duplicate labels are dropped (servers list an overload per signature); the first one
 * wins, which is the one the server ranked first.
 */
export function toOptions(items: readonly LspCompletionItem[] | undefined): Completion[] {
  const options: Completion[] = [];
  const seen = new Set<string>();
  for (const item of items ?? []) {
    const label = item.label?.trim();
    if (!label || seen.has(label)) continue;
    seen.add(label);
    // Only set the optional keys when they carry something: an explicit `detail:
    // undefined` is not equal to an absent `detail` for `sortOptions`' merge check in
    // older versions of the popup, and it would also defeat this card's own
    // "options stay mergeable" guarantee.
    const option: Completion = { label, apply: item.insertText || label };
    if (item.detail) option.detail = item.detail;
    if (item.documentation) option.info = item.documentation;
    options.push(option);
  }
  return options;
}

/**
 * The typed word, or `null` when this query should not reach the server.
 *
 * Mirrors `wordCompletion.ts`'s `prefix`: a caret resting on whitespace or punctuation
 * must not open the popup on its own, while an explicit request (Ctrl-Space) is always
 * honoured — that is also the way to complete after a `.`, where there is no identifier
 * to measure.
 */
function anchor(context: CompletionContext): { from: number; text: string } | null {
  const token = context.matchBefore(PREFIX);
  if (!token) return context.explicit ? { from: context.pos, text: "" } : null;
  if (!token.text && !context.explicit) return null;
  return token;
}

/**
 * Async `autocomplete` provider backed by the language servers.
 *
 * Append the result AFTER the language support (and therefore after
 * `localCompletion(...)`, which the language support itself carries): provider order is
 * extension order, and appending keeps this source additive rather than a replacement.
 */
export function lspCompletion(options: LspCompletionOptions): Extension {
  const debounceMs = options.debounceMs ?? LSP_DEBOUNCE_MS;
  const timeoutMs = options.timeoutMs ?? LSP_TIMEOUT_MS;
  const limit = options.limit ?? LSP_LIMIT;
  const url = `${relayPrefix(options.relayNode)}/files/completion`;
  const root = options.root?.trim() || undefined;

  /**
   * One promise per (document version, cursor offset).
   *
   * Not an optimisation: `localCompletion`'s de-duplication pass calls EVERY other
   * provider for the same context, so without this the same keystroke would send two
   * identical requests and the local candidates would wait on the slow one too. `Text`
   * is immutable and every version is a new instance, so keys cannot go stale.
   */
  const pending = new WeakMap<Text, Map<number, Promise<CompletionResult | null>>>();

  /**
   * The request this editor currently has in flight.
   *
   * `@codemirror/autocomplete` advances typing WITHOUT aborting the previous query (only
   * a reset — a selection change, or a non-typing document change — does that), so
   * without this every keystroke of a fast burst would leave its own request running.
   * A superseded answer describes a stale position anyway, so the newest query cancels
   * the older one: one request on the wire, always for the current cursor.
   */
  let inFlight: AbortController | null = null;

  const run = async (
    context: CompletionContext,
    from: number,
  ): Promise<CompletionResult | null> => {
    // Snapshot at query time, BEFORE the debounce: the positions below are offsets in
    // this version of the document, and a later edit must not silently reinterpret them.
    const doc = context.state.doc;
    const line = doc.lineAt(context.pos);
    const body: CompletionRequestBody = {
      ...(root ? { root } : {}),
      path: options.path,
      content: doc.toString(),
      // LSP positions are 0-based; CodeMirror line numbers are 1-based, offsets are
      // 0-based within the document. `pos - line.from` is the UTF-16 code-unit column,
      // which is exactly the unit LSP's `character` counts.
      line: line.number - 1,
      character: context.pos - line.from,
      limit,
    };

    const controller = new AbortController();
    let debounceId: ReturnType<typeof setTimeout> | undefined;
    // The debounce promise's resolver, so an abort can settle it. Clearing the timer
    // alone would leave the returned promise pending forever, which
    // `autocompletion()` reads as "this source is still thinking" — the popup would
    // stay disabled instead of falling back to the local candidates.
    let releaseDebounce: (() => void) | undefined;
    let timeoutId: ReturnType<typeof setTimeout> | undefined;
    // `CompletionContext` has no removeEventListener: the listener lives as long as the
    // (short-lived) query, and the guards below make a second invocation harmless.
    context.addEventListener("abort", () => {
      if (debounceId !== undefined) clearTimeout(debounceId);
      if (timeoutId !== undefined) clearTimeout(timeoutId);
      controller.abort();
      releaseDebounce?.();
    });

    try {
      await new Promise<void>((resolve) => {
        releaseDebounce = resolve;
        debounceId = setTimeout(resolve, debounceMs);
      });
      debounceId = undefined;
      releaseDebounce = undefined;
      if (context.aborted) return null;

      // Supersede: only the newest query may hold a socket.
      inFlight?.abort();
      inFlight = controller;

      timeoutId = setTimeout(() => controller.abort(), timeoutMs);
      const response = await request<LspCompletionResponse>(
        url,
        { method: "POST", body: JSON.stringify(body), signal: controller.signal },
        options.token ?? null,
      );
      // The query may have been abandoned while the request was in flight; its result
      // would be attached to a popup that no longer exists.
      if (context.aborted) return null;
      // `available:false` is the route's normal "use your local sources" answer (no
      // server installed, warming, remote workspace, content too large).
      if (!response?.available) return null;
      const completions = toOptions(response.items);
      if (!completions.length) return null;
      return { from, options: completions, validFor: VALID_FOR };
    } catch {
      // Network error, timeout, abort, malformed body, non-2xx — all silent by design.
      return null;
    } finally {
      if (debounceId !== undefined) clearTimeout(debounceId);
      if (timeoutId !== undefined) clearTimeout(timeoutId);
      if (inFlight === controller) inFlight = null;
    }
  };

  const source: CompletionSource = (context) => {
    // Not a language with a server: stay synchronous and let the local sources answer,
    // exactly as they did before this extension existed.
    if (!supportsLspCompletion(options.path)) return null;
    const token = anchor(context);
    if (!token) return null;
    if (token.text.length < LSP_MIN_PREFIX && !context.explicit) return null;
    if (context.state.doc.length > LSP_MAX_CONTENT_CHARS) return null;

    const doc = context.state.doc;
    let perDoc = pending.get(doc);
    if (!perDoc) {
      perDoc = new Map();
      pending.set(doc, perDoc);
    }
    const cached = perDoc.get(context.pos);
    if (cached) return cached;
    const promise = run(context, token.from);
    perDoc.set(context.pos, promise);
    return promise;
  };

  return EditorState.languageData.of(() => [{ autocomplete: source }]);
}
