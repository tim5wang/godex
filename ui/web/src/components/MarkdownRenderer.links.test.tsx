import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { MarkdownRenderer } from "./MarkdownRenderer";

// Link routing contract for the conversation feed:
//   - with no handler, an <a> keeps the historical "open in a new window".
//   - with a handler, the anchor must NOT also carry target=_blank, otherwise a
//     single click would both switch the dock and open a browser tab. The click
//     decision itself lives in chatLinks.ts (classifyChatLink) and the handler,
//     which are unit-tested there; this file locks the rendering invariant.
function renderWithLinkHandler(onOpenLink?: (href: string) => boolean) {
  return renderToStaticMarkup(
    <MarkdownRenderer
      content="See [the docs](https://example.com/docs) and [app.ts](ui/web/src/App.tsx)."
      onOpenLink={onOpenLink}
    />,
  );
}

describe("MarkdownRenderer links", () => {
  it("keeps target=_blank when no handler is injected", () => {
    const html = renderWithLinkHandler();
    expect(html).toContain('href="https://example.com/docs"');
    expect(html).toContain('target="_blank"');
    expect(html).toContain('rel="noreferrer"');
  });

  it("drops target=_blank once a handler owns the click", () => {
    const html = renderWithLinkHandler(() => true);
    expect(html).toContain('href="https://example.com/docs"');
    expect(html).not.toContain('target="_blank"');
  });

  it("preserves relative hrefs needed for workspace file links", () => {
    const html = renderWithLinkHandler(() => true);
    expect(html).toContain('href="ui/web/src/App.tsx"');
  });
});
