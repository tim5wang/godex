import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { MarkdownRenderer } from "./MarkdownRenderer";

// End-to-end locks for the LaTeX native delimiters: the unit contract lives in
// mathDelimiters.test.ts, this file proves remark-math + rehype-katex actually
// produce math (not literal text) once the source has been normalised, and that
// code blocks still render their `\(` verbatim.
function render(content: string): string {
  return renderToStaticMarkup(<MarkdownRenderer content={content} />);
}

describe("MarkdownRenderer LaTeX native delimiters", () => {
  it("renders \\(...\\) as inline KaTeX", () => {
    const html = render("Einstein wrote \\(E=mc^2\\) in 1905.");
    expect(html).toContain('class="katex"');
    expect(html).not.toContain("katex-display");
    expect(html).toContain("<math");
    // The delimiter itself must be gone, not rendered as text.
    expect(html).not.toContain("\\(");
  });

  it("renders \\(...\\) with a LaTeX body", () => {
    const html = render("Fraction \\(\\frac{a}{b}\\) here.");
    expect(html).toContain('class="katex"');
    expect(html).toContain("<mfrac");
  });

  it("renders \\[...\\] as display KaTeX", () => {
    const html = render("Before\n\n\\[\\sum_{i=1}^{n} i\\]\n\nAfter");
    expect(html).toContain("katex-display");
    expect(html).toContain('class="katex"');
    expect(html).not.toContain("\\[");
  });

  it("renders a multi-line \\[...\\] body as display KaTeX", () => {
    const html = render("\\[\n\\frac{a}{b}\n\\]");
    expect(html).toContain("katex-display");
    expect(html).toContain("<mfrac");
  });

  it("keeps $...$ working next to the new delimiters", () => {
    const html = render("inline $x^2$ and native \\(y^2\\)");
    expect(html.match(/class="katex"/g) ?? []).toHaveLength(2);
  });

  it("keeps $$...$$ working next to the new delimiters", () => {
    const html = render("$$\nx^2\n$$\n\n\\[y^2\\]");
    expect(html.match(/katex-display/g) ?? []).toHaveLength(2);
  });
});

describe("MarkdownRenderer leaves code untouched", () => {
  it("keeps \\( and \\[ verbatim inside a fenced block", () => {
    const html = render("```\nwrite \\(x\\) or \\[y\\]\n```");
    expect(html).toContain("\\(x\\)");
    expect(html).toContain("\\[y\\]");
    expect(html).not.toContain('class="katex"');
  });

  it("keeps them verbatim inside an inline code span", () => {
    const html = render("Use `\\(x\\)` for inline math.");
    expect(html).toContain("<code>\\(x\\)</code>");
    expect(html).not.toContain('class="katex"');
  });

  it("keeps them verbatim inside an indented code block", () => {
    const html = render("Example:\n\n    \\(x\\) and \\[y\\]");
    expect(html).toContain("\\(x\\)");
    expect(html).toContain("\\[y\\]");
    expect(html).not.toContain('class="katex"');
  });

  it("still renders math outside a fence that contains code", () => {
    const html = render("\\(a\\)\n\n```\n\\(b\\)\n```");
    expect(html).toContain('class="katex"');
    expect(html).toContain("\\(b\\)");
  });
});

describe("MarkdownRenderer degrades safely", () => {
  it("renders an unclosed \\( as plain text without swallowing the paragraph", () => {
    const html = render("start \\(unclosed and the rest of the paragraph");
    expect(html).not.toContain('class="katex"');
    expect(html).toContain("the rest of the paragraph");
  });
});
