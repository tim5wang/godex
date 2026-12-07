import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { EditorState } from "@codemirror/state";
import { CompletionContext, type CompletionSource } from "@codemirror/autocomplete";
import { localCompletion } from "./wordCompletion";
import {
  LSP_LIMIT,
  LSP_MAX_CONTENT_CHARS,
  LSP_MIN_PREFIX,
  LSP_TIMEOUT_MS,
  lspCompletion,
  supportsLspCompletion,
  toOptions,
  type LspCompletionOptions,
  type LspCompletionResponse,
} from "./lspCompletion";

/**
 * These tests drive the provider exactly the way `@codemirror/autocomplete` does: it is
 * pulled out of `state.languageDataAt("autocomplete", pos)` and called with a
 * `CompletionContext`. Nothing here renders a popup — what matters for the card's
 * acceptance criteria is the contract of the source itself (buffer payload, positions,
 * debounce/abort/threshold, silent degradation, option mapping) plus the fact that the
 * scheme-A local sources still work when this one is installed beside them.
 */

const DEBOUNCE = 250;

interface FetchCall {
  url: string;
  method: string;
  body: any;
  signal: AbortSignal | undefined;
}

const calls: FetchCall[] = [];

function abortError(): Error {
  return Object.assign(new Error("The operation was aborted"), { name: "AbortError" });
}

/** Response stub: only the pieces `request<T>` actually reads. */
function jsonResponse(body: unknown, status = 200): Response {
  return {
    ok: status >= 200 && status < 300,
    status,
    statusText: status === 200 ? "OK" : "Error",
    json: async () => body,
  } as Response;
}

function okResponse(items: LspCompletionResponse["items"]): Response {
  return jsonResponse({ available: true, items });
}

/**
 * `fetch` stub that HONOURS the abort signal, because abort is a behaviour under test
 * rather than a detail: a real request rejects with an AbortError, and the source's
 * silence depends on that rejection being caught.
 */
function stubFetch(respond: (call: FetchCall) => Promise<Response>) {
  vi.stubGlobal("fetch", (url: string, init: any) => {
    const call: FetchCall = { url, method: init?.method, body: JSON.parse(init.body), signal: init.signal };
    calls.push(call);
    return new Promise<Response>((resolve, reject) => {
      const signal = init?.signal as AbortSignal | undefined;
      if (signal?.aborted) {
        reject(abortError());
        return;
      }
      signal?.addEventListener("abort", () => reject(abortError()));
      respond(call).then(resolve, reject);
    });
  });
}

/** A `fetch` that resolves when told to, so a test can abort a request in flight. */
function deferredFetch() {
  const settlers: ((response: Response) => void)[] = [];
  stubFetch(() => new Promise<Response>((resolve) => settlers.push(resolve)));
  return settlers;
}

/**
 * Abandon a query the way `CompletionPlugin` does on reset: run the handlers, then drop
 * the list (which is what makes `context.aborted` true).
 */
function abortContext(context: CompletionContext) {
  const listeners = (context as any).abortListeners as (() => void)[] | null;
  if (listeners) for (const listener of listeners) listener();
  (context as any).abortListeners = null;
}

function stateFor(doc: string, options: Partial<LspCompletionOptions> & { path?: string } = {}) {
  const opts: LspCompletionOptions = { path: "internal/agent/agent.go", debounceMs: DEBOUNCE, ...options };
  return EditorState.create({ doc, extensions: lspCompletion(opts) });
}

function sourceOf(state: EditorState, pos: number): CompletionSource {
  const sources = state.languageDataAt<CompletionSource>("autocomplete", pos);
  expect(sources.length).toBeGreaterThan(0);
  return sources[0];
}

/**
 * Run the source and let the debounce elapse. `advanceTimersByTimeAsync` also flushes
 * the microtasks between timers, so the awaited fetch settles before we resume.
 */
async function complete(state: EditorState, pos: number, explicit = false, elapsed = DEBOUNCE) {
  const source = sourceOf(state, pos);
  const result = source(new CompletionContext(state, pos, explicit));
  if (elapsed > 0) await vi.advanceTimersByTimeAsync(elapsed);
  return await result;
}

beforeEach(() => {
  calls.length = 0;
  vi.useFakeTimers();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("supportsLspCompletion", () => {
  it("accepts exactly the extensions the backend has a server for", () => {
    // Mirrors lspConfigs in internal/tools/lsp.go.
    for (const path of ["a.go", "a.ts", "a.tsx", "a.js", "a.jsx", "a.mjs", "a.cjs", "a.mts", "a.cts", "a.py", "a.pyi", "a.rs"]) {
      expect(supportsLspCompletion(path)).toBe(true);
    }
    for (const path of ["a.json", "a.yaml", "a.md", "a.sql", "a.txt", "Makefile", "go.mod", ".env"]) {
      expect(supportsLspCompletion(path)).toBe(false);
    }
  });

  it("ignores a dot in a directory name and reads only the basename", () => {
    expect(supportsLspCompletion("a.b/c.go")).toBe(true);
    expect(supportsLspCompletion("dir.with.dots/file")).toBe(false);
  });
});

describe("toOptions", () => {
  it("maps detail and documentation onto detail and info", () => {
    const [option] = toOptions([{ label: "Printf", detail: "func(format string, a ...any)", documentation: "Printf formats..." }]);
    expect(option.detail).toBe("func(format string, a ...any)");
    expect(option.info).toBe("Printf formats...");
  });

  it("applies insertText when the server sends one", () => {
    const [option] = toOptions([{ label: "fmt.Println", insertText: "Println" }]);
    expect(option.apply).toBe("Println");
  });

  it("falls back to label when insertText is empty or absent", () => {
    // The backend omits insertText with omitempty, so an empty value arrives as
    // undefined. Applying it would delete the typed prefix instead of replacing it.
    const [absent, empty] = toOptions([{ label: "alpha" }, { label: "beta", insertText: "" }]);
    expect(absent.apply).toBe("alpha");
    expect(empty.apply).toBe("beta");
  });

  it("sets no boost and no type, so LSP rows still merge with scheme-A fallbacks", () => {
    // sortOptions only merges options whose label/detail/type/apply/boost all compare
    // equal; wordCompletion.ts documents how an explicit `boost: 0` breaks that merge
    // and lists every Go variable twice.
    const [option] = toOptions([{ label: "alpha" }]);
    expect(option.boost).toBeUndefined();
    expect(option.type).toBeUndefined();
    expect(Object.keys(option).sort()).toEqual(["apply", "label"]);
  });

  it("omits detail/info entirely when the server sends none", () => {
    // An explicit `detail: undefined` is not the same as an absent `detail` for the
    // popup's merge check, so the keys must not be present at all.
    const [option] = toOptions([{ label: "alpha", detail: "", documentation: "" }]);
    expect("detail" in option).toBe(false);
    expect("info" in option).toBe(false);
  });

  it("drops blank labels and duplicate labels, keeping the server's ranking", () => {
    const options = toOptions([
      { label: "  " },
      { label: undefined as unknown as string },
      { label: "New", detail: "first overload" },
      { label: "New", detail: "second overload" },
    ]);
    expect(options.map((option) => option.label)).toEqual(["New"]);
    expect(options[0].detail).toBe("first overload");
  });

  it("returns nothing for a missing item list", () => {
    expect(toOptions(undefined)).toEqual([]);
    expect(toOptions([])).toEqual([]);
  });
});

describe("request payload", () => {
  it("sends the whole buffer, so unsaved edits are completed against what is shown", async () => {
    stubFetch(async () => okResponse([]));
    // Deliberately not a file on disk: nothing here may depend on a read.
    const doc = "package main\n\nfunc main() {\n\tfmt.Pri\n}\n";
    await complete(stateFor(doc), doc.indexOf("Pri") + 3);

    expect(calls).toHaveLength(1);
    // The module passes `/files/completion` to `request`, and `apiURL` adds the `/api`
    // prefix (or the node-proxy prefix when a node is active — see the relay tests).
    expect(calls[0].url).toBe("/api/files/completion");
    expect(calls[0].method).toBe("POST");
    expect(calls[0].body.content).toBe(doc);
    expect(calls[0].body.path).toBe("internal/agent/agent.go");
    expect(calls[0].body.limit).toBe(LSP_LIMIT);
    expect(LSP_LIMIT).toBe(100);
  });

  it("sends 0-based line and character, matching the LSP convention", async () => {
    stubFetch(async () => okResponse([]));
    // "abc\ndef" — the cursor after "def" is line 1 (0-based), character 3.
    const doc = "abc\ndef";
    await complete(stateFor(doc), doc.length);

    expect(calls[0].body.line).toBe(1);
    expect(calls[0].body.character).toBe(3);
  });

  it("counts the column in UTF-16 code units, like LSP does", async () => {
    stubFetch(async () => okResponse([]));
    // The emoji is a surrogate pair (2 code units, 1 code point), so LSP — whose
    // `character` is a UTF-16 offset — expects 6 here, not 5.
    const doc = "x😀abc";
    expect([...doc].length).toBe(5);
    expect(doc.length).toBe(6);
    await complete(stateFor(doc), doc.length);

    expect(calls[0].body.character).toBe(6);
  });

  it("sends root when given, and omits it when empty", async () => {
    stubFetch(async () => okResponse([]));
    await complete(stateFor("alpha", { root: "/work/repo" }), 5);
    expect(calls[0].body.root).toBe("/work/repo");

    calls.length = 0;
    await complete(stateFor("alpha", { root: "" }), 5);
    expect("root" in calls[0].body).toBe(false);
  });

  it("routes through the center proxy when a relay node is set", async () => {
    stubFetch(async () => okResponse([]));
    await complete(stateFor("alpha", { relayNode: "node-1" }), 5);
    expect(calls[0].url).toBe("/api/control/nodes/node-1/proxy/files/completion");
  });

  it("lets the global node context proxy the local form, like the other files calls", async () => {
    // FilesPage has no relay prop: it reaches the active node through
    // useNodeContextStore, which apiURL consults. A hard-coded `/api` prefix would
    // have silently skipped that proxy, so this asserts the URL `fetch` actually got.
    stubFetch(async () => okResponse([]));
    const { useNodeContextStore } = await import("../../store/nodeContext");
    useNodeContextStore.getState().setNode("node-from-context");
    try {
      await complete(stateFor("alpha"), 5);
      expect(calls[0].url).toBe("/api/control/nodes/node-from-context/proxy/files/completion");
    } finally {
      useNodeContextStore.getState().clearNode();
    }
  });

  it("forwards the token as a bearer header", async () => {
    const headers: Record<string, string>[] = [];
    vi.stubGlobal("fetch", (url: string, init: any) => {
      headers.push(init.headers);
      return Promise.resolve(okResponse([]));
    });
    await complete(stateFor("alpha", { token: "tok-1" }), 5);
    expect(headers[0].Authorization).toBe("Bearer tok-1");
  });
});

describe("debounce and threshold", () => {
  it("does not send anything before the debounce elapses", async () => {
    stubFetch(async () => okResponse([]));
    const promise = complete(stateFor("alpha"), 5, false, 0);
    // 100 ms is what autocompletion() itself waits before opening; the response must
    // still be absent, so a burst of typing never reaches the server.
    await vi.advanceTimersByTimeAsync(100);
    expect(calls).toHaveLength(0);

    await vi.advanceTimersByTimeAsync(DEBOUNCE);
    await promise;
    expect(calls).toHaveLength(1);
  });

  it("stays below the minimum prefix unless the request is explicit", async () => {
    stubFetch(async () => okResponse([]));
    const short = "ab";
    expect(await complete(stateFor(short), short.length)).toBeNull();
    expect(calls).toHaveLength(0);
    expect(LSP_MIN_PREFIX).toBe(3);

    // Ctrl-Space is honoured even with nothing typed, so completing after `.` works.
    await complete(stateFor(short), short.length, true);
    expect(calls).toHaveLength(1);
  });

  it("anchors `from` at the start of the typed prefix", async () => {
    stubFetch(async () => okResponse([{ label: "Println" }]));
    const doc = "x := fmt.Pri";
    const result = await complete(stateFor(doc), doc.length);
    expect(result!.from).toBe(doc.length - 3);
  });

  it("sends one request when the same context is queried twice", async () => {
    // localCompletion()'s de-duplication pass calls every other provider for the same
    // context, so without memoisation each keystroke would cost two round trips.
    stubFetch(async () => okResponse([]));
    const state = stateFor("alpha");
    const source = sourceOf(state, 5);
    const context = new CompletionContext(state, 5, false);
    const first = source(context);
    const second = source(new CompletionContext(state, 5, false));
    expect(second).toBe(first);

    await vi.advanceTimersByTimeAsync(DEBOUNCE);
    await first;
    expect(calls).toHaveLength(1);
  });

  it("never queries a language the backend has no server for", async () => {
    stubFetch(async () => okResponse([]));
    // JSON/YAML/Markdown keep scheme A's instant local candidates and zero requests.
    for (const path of ["a.json", "a.yaml", "a.md"]) {
      expect(await complete(stateFor('{"alpha": 1}', { path }), 8)).toBeNull();
    }
    expect(calls).toHaveLength(0);
  });

  it("skips documents the route would refuse as too large", async () => {
    stubFetch(async () => okResponse([]));
    const doc = "a".repeat(LSP_MAX_CONTENT_CHARS + 1);
    expect(await complete(stateFor(doc), doc.length)).toBeNull();
    expect(calls).toHaveLength(0);
  });
});

describe("abort and supersede", () => {
  it("returns null without a request when the query is already aborted", async () => {
    stubFetch(async () => okResponse([{ label: "Println" }]));
    const state = stateFor("alpha");
    const context = new CompletionContext(state, 5, false);
    const promise = sourceOf(state, 5)(context);
    abortContext(context);

    await vi.advanceTimersByTimeAsync(DEBOUNCE);
    expect(await promise).toBeNull();
    expect(calls).toHaveLength(0);
  });

  it("cancels the in-flight request when the query is abandoned", async () => {
    deferredFetch();
    const state = stateFor("alpha");
    const context = new CompletionContext(state, 5, false);
    const promise = sourceOf(state, 5)(context);
    await vi.advanceTimersByTimeAsync(DEBOUNCE);
    expect(calls).toHaveLength(1);
    expect(calls[0].signal!.aborted).toBe(false);

    abortContext(context);
    // Aborting must reject the request rather than leave it hanging.
    expect(await promise).toBeNull();
    expect(calls[0].signal!.aborted).toBe(true);
  });

  it("aborts the previous request when a newer query supersedes it", async () => {
    stubFetch(() => new Promise<Response>(() => {}));
    // ONE extension instance shared by both states: `inFlight` lives in its closure,
    // exactly as it does for the single editor this extension is built for.
    const extension = lspCompletion({ path: "a.go", debounceMs: DEBOUNCE });
    const first = EditorState.create({ doc: "alpha", extensions: extension });
    const firstPromise = sourceOf(first, 5)(new CompletionContext(first, 5, false));

    const second = EditorState.create({ doc: "alphab", extensions: extension });
    const secondPromise = sourceOf(second, 6)(new CompletionContext(second, 6, false));

    await vi.advanceTimersByTimeAsync(DEBOUNCE);
    expect(calls).toHaveLength(2);
    // Only the newest query keeps a socket open.
    expect(calls[0].signal!.aborted).toBe(true);
    expect(calls[1].signal!.aborted).toBe(false);

    expect(await firstPromise).toBeNull();
    void secondPromise;
  });
});

describe("silent degradation", () => {
  async function expectSilentNull(response: () => Promise<Response>) {
    stubFetch(response);
    const result = await complete(stateFor("alpha"), 5);
    expect(result).toBeNull();
    // The popup runner must never see a rejection: it would break the query instead of
    // falling back to the local sources.
    expect(calls).toHaveLength(1);
    return result;
  }

  it("returns null on a network error", async () => {
    await expectSilentNull(async () => {
      throw new TypeError("Failed to fetch");
    });
  });

  it("returns null on a non-2xx response", async () => {
    await expectSilentNull(async () => jsonResponse({ error: "boom" }, 500));
    calls.length = 0;
    await expectSilentNull(async () => jsonResponse({ error: "denied" }, 403));
  });

  it("returns null when the server reports available:false", async () => {
    // No server installed, still warming, remote workspace, content too large: all of
    // these are a normal 200 with available:false, never an error.
    for (const reason of ["server-not-installed", "warming", "remote-workspace", "content-too-large"]) {
      calls.length = 0;
      await expectSilentNull(async () => jsonResponse({ available: false, reason, items: [] }));
    }
  });

  it("returns null when the server has no candidates", async () => {
    await expectSilentNull(async () => okResponse([]));
    calls.length = 0;
    await expectSilentNull(async () => jsonResponse({ available: true }));
  });

  it("returns null when the response body is malformed", async () => {
    stubFetch(async () => ({ ok: true, status: 200, json: async () => { throw new SyntaxError("bad json"); } }) as unknown as Response);
    expect(await complete(stateFor("alpha"), 5)).toBeNull();
  });

  it("gives up on its own timeout instead of waiting for apiClient's 60 s", async () => {
    // Never resolves on its own: only the timeout can end it.
    stubFetch(() => new Promise<Response>(() => {}));
    const state = stateFor("alpha", { timeoutMs: LSP_TIMEOUT_MS });
    const promise = complete(state, 5, false, 0);
    await vi.advanceTimersByTimeAsync(DEBOUNCE);
    expect(calls).toHaveLength(1);

    await vi.advanceTimersByTimeAsync(LSP_TIMEOUT_MS);
    expect(await promise).toBeNull();
    expect(calls[0].signal!.aborted).toBe(true);
    expect(LSP_TIMEOUT_MS).toBeLessThan(2000); // under the route's own 2 s budget
  });
});

describe("scheme A stays intact", () => {
  async function allProviders(state: EditorState, pos: number) {
    const context = new CompletionContext(state, pos, false);
    const options = [];
    for (const provider of state.languageDataAt<CompletionSource>("autocomplete", pos)) {
      const result = await provider(context);
      if (result) options.push(...result.options);
    }
    return options;
  }

  it("adds LSP candidates on top of the local ones", async () => {
    stubFetch(async () => okResponse([{ label: "Println" }]));
    const doc = "alphaValue\nconst alphabet = 2\nalp";
    // Exactly what CodeEditor builds: local sources first, LSP appended.
    const state = EditorState.create({
      doc,
      extensions: [localCompletion(), lspCompletion({ path: "a.go", debounceMs: DEBOUNCE })],
    });
    const promise = allProviders(state, doc.length);
    await vi.advanceTimersByTimeAsync(DEBOUNCE);
    const labels = (await promise).map((option) => option.label);

    expect(labels).toContain("Println"); // from the language server
    expect(labels).toContain("alphaValue"); // from the buffer, still offered
    expect(labels).toContain("alphabet");
  });

  it("still offers the local candidates when the LSP request fails", async () => {
    stubFetch(async () => jsonResponse({ available: false, reason: "server-not-installed" }, 200));
    const doc = "alphaValue\nconst alphabet = 2\nalp";
    const state = EditorState.create({
      doc,
      extensions: [localCompletion({ keys: true }), lspCompletion({ path: "a.go", debounceMs: DEBOUNCE })],
    });
    const promise = allProviders(state, doc.length);
    await vi.advanceTimersByTimeAsync(DEBOUNCE);
    const labels = (await promise).map((option) => option.label);
    expect(labels).toContain("alphaValue");
    expect(labels).toContain("alphabet");
  });

  it("does not slow the local sources down for a language with no server", async () => {
    // The provider returns null SYNCHRONOUSLY here: no pending promise, so
    // autocompletion() never holds the popup while a round trip is outstanding.
    stubFetch(async () => okResponse([]));
    const state = EditorState.create({
      doc: '{ "name": "value" }\nna',
      extensions: [localCompletion({ keys: true }), lspCompletion({ path: "a.json", debounceMs: DEBOUNCE })],
    });
    const sources = state.languageDataAt<CompletionSource>("autocomplete", 21);
    expect(sources[1](new CompletionContext(state, 21, false))).toBeNull();
    expect(calls).toHaveLength(0);
  });
});
