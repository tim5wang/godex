import { describe, expect, it } from "vitest";
import { normalizeMathDelimiters } from "./mathDelimiters";

// The contract for LaTeX native delimiters:
//   \(...\)  -> $...$      (inline math)
//   \[...\]  -> $$...$$    (display math, on its own lines)
// and CODE IS SACRED: nothing inside a fenced block, an indented block or an
// inline code span may be rewritten. Those are the cases a regex gets wrong.

describe("normalizeMathDelimiters inline math", () => {
  it("rewrites \\(...\\) to $...$", () => {
    expect(normalizeMathDelimiters("Einstein: \\(E=mc^2\\).")).toBe("Einstein: $E=mc^2$.");
  });

  it("keeps the formula body, backslashes included", () => {
    expect(normalizeMathDelimiters("\\(\\frac{a}{b}\\)")).toBe("$\\frac{a}{b}$");
  });

  it("rewrites several formulas in one paragraph", () => {
    expect(normalizeMathDelimiters("a \\(x\\) and b \\(y\\)")).toBe("a $x$ and b $y$");
  });

  it("leaves $...$ alone", () => {
    const source = "keep $x^2$ and $\\alpha$ exactly";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });
});

describe("normalizeMathDelimiters display math", () => {
  it("rewrites \\[...\\] onto its own $$ block", () => {
    expect(normalizeMathDelimiters("\\[\\frac{a}{b}\\]")).toBe("\n\n$$\n\\frac{a}{b}\n$$\n\n");
  });

  it("handles a multi-line \\[...\\] body", () => {
    const out = normalizeMathDelimiters("\\[\n\\sum_{i=1}^{n} i\n\\]");
    expect(out).toBe("\n\n$$\n\\sum_{i=1}^{n} i\n$$\n\n");
  });

  it("leaves $$...$$ alone", () => {
    const source = "$$\n\\sum_i i\n$$";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("does not confuse \\( with \\[", () => {
    expect(normalizeMathDelimiters("\\(a\\) and \\[b\\]")).toBe("$a$ and \n\n$$\nb\n$$\n\n");
  });

  // Known limitation, recorded on purpose: a display formula written mid-line
  // becomes a block, so the sentence around it is split into paragraphs. LaTeX
  // itself does the same (\\[...\\] is a display construct), and keeping it
  // inline would mean emitting `$$x$$` mid-line, which remark-math would not
  // treat as display math anyway.
  it("moves a mid-paragraph \\[...\\] onto its own block", () => {
    expect(normalizeMathDelimiters("before \\[x\\] after")).toBe("before \n\n$$\nx\n$$\n\n after");
  });
});

describe("normalizeMathDelimiters fenced code blocks", () => {
  it("keeps \\( and \\[ inside a ``` fence", () => {
    const source = "```\nStex \\(x\\) and \\[y\\]\n```";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("keeps them inside a fence with a language identifier", () => {
    const source = "```md\ntext \\(x\\)\n```";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("keeps them inside a ~~~ fence", () => {
    const source = "~~~\n\\(x\\)\n~~~";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("keeps them inside a longer fence", () => {
    const source = "````\n```\n\\(x\\)\n```\n````";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("keeps an unclosed fence verbatim to the end of the document", () => {
    const source = "```\n\\(x\\)\nstill code";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("still rewrites prose around a fence", () => {
    expect(normalizeMathDelimiters("\\(a\\)\n\n```\n\\(b\\)\n```\n\n\\(c\\)")).toBe(
      "$a$\n\n```\n\\(b\\)\n```\n\n$c$",
    );
  });

  it("does not treat an indented fence as prose", () => {
    const source = "   ```\n   \\(x\\)\n   ```";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });
});

describe("normalizeMathDelimiters indented code blocks", () => {
  it("keeps \\( inside a 4-space indented block", () => {
    const source = "text\n\n    sample \\(x\\)\n    more \\(y\\)";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("keeps them inside a tab-indented block", () => {
    const source = "text\n\n\tsample \\(x\\)";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("treats 4 spaces after a paragraph as a lazy continuation, not code", () => {
    expect(normalizeMathDelimiters("para\n    \\(x\\)")).toBe("para\n    $x$");
  });
});

describe("normalizeMathDelimiters inline code spans", () => {
  it("keeps \\( inside a single backtick span", () => {
    const source = "use `\\(x\\)` for inline math";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("keeps \\( inside a double backtick span that contains a backtick", () => {
    const source = "use ``a ` b \\(x\\)`` here";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("does not let a single-backtick span close a double-backtick run", () => {
    const source = "``\\(x\\)` still code`` \\(y\\)";
    expect(normalizeMathDelimiters(source)).toBe("``\\(x\\)` still code`` $y$");
  });

  it("does not treat an unmatched backtick as a span", () => {
    expect(normalizeMathDelimiters("a ` b \\(x\\)")).toBe("a ` b $x$");
  });

  it("does not open a span on an escaped backtick", () => {
    expect(normalizeMathDelimiters("a \\` b \\(x\\)")).toBe("a \\` b $x$");
  });

  it("does not rewrite a formula that would straddle a code span", () => {
    const source = "\\(a `b` c\\)";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });
});

describe("normalizeMathDelimiters escape rules", () => {
  it("does not treat \\\\( as an opener", () => {
    const source = "real backslash \\\\(not math\\)";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("does not treat \\\\\\\\\\( as an opener", () => {
    const source = "\\\\\\\\\\(not math\\)";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("requires the closer's backslash to be unescaped", () => {
    // `\\)` is a real backslash plus `)`, so the formula has no closer here.
    const source = "\\(a\\\\)";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("keeps an existing \\$ escape intact", () => {
    const source = "price \\$5 and $x$";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("escapes a bare $ inside a rewritten inline formula", () => {
    // Otherwise the `$` would close the inline span early.
    expect(normalizeMathDelimiters("\\(a $ b\\)")).toBe("$a \\$ b$");
  });
});

describe("normalizeMathDelimiters degradation", () => {
  it("leaves an unclosed \\( verbatim", () => {
    const source = "before \\(unclosed and the rest of the paragraph";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("does not let an unclosed opener swallow the following paragraphs", () => {
    const source = "\\(oops\n\nnext paragraph \\(x\\)";
    expect(normalizeMathDelimiters(source)).toBe("\\(oops\n\nnext paragraph $x$");
  });

  it("leaves an empty formula verbatim", () => {
    expect(normalizeMathDelimiters("\\(\\)")).toBe("\\(\\)");
  });

  it("does not throw on lone backslashes and brackets", () => {
    expect(() => normalizeMathDelimiters("\\ \\[ \\] \\( \\) [ ] ( )")).not.toThrow();
  });

  it("returns strings without native delimiters unchanged", () => {
    const source = "# Title\n\n**bold** and `code` and $x$";
    expect(normalizeMathDelimiters(source)).toBe(source);
  });

  it("preserves every non-math byte of a mixed document", () => {
    const source = [
      "# Report",
      "",
      "Inline \\(a+b\\) and display:",
      "",
      "\\[",
      "\\int_0^1 f(x)\\,dx",
      "\\]",
      "",
      "```ts",
      "const f = (x) => x; // \\(not math\\)",
      "```",
      "",
      "    indented \\(not math\\)",
      "",
      "Done.",
    ].join("\n");
    const out = normalizeMathDelimiters(source);

    expect(out).toContain("Inline $a+b$ and display:");
    expect(out).toContain("$$\n\\int_0^1 f(x)\\,dx\n$$");
    expect(out).toContain("const f = (x) => x; // \\(not math\\)");
    expect(out).toContain("    indented \\(not math\\)");
    expect(out).toContain("Done.");
    expect(out.match(/\\\(/g)).toHaveLength(2);
  });
});
