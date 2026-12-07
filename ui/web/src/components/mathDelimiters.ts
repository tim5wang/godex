/** Normalise LaTeX native math delimiters into the `$` form remark-math parses.
 *
 *  remark-math only recognises `$...$` (inline) and `$$...$$` (display), so a
 *  document written for LaTeX — `\(x^2\)` / `\[\frac{a}{b}\]` — reaches the
 *  Markdown parser as plain text. Worse, markdown itself eats the outer
 *  backslashes first: `\(a\)` renders as `(a)`, so no plugin configuration can
 *  recover the delimiters afterwards. The rewrite therefore has to happen on the
 *  raw source, before parsing.
 *
 *  Why a hand-written scanner instead of one regex: code must survive byte for
 *  byte. A `\(` inside a fenced block, an indented block or an inline code span
 *  is an example to copy, not a formula, and a single regex cannot tell the
 *  difference. The scanner tracks exactly the constructs that make the
 *  difference visible:
 *
 *    * fenced blocks (``` and ~~~, any length, with or without an info string,
 *      unclosed ones run to the end of the document),
 *    * indented code blocks (4 columns of spaces, or a tab),
 *    * inline code spans (a backtick run closed by a run of the same length),
 *    * backslash escapes (`\`` does not open a code span).
 *
 *  Two deliberate rules keep a half-typed or malformed document readable:
 *
 *    1. An opener is only recognised when its backslash is not itself preceded
 *       by a backslash. `\\(` and `\\\(` therefore stay literal, which is what
 *       someone typing a real backslash before a parenthesis means.
 *    2. An opener with no closer inside its own text region — inside the same
 *       block, before the next code span and before a blank line — is left
 *       untouched. Nothing is swallowed and nothing throws.
 *
 *  Scanning is linear in the document size and allocates one output string, so
 *  it can run on every render.
 */

/** A slice of the source that is either prose (rewritable) or code (verbatim). */
interface Segment {
  /** true for a region that must be reproduced exactly as written. */
  code: boolean;
  text: string;
}

/** Columns of leading indentation; a tab advances to the next 4-column stop. */
const INDENT_WIDTH = 4;

/**
 * Rewrite `\(...\)` to `$...$` and `\[...\]` to `$$...$$`, leaving every code
 * region untouched. Returns the input unchanged when it contains no native
 * LaTeX delimiter, so the common case costs one `includes` scan.
 */
export function normalizeMathDelimiters(source: string): string {
  if (!source.includes("\\(") && !source.includes("\\[")) {
    return source;
  }
  return splitBlocks(source)
    .map((block) =>
      block.code
        ? block.text
        : splitInlineCode(block.text)
            .map((segment) => (segment.code ? segment.text : convertText(segment.text)))
            .join(""),
    )
    .join("\n");
}

/**
 * Split the document into fenced / indented code blocks and everything else.
 *
 * Blocks share only the newlines they were split on — callers rejoin them with
 * `"\n"` — so concatenating every block reproduces the source exactly.
 */
function splitBlocks(source: string): Segment[] {
  const lines = source.split("\n");
  const blocks: { code: boolean; lines: string[] }[] = [];
  let index = 0;
  // CommonMark only starts an indented code block at the document start or after
  // a blank line; `text\n    still the same paragraph` is a lazy continuation,
  // and a 4-space indent inside a list item is the item's content, not code.
  let previousLineBlank = true;

  const push = (code: boolean, line: string) => {
    const last = blocks[blocks.length - 1];
    if (last && last.code === code) {
      last.lines.push(line);
      return;
    }
    blocks.push({ code, lines: [line] });
  };

  while (index < lines.length) {
    const line = lines[index];

    const fence = matchFence(line);
    if (fence) {
      const end = findFenceEnd(lines, index, fence);
      for (let i = index; i <= end; i += 1) {
        push(true, lines[i]);
      }
      previousLineBlank = false;
      index = end + 1;
      continue;
    }

    if (!isBlank(line) && indentWidth(line) >= INDENT_WIDTH && previousLineBlank) {
      // One indented block: indented lines plus the blank lines between them. A
      // blank line after the block is absorbed here and simply stays verbatim.
      while (index < lines.length && (isBlank(lines[index]) || indentWidth(lines[index]) >= INDENT_WIDTH)) {
        push(true, lines[index]);
        index += 1;
      }
      previousLineBlank = false;
      continue;
    }

    push(false, line);
    previousLineBlank = isBlank(line);
    index += 1;
  }

  return blocks.map((block) => ({ code: block.code, text: block.lines.join("\n") }));
}

/** Detect an opening ``` / ~~~ fence (at most 3 columns of indent, run of 3+). */
function matchFence(line: string): { char: string; length: number } | null {
  let index = 0;
  while (index < 3 && line[index] === " ") {
    index += 1;
  }
  const char = line[index];
  if (char !== "`" && char !== "~") {
    return null;
  }
  let run = 0;
  while (line[index + run] === char) {
    run += 1;
  }
  return run >= 3 ? { char, length: run } : null;
}

/** Index of the line closing the fence opened at `start`, or the last line when
 *  the fence is never closed (an unclosed fence runs to the end of the file). */
function findFenceEnd(lines: string[], start: number, fence: { char: string; length: number }): number {
  for (let index = start + 1; index < lines.length; index += 1) {
    let cursor = 0;
    while (cursor < 3 && lines[index][cursor] === " ") {
      cursor += 1;
    }
    let run = 0;
    while (lines[index][cursor + run] === fence.char) {
      run += 1;
    }
    if (run < fence.length) {
      continue;
    }
    if (lines[index].slice(cursor + run).trim() !== "") {
      continue;
    }
    return index;
  }
  return lines.length - 1;
}

function isBlank(line: string): boolean {
  return line.trim() === "";
}

function indentWidth(line: string): number {
  let width = 0;
  for (const char of line) {
    if (char === " ") {
      width += 1;
      continue;
    }
    if (char === "\t") {
      width += INDENT_WIDTH - (width % INDENT_WIDTH);
      continue;
    }
    break;
  }
  return width;
}

/** Split prose into inline code spans and the text around them. */
function splitInlineCode(source: string): Segment[] {
  const segments: Segment[] = [];
  let textStart = 0;
  let index = 0;

  while (index < source.length) {
    if (source[index] !== "`" || source[index - 1] === "\\") {
      index += 1;
      continue;
    }
    let run = 0;
    while (source[index + run] === "`") {
      run += 1;
    }
    const close = findBacktickRun(source, index + run, run);
    if (close < 0) {
      // No matching run: CommonMark treats the backticks as literal text.
      index += run;
      continue;
    }
    if (index > textStart) {
      segments.push({ code: false, text: source.slice(textStart, index) });
    }
    segments.push({ code: true, text: source.slice(index, close + run) });
    index = close + run;
    textStart = index;
  }

  if (textStart < source.length) {
    segments.push({ code: false, text: source.slice(textStart) });
  }
  return segments;
}

/** Index of the next backtick run of exactly `length`, or -1 when the span is
 *  not closed before a blank line (an inline span never leaves its paragraph). */
function findBacktickRun(source: string, from: number, length: number): number {
  for (let index = from; index < source.length; index += 1) {
    if (source[index] === "\n" && isBlankLineAhead(source, index)) {
      return -1;
    }
    if (source[index] !== "`" || source[index - 1] === "\\") {
      continue;
    }
    let run = 0;
    while (source[index + run] === "`") {
      run += 1;
    }
    if (run === length) {
      return index;
    }
    index += run - 1;
  }
  return -1;
}

/** True when the line starting after `newlineIndex` holds only whitespace. */
function isBlankLineAhead(source: string, newlineIndex: number): boolean {
  let index = newlineIndex + 1;
  while (index < source.length && (source[index] === " " || source[index] === "\t" || source[index] === "\r")) {
    index += 1;
  }
  return index >= source.length || source[index] === "\n";
}

/** Rewrite the delimiters inside one run of prose. */
function convertText(text: string): string {
  const out: string[] = [];
  let index = 0;

  while (index < text.length) {
    const char = text[index];
    // `\\(` is a real backslash followed by a parenthesis, not an opener.
    const isOpener =
      char === "\\" &&
      text[index - 1] !== "\\" &&
      (text[index + 1] === "(" || text[index + 1] === "[");

    if (isOpener) {
      const closer = text[index + 1] === "(" ? ")" : "]";
      const close = findCloser(text, index + 2, closer);
      if (close >= 0) {
        const body = text.slice(index + 2, close);
        if (body.trim() !== "") {
          out.push(closer === ")" ? toInlineMath(body) : toDisplayMath(body));
          index = close + 2;
          continue;
        }
      }
      // Unclosed or empty: keep the delimiter verbatim instead of swallowing the
      // rest of the paragraph.
      out.push(char);
      index += 1;
      continue;
    }

    out.push(char);
    index += 1;
  }

  return out.join("");
}

/**
 * Index of the `\)` / `\]` closing a formula, or -1.
 *
 * The closer's backslash must not be escaped (`\\)` is a real backslash next to
 * a parenthesis), and a blank line ends the search: math never spans paragraphs,
 * so an unmatched opener cannot consume the rest of the document.
 */
function findCloser(text: string, from: number, closer: ")" | "]"): number {
  for (let index = from; index < text.length - 1; index += 1) {
    if (text[index] === "\n" && isBlankLineAhead(text, index)) {
      return -1;
    }
    if (text[index] === "\\" && text[index + 1] === closer && text[index - 1] !== "\\") {
      return index;
    }
  }
  return -1;
}

/** `\(...\)` → `$...$`. A bare `$` in the body would end the inline span early,
 *  so it is escaped; KaTeX renders `\$` as a dollar sign, which is what the
 *  author wrote. */
function toInlineMath(body: string): string {
  return `$${body.replace(/(^|[^\\])\$/g, "$1\\$")}$`;
}

/** `\[...\]` → `$$...$$` on its own lines, so remark-math parses it as display
 *  (block) math regardless of where the opener sat. */
function toDisplayMath(body: string): string {
  const trimmed = body.replace(/^\n+/, "").replace(/\n+$/, "");
  return `\n\n$$\n${trimmed}\n$$\n\n`;
}
