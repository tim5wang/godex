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
