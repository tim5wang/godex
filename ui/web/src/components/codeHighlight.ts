import hljs from "highlight.js/lib/core";
import bash from "highlight.js/lib/languages/bash";
import cpp from "highlight.js/lib/languages/cpp";
import css from "highlight.js/lib/languages/css";
import go from "highlight.js/lib/languages/go";
import json from "highlight.js/lib/languages/json";
import markdown from "highlight.js/lib/languages/markdown";
import python from "highlight.js/lib/languages/python";
import sql from "highlight.js/lib/languages/sql";
import typescript from "highlight.js/lib/languages/typescript";
import xml from "highlight.js/lib/languages/xml";
import yaml from "highlight.js/lib/languages/yaml";

/**
 * Syntax highlighting for fenced code blocks in chat markdown.
 *
 * highlight.js is imported through `lib/core` and each grammar is registered
 * explicitly. The default entry (`highlight.js`) pulls in ~40 grammars, and
 * `highlightAuto()` would additionally keep all of them: this file must stay
 * at "core + the languages actually worth their bytes".
 *
 * Only explicitly tagged fences are highlighted (```go) — see `highlightCode`.
 * Untagged fences and inline code stay plain text, so nothing is guessed.
 *
 * Everything here lives in the lazy `MarkdownRenderer` chunk; none of it
 * reaches first paint or an index.html preload.
 *
 * Grammar budget (measured, see the card). Core plus the grammars below puts
 * the lazy MarkdownRenderer chunk at about +24.5 KB gzip, inside the 25 KB
 * budget.
 *
 * Two grammars from the requested list are deliberately not imported, because
 * together they push the chunk past that budget (measured by removing each one
 * from the full set and rebuilding):
 *   - `rust`  (~1.0 KB gzip)
 *   - `java`  (~0.8 KB gzip)
 * They were the right two to drop: across this repo's 1155 tagged fences, rust
 * and java appear 0 times, while every grammar kept below is at or near the
 * top of that census. Both degrade exactly like any unknown language: the
 * fence renders as plain text, the pre-existing behaviour. Re-adding either is
 * a one-line import plus a `registerLanguage` call if the budget is raised.
 */
const LANGUAGES = {
  bash,
  css,
  go,
  json,
  markdown,
  python,
  sql,
  typescript,
  xml,
  yaml,
};

for (const [name, language] of Object.entries(LANGUAGES)) {
  hljs.registerLanguage(name, language);
}

// Common fence tags that would otherwise miss the grammar they obviously mean.
// `bash` only ships sh/zsh aliases; ```shell is a frequent tag and must not
// silently render as plain text.
hljs.registerAliases(["shell", "console"], { languageName: "bash" });

// ```javascript / ```js reuse the TypeScript grammar instead of importing
// javascript.js as well (242 bytes gzip, and that is exactly the headroom this
// needed). The TS grammar is a superset; on plain JavaScript — arrows,
// template literals, classes with private fields, regex, JSDoc, optional
// chaining, labels, BigInt, async/await, object literals — its output is
// byte-identical to javascript.js (checked sample by sample). Only TypeScript
// syntax inside a ```javascript fence now also colours, which is harmless.
hljs.registerLanguage("javascript", typescript);
hljs.registerAliases(["js", "jsx", "mjs", "cjs"], { languageName: "javascript" });

// ```c reuses the C++ grammar rather than importing c.js too (~1.1 KB gzip).
// C++ is a superset and highlights plain C identically on
// preprocessor/struct/printf samples; consequence: a few C++-only keywords are
// also coloured inside ```c blocks.
hljs.registerLanguage("c", cpp);
hljs.registerLanguage("cpp", cpp);

/** Rendered results per language+source, so streaming re-renders of the same
 * message do not re-parse the same block. Bounded to keep memory flat. */
const CACHE_LIMIT = 200;
const cache = new Map<string, string | null>();

/**
 * Highlight `code` as `language` and return HTML made only of span wrappers
 * around HTML-escaped text.
 *
 * Returns null when the language is not registered (caller renders plain
 * text), when highlighting throws, or when the produced markup fails the
 * containment check below.
 */
export function highlightCode(code: string, language: string): string | null {
  const key = `${language}\u0000${code}`;
  const cached = cache.get(key);
  if (cached !== undefined) {
    return cached;
  }

  const html = renderHighlight(code, language);
  if (cache.size >= CACHE_LIMIT) {
    const oldest = cache.keys().next();
    if (!oldest.done) {
      cache.delete(oldest.value);
    }
  }
  cache.set(key, html);
  return html;
}

/** True when this renderer knows the language (aliases such as `js`, `ts`,
 * `sh`, `yml`, `html`, `c++` are resolved by highlight.js itself). */
export function isHighlightLanguage(language: string): boolean {
  return Boolean(hljs.getLanguage(language));
}

function renderHighlight(code: string, language: string): string | null {
  if (typeof code !== "string" || code === "" || !isHighlightLanguage(language)) {
    return null;
  }
  try {
    const { value } = hljs.highlight(code, { language, ignoreIllegals: true });
    return containsOnlySpans(value, code) ? value : null;
  } catch {
    // A grammar blowing up must never break the message: fall back to text.
    return null;
  }
}

/**
 * Security gate for the `dangerouslySetInnerHTML` sink.
 *
 * highlight.js escapes every text chunk through `escapeHTML` (&, <, >, ", ')
 * and only wraps already-escaped chunks in a span, so the output can never
 * contain markup from the code itself. Rather than trusting that invariant
 * blindly, this verifies it per render: stripping every span wrapper must give
 * back exactly the escaped source. Any other tag, attribute or entity shape
 * (e.g. a grammar emitting `<img>`, or an unescaped `<`) makes the residue
 * differ and the caller falls back to plain text.
 *
 * The class value is restricted to `[\w .-]`, which excludes `=`, quotes and
 * angle brackets — an attribute cannot be smuggled in or broken out of. The
 * `hljs-` prefix is not required because the html/xml grammar emits
 * `<span class="language-javascript">` for embedded `<script>` / `<style>`.
 */
export function containsOnlySpans(html: string, code: string): boolean {
  const stripped = html.replace(/<\/?span(?: class="[\w .-]*")?>/g, "");
  return stripped === escapeHtml(code);
}

function escapeHtml(value: string): string {
  return value
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#x27;");
}
