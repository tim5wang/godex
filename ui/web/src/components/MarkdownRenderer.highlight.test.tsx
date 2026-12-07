import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { MarkdownRenderer } from "./MarkdownRenderer";
import { containsOnlySpans, highlightCode, isHighlightLanguage } from "./codeHighlight";

function render(content: string): string {
  return renderToStaticMarkup(<MarkdownRenderer content={content} />);
}

/** The <code> element a fenced block rendered to, or null. */
function fencedCodeHtml(html: string): string | null {
  const match = html.match(/<code[^>]*>[\s\S]*?<\/code>/);
  return match ? match[0] : null;
}

describe("MarkdownRenderer syntax highlighting", () => {
  it("highlights an explicitly tagged fenced block", () => {
    const html = render("```go\nfunc main() { println(\"hi\") }\n```");
    expect(html).toContain('class="language-go hljs"');
    expect(html).toContain('<span class="hljs-keyword">func</span>');
    expect(html).toContain('<span class="hljs-string">&quot;hi&quot;</span>');
  });

  it("highlights aliases such as js / sh / yml / html", () => {
    expect(render("```js\nconst a = 1;\n```")).toContain('class="hljs-keyword">const</span>');
    expect(render("```sh\necho hi\n```")).toContain("hljs-");
    expect(render("```html\n<b>x</b>\n```")).toContain('class="hljs-tag"');
  });

  it("leaves a fenced block without a language as plain text", () => {
    const html = render("```\nconst a = 1;\n```");
    const code = fencedCodeHtml(html);
    expect(code).not.toBeNull();
    expect(code).not.toContain("hljs-");
    expect(code).not.toContain("dangerously");
    expect(code).toContain("const a = 1;");
  });

  it("leaves inline code as plain text (no language- class)", () => {
    const html = render("Use `const a = 1` inline.");
    expect(html).toContain("<code>const a = 1</code>");
    expect(html).not.toContain("hljs-");
  });

  it("falls back to plain text for an unknown language without throwing", () => {
    const html = render("```notalanguage\nsome code\n```");
    const code = fencedCodeHtml(html);
    expect(code).not.toBeNull();
    expect(code).not.toContain("hljs-");
    expect(code).toContain("some code");
  });

  // Documents the deliberate budget trim (see codeHighlight.ts): the rust and
  // java grammars are not registered, so those fences take the plain-text path.
  // If the 25 KB gzip budget is raised, register them and flip this test.
  it("renders the trimmed rust / java fences as plain text", () => {
    expect(isHighlightLanguage("rust")).toBe(false);
    expect(isHighlightLanguage("java")).toBe(false);
    const html = render("```rust\nfn main() {}\n```");
    expect(fencedCodeHtml(html)).not.toContain("hljs-");
    expect(html).toContain("fn main()");
  });

  it("keeps rendering mermaid / plantuml as diagrams, not highlighted code", () => {
    for (const fence of ["mermaid", "plantuml", "uml"]) {
      const html = render("```" + fence + "\ngraph TD; A-->B;\n```");
      expect(html).toContain("diagram-block");
      expect(html).not.toContain("hljs-");
      expect(html).not.toContain(`class="language-${fence} hljs"`);
    }
  });

  it("does not let code content inject markup through the highlight sink", () => {
    const html = render("```html\n<script>alert(1)</script>\n```");
    // No live tag and no live attribute: highlight.js tokenises the escaped
    // text, so `<script>` becomes `&lt;` + <span>script</span> + `&gt;`.
    expect(html).not.toContain("<script");
    expect(html).not.toContain("&lt;script&gt;");
    expect(html).toContain("&lt;");
    expect(html).toContain("&gt;");
    expect(html).not.toContain("onerror=");
  });

  it("keeps highlighting a fenced block whose code contains raw HTML", () => {
    const html = render('```go\ns := "<img src=x onerror=alert(1)>"\n```');
    expect(html).not.toContain("<img");
    expect(html).toContain("&lt;img");
    expect(html).toContain("hljs-string");
  });

  it("keeps the surrounding <pre> wrapper", () => {
    const html = render("```go\nvar x = 1\n```");
    expect(html).toContain("<pre>");
    expect(html).toContain("</pre>");
  });
});

describe("highlightCode", () => {
  it("resolves highlight.js aliases", () => {
    expect(isHighlightLanguage("go")).toBe(true);
    expect(isHighlightLanguage("ts")).toBe(true);
    expect(isHighlightLanguage("c++")).toBe(true);
    expect(isHighlightLanguage("html")).toBe(true);
    expect(isHighlightLanguage("nope")).toBe(false);
  });

  it("returns null for an unregistered language", () => {
    expect(highlightCode("SELECT 1", "notalanguage")).toBeNull();
  });

  it("returns null for empty input", () => {
    expect(highlightCode("", "go")).toBeNull();
  });

  it("emits only hljs span wrappers around escaped text", () => {
    const source = 'func main() { s := "<img src=x onerror=alert(1)>" }';
    const html = highlightCode(source, "go");
    expect(html).not.toBeNull();
    expect(html).not.toContain("<img");
    expect(containsOnlySpans(html as string, source)).toBe(true);
  });

  it("rejects markup that is not a pure hljs span wrapper", () => {
    expect(containsOnlySpans('<span class="hljs-keyword">a</span>', "a")).toBe(true);
    // A non-hljs tag, an attribute-smuggling tag, or a lost escape all fail.
    expect(containsOnlySpans('<img src=x onerror=alert(1)>', "")).toBe(false);
    expect(containsOnlySpans('<span onclick="x">a</span>', "a")).toBe(false);
    expect(containsOnlySpans("a<b", "a<b")).toBe(false);
  });

  it("caches results per language and source", () => {
    const first = highlightCode("package main", "go");
    const second = highlightCode("package main", "go");
    expect(first).toBe(second);
    // Different language, same text: must not reuse the other language's markup.
    expect(highlightCode("package main", "python")).not.toBe(highlightCode("package main", "go"));
  });
});
