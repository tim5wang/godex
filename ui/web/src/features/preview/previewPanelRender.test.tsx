import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { PreviewPanel } from "./PreviewPanel";

// i18n keys are verified for parity by messagesParity.test.ts; here we only need
// the resolved string instead of a raw key, the same pattern SideQuestionFeedCard
// uses.
// Resolve the preview namespace the way the real message tree does, so an
// assertion on the English sentence also catches a renamed or unregistered key
// (a raw "preview.loading" in the output would fail the test).
const PREVIEW_MESSAGES: Record<string, string> = {
  "preview.openInNewWindow": "Open in new window",
  "preview.loading": "Loading preview…",
  "preview.embedFailedTitle": "This page did not finish loading",
  "preview.externalHint": "External sites may refuse to be embedded.",
};

vi.mock("../../i18n", () => ({
  useI18n: () => ({ t: (key: string, _vars?: unknown, fallback?: string) => PREVIEW_MESSAGES[key] ?? fallback ?? key }),
}));

describe("PreviewPanel dock compatibility", () => {
  it("starts at the static workspace root when no address is supplied", () => {
    const html = renderToStaticMarkup(<PreviewPanel workspaceDir="/w" />);
    expect(html).toContain('value="/"');
    // Unchanged default: the static workspace preview of the session root.
    expect(html).toContain("/api/preview/static/");
    expect(html).toContain("root=%2Fw");
  });

  it("renders a supplied address in the bar and embeds it", () => {
    const html = renderToStaticMarkup(<PreviewPanel workspaceDir="/w" address="https://example.com/x" addressRequestId={1} />);
    expect(html).toContain('value="https://example.com/x"');
    expect(html).toContain('src="https://example.com/x"');
  });

  it("keeps the address bar usable for manual input", () => {
    const html = renderToStaticMarkup(<PreviewPanel workspaceDir="/w" address="https://example.com/x" addressRequestId={1} />);
    expect(html).toContain('aria-label="Preview address"');
    expect(html).toContain("Open preview in new window");
  });

  it("shows a loading state instead of a bare white frame", () => {
    const html = renderToStaticMarkup(<PreviewPanel workspaceDir="/w" address="https://example.com/x" addressRequestId={1} />);
    // A spinner + label while the frame is silent; the failure alert replaces it
    // once the timeout fires (see PREVIEW_LOAD_TIMEOUT_MS).
    expect(html).toContain("ant-spin");
    expect(html).toContain("Loading preview…");
    expect(html).not.toContain("preview.loading");
  });

  it("offers an escape hatch for an external URL, which a site can refuse to embed", () => {
    const html = renderToStaticMarkup(<PreviewPanel workspaceDir="/w" address="https://example.com/x" addressRequestId={1} />);
    expect(html).toContain("External sites may refuse to be embedded.");
    expect(html).toContain("Open in new window");
  });
});
