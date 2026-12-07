import { EditorState, StateField, type Extension, type Text } from "@codemirror/state";
import type { Completion, CompletionContext, CompletionResult, CompletionSource } from "@codemirror/autocomplete";

/**
 * Local (buffer-derived) completion for the Files editor.
 *
 * `@codemirror/lang-json` and `@codemirror/lang-yaml` ship no `autocomplete` language
 * data at all — JSON registers only `closeBrackets`/`indentOnInput`, YAML only
 * `commentTokens`/`indentOnInput` — so those two formats offered nothing even though
 * `CodeEditor` has always installed `autocompletion()`. Instead of adding a JSON Schema
 * or YAML-path dependency, this module reuses what the buffer already contains:
 * identifiers, `key:` names, and the indentation level of each key.
 *
 * The extension is meant to be appended AFTER the language support: `EditorState`
 * collects `autocomplete` providers in extension order, so appending is what ranks these
 * sources below a language's own and keeps them from masking it.
 */
export const MAX_WORDS = 500;
export const MAX_KEYS = 500;

/** Labels shorter than this are noise ("if", "a", "x"), not useful candidates. */
const MIN_LABEL_LENGTH = 2;

/**
 * Documents longer than this are not indexed at all.
 *
 * The scan is line-oriented and allocation-light, but a multi-megabyte minified file
 * would still pay for a word list no popup can use. The cap bounds that worst case;
 * measured cost at the cap is ~4 ms (`wordCompletion.test.ts`, "indexes the largest
 * document it accepts…"), and the 300 ms throttle means that scan does not happen on
 * every keystroke.
 */
export const MAX_INDEX_CHARS = 400_000;

/**
 * Minimum spacing between two index rebuilds.
 *
 * Without it, each keystroke while the popup is open would rescan the buffer. During
 * continuous typing the popup keeps using an index at most this old: the word being typed
 * right now is deliberately not a candidate, since a word has to already exist elsewhere
 * in the file to be worth completing to.
 */
export const THROTTLE_MS = 300;

/** Identifier shape that is useful both in code and in `key:` names. */
const IDENTIFIER = /[A-Za-z_$][A-Za-z0-9_$]*/g;
const PREFIX = /[A-Za-z_$][A-Za-z0-9_$]*$/;
const VALID_FOR = /^[A-Za-z0-9_$]*$/;

/**
 * Quoted key anywhere on a line: JSON/JSONC `"key":` and `'key':`. Anchoring this at
 * the line start would miss every key of a single-line JSON object, which is the common
 * shape of the small config files this editor opens.
 */
const QUOTED_KEY = /(?:"([^"\n]{1,120})"|'([^'\n]{1,120})')[ \t]*:/g;

/**
 * Bare key at the start of a line (after indentation) — YAML and properties style. The
 * captured whitespace is the key's indentation level, which is what "same level" means
 * for YAML. Deliberately line-anchored: a bare `word:` inside a value is not a key.
 */
const BARE_KEY = /^([ \t]*)([A-Za-z_$][\w$.-]{0,120})[ \t]*:/;

/** A key of the document ranks above a plain word, but below a same-level sibling key. */
export const KEY_BOOST = 1;

/** A key at the cursor's own indentation level beats one found at another level. */
export const SAME_LEVEL_BOOST = 99;

/*
 * Fallback word options carry NO `boost` and NO `type` — not even `boost: 0`.
 *
 * This is load-bearing, not cosmetic. `sortOptions` in `@codemirror/autocomplete` keeps two
 * options as separate rows unless `label`, `detail`, `type` (when both have one), `apply`
 * and `boost` all compare equal — and it compares `boost` with `!=`, so an explicit
 * `boost: 0` does NOT equal an absent `boost`. Spelling out `boost: 0` here would therefore
 * render every Go/TS variable twice: once from the language's own source, once from this
 * fallback. Emitting bare `{ label }` merges the row into the language's typed option, and
 * the post-merge tie-break (`score()` rewards a known `type`) keeps the language's version.
 *
 * Lower priority is expressed by provider order instead: the fallback is appended after the
 * language support, so it is listed last wherever scores differ.
 */

export interface WordIndex {
  /** Deduplicated identifiers, capped at {@link MAX_WORDS}; no `type` set. */
  words: Completion[];
  /** `key:` names in document order, with their leading whitespace. */
  keys: { label: string; indent: string }[];
  /** Key names grouped by their exact leading whitespace (for same-level boosting). */
  byIndent: Map<string, string[]>;
  /** Key labels, so the word source can omit them and avoid showing a key twice. */
  keyLabels: Set<string>;
  /** True when the document exceeded {@link MAX_INDEX_CHARS} and was not indexed. */
  skipped: boolean;
}

function emptyIndex(): WordIndex {
  return { words: [], keys: [], byIndent: new Map(), keyLabels: new Set(), skipped: true };
}

/**
 * Memo keyed by the document object: `Text` is immutable and every version is a new
 * instance, so an entry is exactly as fresh as the document it describes, and stale
 * versions are dropped by GC. Repeat queries within one keystroke (open, filter, redraw)
 * are therefore free.
 */
const memo = new WeakMap<Text, WordIndex>();

/** Index for one immutable document version (built at most once per version). */
export function wordIndex(doc: Text): WordIndex {
  const cached = memo.get(doc);
  if (cached) return cached;
  const index = doc.length > MAX_INDEX_CHARS ? emptyIndex() : buildIndex(doc);
  memo.set(doc, index);
  return index;
}

function buildIndex(doc: Text): WordIndex {
  // One pass collects both lists, so the file is walked once rather than twice, and both
  // caps bound the work regardless of how repetitive the file is.
  const words: Completion[] = [];
  const seenWords = new Set<string>();
  const keys: { label: string; indent: string }[] = [];
  const seenKeys = new Set<string>();
  const byIndent = new Map<string, string[]>();

  const addKey = (label: string, indent: string) => {
    if (label.length < MIN_LABEL_LENGTH || seenKeys.has(label) || keys.length >= MAX_KEYS) return;
    seenKeys.add(label);
    keys.push({ label, indent });
    const siblings = byIndent.get(indent);
    if (siblings) siblings.push(label);
    else byIndent.set(indent, [label]);
  };

  for (let n = 1; n <= doc.lines; n++) {
    const text = doc.line(n).text;
    if (!text) continue;

    if (words.length < MAX_WORDS) {
      IDENTIFIER.lastIndex = 0;
      let match: RegExpExecArray | null;
      while ((match = IDENTIFIER.exec(text))) {
        const word = match[0];
        if (word.length < MIN_LABEL_LENGTH || seenWords.has(word)) continue;
        seenWords.add(word);
        words.push({ label: word });
        if (words.length >= MAX_WORDS) break;
      }
    }

    if (keys.length < MAX_KEYS) {
      const bare = BARE_KEY.exec(text);
      const lineIndent = bare ? bare[1] : text.match(/^[ \t]*/)?.[0] ?? "";
      if (bare) addKey(bare[2], lineIndent);

      QUOTED_KEY.lastIndex = 0;
      let quoted: RegExpExecArray | null;
      while ((quoted = QUOTED_KEY.exec(text))) {
        addKey(quoted[1] ?? quoted[2], lineIndent);
      }
    }
  }

  return { words, keys, byIndent, keyLabels: seenKeys, skipped: false };
}

/** Leading whitespace of the cursor's line — the YAML "same level" key. */
function lineIndent(context: CompletionContext): string {
  return context.state.doc.lineAt(context.pos).text.match(/^[ \t]*/)?.[0] ?? "";
}

/** Shared prologue: the word being typed, or null when the popup should stay shut. */
function prefix(context: CompletionContext): { from: number; text: string } | null {
  const token = context.matchBefore(PREFIX);
  if (!token) return context.explicit ? { from: context.pos, text: "" } : null;
  // A caret resting on whitespace or punctuation must not open the popup on its own.
  if (!token.text && !context.explicit) return null;
  return token;
}

function result(from: number, options: Completion[]): CompletionResult | null {
  // Never return an empty result: `null` means "this source has nothing", while an empty
  // option list would still be a claim the popup has to resolve.
  if (!options.length) return null;
  return { from, options, validFor: VALID_FOR };
}

/**
 * Key labels of the buffer, as `property` completions, optionally with the keys of the
 * cursor's own indentation level boosted to the top.
 */
export function keyOptions(index: WordIndex, context: CompletionContext, preferSameLevel: boolean): CompletionResult | null {
  const token = prefix(context);
  if (!token) return null;
  const sameLevel = preferSameLevel ? index.byIndent.get(lineIndent(context)) ?? [] : [];
  const options: Completion[] = [];
  const seen = new Set<string>();
  const add = (label: string, boost: number) => {
    if (seen.has(label)) return;
    seen.add(label);
    options.push({ label, type: "property", boost });
  };
  for (const label of sameLevel) add(label, SAME_LEVEL_BOOST);
  for (const key of index.keys) add(key.label, KEY_BOOST);
  return result(token.from, options);
}

/**
 * Buffer identifiers. With `omitKeys`, the labels already offered as keys are skipped:
 * emitting a label from both sources would show two rows for it, because the popup only
 * merges options whose `type` and `boost` agree.
 */
export function wordOptions(index: WordIndex, context: CompletionContext, omitKeys: boolean): CompletionResult | null {
  const token = prefix(context);
  if (!token) return null;
  const options: Completion[] = [];
  for (const word of index.words) {
    if (omitKeys && index.keyLabels.has(word.label)) continue;
    // Bare `{ label }` on purpose — see the note above the index types.
    options.push({ label: word.label });
  }
  return result(token.from, options);
}

type IndexCell = { index: WordIndex; builtAt: number };

export interface CompletionOptions {
  /** Also offer the document's `key:` names, typed `property`. JSON/YAML turn this on. */
  keys?: boolean;
  /** Boost keys at the cursor's indentation level. Meaningful with `keys`. */
  preferSameLevel?: boolean;
  /** Overrides {@link THROTTLE_MS}; 0 rebuilds on every document change. */
  throttleMs?: number;
  /** Injectable clock, so the throttle is testable without sleeping. */
  now?: () => number;
}

/**
 * The throttled index, as a state field.
 *
 * A field rather than a module global keeps editors independent: two open files never
 * share a word list, and closing a tab drops its index with its state.
 */
function indexField(options: CompletionOptions): StateField<IndexCell> {
  const throttleMs = options.throttleMs ?? THROTTLE_MS;
  const now = options.now ?? Date.now;
  return StateField.define<IndexCell>({
    create(state) {
      return { index: wordIndex(state.doc), builtAt: now() };
    },
    update(value, tr) {
      if (!tr.docChanged) return value;
      if (now() - value.builtAt < throttleMs) return value;
      return { index: wordIndex(tr.state.doc), builtAt: now() };
    },
  });
}

/**
 * Local completion: buffer words (plus, for `keys: true`, the document's `key:` names).
 *
 * Append the result AFTER `loadLanguageSupport(...)`, which makes this the last
 * `autocomplete` provider and therefore the lowest priority.
 *
 * This provider does not simply append its own candidates: it first asks the OTHER
 * providers what they will offer, and drops any label they already claim. That is not
 * belt-and-braces — `sortOptions` in `@codemirror/autocomplete` de-duplicates only
 * ADJACENT entries, after sorting by score, and a typed language option outranks an
 * untyped fallback (`score()` adds 1 for a known `type`). Two rows for the same label
 * therefore never become adjacent and both survive. Measured before this filtering: `main`,
 * `value`, `package` and `const` were each listed twice in a real Go file. Filtering by
 * label is the only way to guarantee one row per candidate.
 *
 * The source is therefore asynchronous: it awaits the other providers. They are all
 * synchronous and already hold a parsed tree, so this settles in a microtask, and
 * `autocompletion()` is built for async sources (`validFor` still keeps the result usable
 * while typing).
 */
export function localCompletion(options: CompletionOptions = {}): Extension {
  const field = indexField(options);
  const preferSameLevel = options.preferSameLevel ?? false;
  const withKeys = options.keys ?? false;

  /** This editor's own candidates, keys first (they are the more specific option). */
  const ownOptions = (index: WordIndex, context: CompletionContext): CompletionResult | null => {
    const keys = withKeys ? keyOptions(index, context, preferSameLevel) : null;
    const words = wordOptions(index, context, withKeys);
    if (!keys) return words;
    if (!words) return keys;
    // Both anchor `from` at the same typed-prefix token, so one result can carry both
    // lists; the popup sorts them by score anyway.
    return { ...keys, options: [...keys.options, ...words.options] };
  };

  /** Labels the other (language) providers offer for this same query. */
  const claimedElsewhere = async (context: CompletionContext, self: CompletionSource): Promise<Set<string>> => {
    const claimed = new Set<string>();
    for (const provider of context.state.languageDataAt<CompletionSource>("autocomplete", context.pos)) {
      // Identity comparison: `languageDataAt` includes this very provider, and asking
      // ourselves would recurse.
      if (provider === self) continue;
      const result = await provider(context);
      for (const option of result?.options ?? []) claimed.add(option.label);
    }
    return claimed;
  };

  const self: CompletionSource = async (context) => {
    const cell = context.state.field(field, false);
    const mine = ownOptions(cell ? cell.index : wordIndex(context.state.doc), context);
    if (!mine) return null;

    const claimed = await claimedElsewhere(context, self);
    const options = mine.options.filter((option) => !claimed.has(option.label));
    return options.length ? { ...mine, options } : null;
  };

  return [field, EditorState.languageData.of(() => [{ autocomplete: self }])];
}
