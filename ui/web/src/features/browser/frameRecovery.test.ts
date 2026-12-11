import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { MAX_AUTO_REOPEN_ATTEMPTS, recoveryDecision } from "./frameRecovery";

// 缺陷 B: the panel used to show ONE message ("frame stream unavailable") for two
// failures that need opposite reactions. These pin the decision, and a static check
// pins that the two states really do render differently.

const live = { session: "s", page_id: "page-2", state: "live" as const, pages: ["page-2"] };
const reclaimed = {
  session: "s",
  page_id: "page-1",
  state: "reclaimed" as const,
  code: "page_reclaimed",
  pages: ["page-2"],
};
const unavailable = { session: "s", state: "unavailable" as const, pages: [] };

describe("recoveryDecision", () => {
  it("reopens a reclaimed page once, silently", () => {
    expect(recoveryDecision(reclaimed, 0, true)).toEqual({ action: "auto-reopen", reason: "reclaimed" });
  });

  it("stops after the single allowed automatic attempt", () => {
    // The whole point of the budget: a page that is reclaimed again and again must
    // not turn into a reopen storm.
    expect(MAX_AUTO_REOPEN_ATTEMPTS).toBe(1);
    expect(recoveryDecision(reclaimed, 1, true)).toEqual({ action: "offer-reopen", reason: "reclaimed" });
    expect(recoveryDecision(reclaimed, 5, true)).toEqual({ action: "offer-reopen", reason: "reclaimed" });
  });

  it("offers a reopen when the session has no pages left but one was being watched", () => {
    // There is no page ID left to reuse, so the automatic path has nothing to act on;
    // opening the last URL is a decision only the user can authorize.
    expect(recoveryDecision(unavailable, 0, true)).toEqual({ action: "offer-reopen", reason: "no-pages" });
  });

  it("does not report 'expired' before a page was ever seen", () => {
    // The ordinary startup state: the agent has not opened a page yet. Calling that
    // "your page expired" would be both wrong and alarming.
    expect(recoveryDecision(unavailable, 0, false)).toEqual({ action: "none", reason: "unknown" });
  });

  it("never reopens a LIVE page: that failure is transport-side", () => {
    // Reopening would hide the real problem behind a duplicate tab and still show
    // nothing.
    expect(recoveryDecision(live, 0, true)).toEqual({ action: "none", reason: "live" });
  });

  it("never reopens when the probe itself failed", () => {
    // A probe that cannot be reached says nothing about the page; a network outage
    // must not become a page the panel opened by itself.
    expect(recoveryDecision(null, 0, true)).toEqual({ action: "none", reason: "unknown" });
  });
});

// ---- static rendering checks (no jsdom in this repo) -----------------------

function panelSource(): string {
  return readFileSync(new URL("./BrowserPanel.tsx", import.meta.url), "utf8");
}

describe("panel failure states", () => {
  it("renders the two failures with different messages", () => {
    const source = panelSource();
    // Distinct i18n keys, never one shared "unavailable" for both.
    expect(source).toContain('t("browser.pageExpired"');
    expect(source).toContain('t("browser.streamConnectionFailed"');
  });

  it("offers a reopen entry point only for the expired state", () => {
    const source = panelSource();
    expect(source).toContain('data-testid="browser-reopen-page"');
    // The button is gated on the expired failure, not on any failure.
    expect(source).toMatch(/streamFailure === "expired" \? \(/);
  });

  it("caps automatic reopens through the shared budget", () => {
    const source = panelSource();
    expect(source).toContain("recoveryDecision(status, autoReopenAttemptsRef.current, hadFrameRef.current)");
    // The budget is restored only by real frames arriving, never by a failure path.
    expect(source).toMatch(/autoReopenAttemptsRef\.current = 0/);
  });

  it("sends input through the pump instead of a per-event fire-and-forget request", () => {
    const source = panelSource();
    // The old shape (per-event `void request("/browser/input"...)`) is what stacked
    // dozens of scroll replays; input must go through the coalescing pump now.
    expect(source).toContain("inputPump.enqueue(actions)");
    expect(source).not.toMatch(/void request\("\/browser\/input"/);
  });
});

// ---- defects found in real use: a new page needed a refresh, header was cut ---

describe("panel follows pages opened after it subscribed", () => {
  it("names the page in the stream URL", () => {
    const source = panelSource();
    // Without `page`, the server picks "most recently used" at SUBSCRIBE time, so a
    // page opened a moment later never reaches this socket.
    expect(source).toContain('params.set("page", streamPageRef.current)');
  });

  it("reconnects when the agent switches to a different page", () => {
    const source = panelSource();
    expect(source).toContain("if (!viewPageID || streamPageRef.current === viewPageID) return;");
    expect(source).toContain("reconnectRef.current();");
  });

  it("does not reconnect for the page it is already streaming", () => {
    const source = panelSource();
    // A guard, not a count: an unchanged id returns early, which is what keeps a
    // chatty view stream from becoming a reconnect storm.
    expect(source).toMatch(/streamPageRef\.current === viewPageID\) return/);
  });
});

describe("the picture is sized by the frame area, not the panel root", () => {
  it("measures the frame viewport element", () => {
    const source = panelSource();
    // Measuring the root counted the toolbar, banner and action log as picture
    // space, making the picture taller than its container.
    expect(source).toContain("const surface = frameViewportRef.current;");
  });

  it("does not clip the top of an oversized picture", () => {
    const source = panelSource();
    // A centred child taller than an `overflow: auto` box hides its own top edge,
    // which is the "header is covered" symptom. The box is not a scroller.
    expect(source).toContain('ref={frameViewportRef}');
    expect(source).toMatch(/overflow: "hidden", background: "#111"/);
  });

  it("keeps the takeover banner to one line", () => {
    const source = panelSource();
    // The IME caveat moved into a tooltip: worth reading once, not on every frame.
    // Asserted structurally (title= is the tooltip prop, and the banner element
    // follows it) rather than with a regex over the message text, which contains
    // its own parentheses.
    const bannerStart = source.indexOf('data-testid="browser-takeover-banner"');
    expect(bannerStart).toBeGreaterThan(-1);
    const before = source.slice(Math.max(0, bannerStart - 600), bannerStart);
    expect(before).toContain("title={t(");
    expect(before).toContain("browser.takeoverNoIme");
    // And the banner body itself no longer repeats the IME sentence inline.
    const bannerBody = source.slice(bannerStart, bannerStart + 300);
    expect(bannerBody).not.toContain("browser.takeoverNoIme");
  });
});

describe("the action log costs no height when there is nothing to show", () => {
  it("renders nothing instead of an empty-state row", () => {
    const log = readFileSync(new URL("./BrowserActionLog.tsx", import.meta.url), "utf8");
    // "No browser steps yet." used to sit above the picture permanently, spending a
    // line of the page on a non-event.
    expect(log).not.toContain("No browser steps yet.");
    expect(log).toContain("return null;");
  });
});
