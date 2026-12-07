import { describe, expect, it } from "vitest";
import { loadLanguageSupport, type EditorLanguageId } from "./editorLanguage";
import { EditorState, type Extension, type StateField } from "@codemirror/state";
import { CompletionContext, type Completion, type CompletionSource } from "@codemirror/autocomplete";
import {
  KEY_BOOST,
  MAX_INDEX_CHARS,
  MAX_WORDS,
  SAME_LEVEL_BOOST,
  THROTTLE_MS,
  keyOptions,
  localCompletion,
  wordIndex,
  wordOptions,
  type WordIndex,
} from "./wordCompletion";

/**
 * Run every `autocomplete` provider the state exposes, in provider (= extension) order.
 *
 * `localCompletion` is asynchronous by design (it awaits the language providers to learn
 * which labels they claim), so this awaits every provider.
 */
async function complete(
  state: EditorState,
  pos: number,
  explicit = false,
): Promise<{ labels: string[]; options: Completion[]; providers: number }> {
  const context = new CompletionContext(state, pos, explicit);
  const sources = state.languageDataAt<CompletionSource>("autocomplete", pos);
  const options: Completion[] = [];
  for (const source of sources) {
    const result = await source(context);
    if (result) options.push(...result.options);
  }
  return { labels: options.map((option) => option.label), options, providers: sources.length };
}

// `CompletionResult.options` is a readonly array, so the parameter has to accept it.
function labelsOf(result: { options: readonly Completion[] } | null): string[] {
  return result ? result.options.map((option) => option.label) : [];
}

describe("wordIndex", () => {
  it("collects deduplicated identifiers and drops one-character noise", () => {
    const state = EditorState.create({ doc: "alpha beta alpha\nb gamma\n" });
    expect(wordIndex(state.doc).words.map((word) => word.label)).toEqual(["alpha", "beta", "gamma"]);
  });

  it("extracts quoted JSON keys and indented YAML keys", () => {
    const json = EditorState.create({ doc: '{ "name": "value", "version": "1" }' });
    expect(wordIndex(json.doc).keys.map((key) => key.label)).toEqual(["name", "version"]);

    const yaml = EditorState.create({ doc: "top:\n  name: a\n  nested:\n    deep: b\n" });
    const index = wordIndex(yaml.doc);
    expect(index.keys).toEqual([
      { label: "top", indent: "" },
      { label: "name", indent: "  " },
      { label: "nested", indent: "  " },
      { label: "deep", indent: "    " },
    ]);
    expect(index.byIndent.get("  ")).toEqual(["name", "nested"]);
  });

  it("caps the word list at MAX_WORDS", () => {
    const doc = Array.from({ length: MAX_WORDS + 100 }, (_, i) => `word${i}`).join("\n");
    expect(wordIndex(EditorState.create({ doc }).doc).words).toHaveLength(MAX_WORDS);
  });

  it("skips documents above the size cap instead of scanning them", () => {
    const doc = `${"a".repeat(MAX_INDEX_CHARS)}\nidentifier\n`;
    const index = wordIndex(EditorState.create({ doc }).doc);
    expect(index.skipped).toBe(true);
    expect(index.words).toEqual([]);
  });

  it("memoizes per document version, so repeated queries do not rescan", () => {
    const state = EditorState.create({ doc: "alpha beta\n" });
    expect(wordIndex(state.doc)).toBe(wordIndex(state.doc));
    const next = state.update({ changes: { from: 0, insert: "gamma " } }).state;
    expect(wordIndex(next.doc)).not.toBe(wordIndex(state.doc));
    expect(wordIndex(next.doc).words.map((word) => word.label)).toContain("gamma");
  });

  it("indexes the largest document it accepts within a millisecond budget", () => {
    // ~400 KB — exactly the worst case MAX_INDEX_CHARS allows.
    const line = "  const someIdentifier = compute(anotherValue, 42); // note\n";
    const doc = line.repeat(Math.ceil(MAX_INDEX_CHARS / line.length)).slice(0, MAX_INDEX_CHARS);

    // Distinct `Text` instances, because the memo is keyed by document identity: reusing
    // one instance would measure the cache hit (0 ms) instead of a scan. Building them up
    // front keeps `Text` construction out of the measured window.
    const ITERATIONS = 20;
    const versions = Array.from({ length: ITERATIONS }, () => EditorState.create({ doc }).doc);
    expect(new Set(versions).size).toBe(ITERATIONS);

    wordIndex(versions[0]); // warm the JIT
    const started = performance.now();
    for (const version of versions) wordIndex(version);
    const perScan = (performance.now() - started) / ITERATIONS;
    console.log(`index scan @ ${MAX_INDEX_CHARS} chars: ${perScan.toFixed(3)} ms`);
    expect(perScan).toBeLessThan(50);
  });
});

describe("wordOptions (generic fallback source)", () => {
  const doc = "const alphaValue = 1;\nconst alphabet = 2;\nal\n";

  it("offers buffer identifiers and anchors `from` at the typed prefix", () => {
    const state = EditorState.create({ doc });
    const result = wordOptions(wordIndex(state.doc), new CompletionContext(state, doc.lastIndexOf("al") + 2, false), false);
    expect(result).not.toBeNull();
    expect(result!.from).toBe(doc.lastIndexOf("al"));
    // `al` itself is in the buffer, so it is a candidate too — it is simply not offered:
    // an exact match is filtered out by the popup, not by the source.
    expect(labelsOf(result)).toEqual(["const", "alphaValue", "alphabet", "al"]);
  });

  it("stays closed on whitespace unless the popup was requested explicitly", () => {
    const state = EditorState.create({ doc: "alpha \n" });
    const index = wordIndex(state.doc);
    expect(wordOptions(index, new CompletionContext(state, "alpha ".length, false), false)).toBeNull();
    expect(wordOptions(index, new CompletionContext(state, "alpha ".length, true), false)).not.toBeNull();
  });

  it("emits bare options, with no `boost` and no `type`", () => {
    // Load-bearing, not cosmetic: `sortOptions` compares `boost` with `!=`, so an explicit
    // `boost: 0` would NOT merge with a language option that omits `boost`, and every
    // Go/TS variable would be listed twice. An explicit `type` would break the merge the
    // same way. See the note in wordCompletion.ts.
    const state = EditorState.create({ doc: "alphaValue\n" });
    const result = wordOptions(wordIndex(state.doc), new CompletionContext(state, 3, false), false);
    expect(result!.options[0]).toEqual({ label: "alphaValue" });
    expect(Object.keys(result!.options[0]).sort()).toEqual(["label"]);
  });

  it("omits labels the key source already offers, so a key is never listed twice", async () => {
    const doc = '{ "name": "value" }\nna';
    const state = EditorState.create({ doc });
    const index = wordIndex(state.doc);
    expect(labelsOf(wordOptions(index, new CompletionContext(state, doc.length, false), false))).toContain("name");
    expect(labelsOf(wordOptions(index, new CompletionContext(state, doc.length, false), true))).not.toContain("name");

    // End to end through the extension: `name` shows up exactly once.
    const wired = EditorState.create({ doc, extensions: localCompletion({ keys: true }) });
    const { labels } = await complete(wired, doc.length);
    expect(labels.filter((label) => label === "name")).toHaveLength(1);
  });
});

describe("keyOptions", () => {
  it("offers document keys as `property` completions", () => {
    const doc = '{ "name": "value", "version": "1" }\n  "na"';
    const state = EditorState.create({ doc });
    const result = keyOptions(wordIndex(state.doc), new CompletionContext(state, doc.length - 1, false), false);
    expect(labelsOf(result)).toEqual(["name", "version"]);
    expect(result!.options.every((option) => option.type === "property")).toBe(true);
  });

  it("reorders candidates so YAML siblings come first, without changing the candidate set", () => {
    const doc = "top:\n  name: a\n  nested:\n    deep: b\n  n";
    const state = EditorState.create({ doc });
    const index = wordIndex(state.doc);
    const pos = doc.length;
    const flat = keyOptions(index, new CompletionContext(state, pos, false), false);
    const sameLevel = keyOptions(index, new CompletionContext(state, pos, false), true);

    expect([...labelsOf(sameLevel)].sort()).toEqual([...labelsOf(flat)].sort());
    expect(labelsOf(sameLevel).slice(0, 2)).toEqual(["name", "nested"]);
    expect(labelsOf(flat).slice(0, 2)).toEqual(["top", "name"]);
    expect(sameLevel!.options[0].boost).toBe(SAME_LEVEL_BOOST);
    // A plain key ranks above a plain word, and below a same-level sibling key.
    expect(flat!.options[0].boost).toBe(KEY_BOOST);
    expect(KEY_BOOST).toBeGreaterThan(0);
    expect(KEY_BOOST).toBeLessThan(SAME_LEVEL_BOOST);
  });
});

describe("localCompletion index throttling", () => {
  /** `localCompletion` returns `[field, languageData]`; the field is always element 0. */
  function fieldOf(extension: Extension): StateField<{ index: WordIndex; builtAt: number }> {
    expect(Array.isArray(extension)).toBe(true);
    return (extension as unknown[])[0] as StateField<{ index: WordIndex; builtAt: number }>;
  }

  it("reuses the previous index inside the window and rebuilds after it", () => {
    let clock = 1_000;
    const extension = localCompletion({ throttleMs: THROTTLE_MS, now: () => clock });
    const field = fieldOf(extension);
    const words = (state: EditorState) => state.field(field).index.words.map((word) => word.label);

    let state = EditorState.create({ doc: "alpha\n", extensions: extension });
    expect(words(state)).toEqual(["alpha"]);

    // 100 ms later — inside the window, so the index is intentionally NOT rebuilt.
    clock += 100;
    state = state.update({ changes: { from: state.doc.length, insert: " bet" } }).state;
    expect(words(state)).toEqual(["alpha"]);

    // Past the window: the next change rebuilds and picks up both new words.
    clock += THROTTLE_MS;
    state = state.update({ changes: { from: state.doc.length, insert: "a gamma" } }).state;
    expect(words(state)).toEqual(["alpha", "beta", "gamma"]);
  });

  it("rebuilds on every change when the throttle is disabled", () => {
    let clock = 0;
    const extension = localCompletion({ throttleMs: 0, now: () => clock });
    const field = fieldOf(extension);
    let state = EditorState.create({ doc: "alpha\n", extensions: extension });
    state = state.update({ changes: { from: state.doc.length, insert: " beta" } }).state;
    expect(state.field(field).index.words.map((word) => word.label)).toEqual(["alpha", "beta"]);
  });
});

describe("duplicate rows", () => {
  /**
   * Faithful copy of the row-dedupe rule in `@codemirror/autocomplete`'s `sortOptions`:
   * adjacent entries are merged only when every field below compares equal (with `!=`,
   * so `0` and `undefined` differ), after sorting by `score()`. A post-merge replacement
   * keeps whichever of the two scores higher.
   */
  const score = (o: Completion) => (o.boost || 0) * 100 + (o.apply ? 10 : 0) + (o.info ? 5 : 0) + (o.type ? 1 : 0);

  function rows(options: readonly Completion[]): string[] {
    const sorted = [...options].sort(
      (a, b) => score(b) - score(a) || (a.sortText || a.label).localeCompare(b.sortText || b.label),
    );
    const kept: Completion[] = [];
    let prev: Completion | null = null;
    for (const cur of sorted) {
      const merges =
        prev &&
        prev.label == cur.label &&
        (prev as any).detail == (cur as any).detail &&
        !((prev as any).type != null && (cur as any).type != null && (prev as any).type != (cur as any).type) &&
        (prev as any).apply == (cur as any).apply &&
        (prev as any).boost == (cur as any).boost;
      if (!merges) kept.push(cur);
      else if (score(cur) > score(prev!)) kept[kept.length - 1] = cur;
      prev = cur;
    }
    return kept.map((option) => option.label);
  }

  function duplicated(labels: string[]): string[] {
    return [...new Set(labels.filter((label, index) => labels.indexOf(label) !== index))].sort();
  }

  async function optionsByProvider(language: EditorLanguageId, doc: string, pos: number): Promise<Completion[][]> {
    const state = EditorState.create({ doc, extensions: (await loadLanguageSupport(language))! });
    const context = new CompletionContext(state, pos, false);
    const perProvider: Completion[][] = [];
    for (const source of state.languageDataAt<CompletionSource>("autocomplete", pos)) {
      const result = await source(context);
      perProvider.push(result ? [...result.options] : []);
    }
    return perProvider;
  }

  it("adds no duplicate row that was not already produced by the language package", async () => {
    // The invariant that actually matters, and the reason `localCompletion` filters by
    // label before returning: `sortOptions` only merges ADJACENT rows, and a typed
    // language option outranks an untyped fallback, so the same label from two providers
    // can survive as two rows. Comparing against the language-only baseline isolates MY
    // contribution from duplicates the language package ships on its own.
    const cases: { language: EditorLanguageId; doc: string; pos: number }[] = [
      { language: "go", doc: "package main\n\nfunc main() {\n\tvalue := 1\n\tva\n}\n", pos: 0 },
      { language: "typescript", doc: "const myValue = 1;\nfunction f() {\n  myV\n}\n", pos: 0 },
      { language: "json", doc: '{"name": 1, "value": 2}\n  "n', pos: 0 },
      { language: "yaml", doc: "top:\n  name: a\n  nested:\n    deep: b\n  n", pos: 0 },
      { language: "sql", doc: "sel", pos: 0 },
    ];

    for (const { language, doc } of cases) {
      const pos =
        language === "go" ? doc.indexOf("\tva\n") + 3 : language === "typescript" ? doc.indexOf("myV\n") + 3 : doc.length;
      const perProvider = await optionsByProvider(language, doc, pos);
      // The local source is appended last by `loadLanguageSupport`.
      const baseline = duplicated(rows(perProvider.slice(0, -1).flat()));
      const wired = duplicated(rows(perProvider.flat()));
      expect({ language, introduced: wired.filter((label) => !baseline.includes(label)) }).toEqual({
        language,
        introduced: [],
      });
    }
  });

  it("really does suppress a label the language already offers", async () => {
    // Guards the filter itself, so the test above cannot pass just because the fallback
    // happened to contribute nothing.
    const doc = "package main\n\nfunc main() {\n\tvalue := 1\n\tva\n}\n";
    const pos = doc.indexOf("\tva\n") + 3;
    const perProvider = await optionsByProvider("go", doc, pos);
    const languageLabels = new Set(perProvider.slice(0, -1).flat().map((option) => option.label));
    const localLabels = perProvider[perProvider.length - 1].map((option) => option.label);

    // `value` exists in the buffer and in lang-go's scope source, so the local source must
    // not re-offer it…
    expect(languageLabels.has("value")).toBe(true);
    expect(localLabels).not.toContain("value");
    // …while words only it knows about still get through.
    expect(perProvider[perProvider.length - 1].length).toBeGreaterThan(0);
  });
});
