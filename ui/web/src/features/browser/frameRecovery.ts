/**
 * Recovery policy for a broken frame stream (P2 follow-up).
 *
 * The panel used to have exactly ONE failure message ("frame stream unavailable")
 * for two situations that need opposite reactions:
 *
 *   - the page was reclaimed after being idle → the page is GONE, opening it again
 *     fixes it;
 *   - the connection/token/endpoint failed → reopening would create a duplicate tab
 *     and still show nothing.
 *
 * The backend now answers both distinguishably (GET /browser/frames/status, plus
 * `code: "page_reclaimed"` on the WS refusal), so this module owns the DECISION and
 * the panel owns the rendering. Kept pure and separate so the rule — including the
 * retry budget that stops an automatic reopen from becoming a reconnect storm — is
 * testable without a DOM.
 */

/** What GET /browser/frames/status answers. Mirrors browserFrameStatus in Go. */
export type FramePageStatus = {
  session: string;
  page_id?: string;
  state: "live" | "reclaimed" | "unavailable";
  code?: string;
  pages: string[];
};

/**
 * How many AUTOMATIC reopens are allowed per failure episode.
 *
 * One: a single reclaim is worth repairing silently, but if the page is reclaimed
 * again immediately the panel must stop and ask. Zero would make the user do the
 * work the panel can do; more than one turns a real problem (a crash loop in the
 * page, an agent closing it every second) into a reopen storm.
 */
export const MAX_AUTO_REOPEN_ATTEMPTS = 1;

/** What the panel should do after probing the page behind a dead stream. */
export type RecoveryDecision =
  /** Reopen once, silently, then reconnect. */
  | { action: "auto-reopen"; reason: "reclaimed" }
  /** Stop automatic recovery and show the expired state with a reopen button. */
  | { action: "offer-reopen"; reason: "reclaimed" | "no-pages" }
  /** Nothing to reopen: treat it as a connection problem (or "no page yet"). */
  | { action: "none"; reason: "live" | "unknown" };

/**
 * recoveryDecision maps a status probe onto the panel's next move.
 *
 * `status` is null when the probe itself failed — a probe that cannot be reached
 * says nothing about the PAGE, so it must never trigger a reopen (that would turn a
 * network outage into a page the panel opened by itself).
 *
 * `hadPage` is whether the panel ever saw a frame for a page. Without it, the very
 * first connect — a session where the agent simply has not opened a page yet —
 * would be reported as "your page expired", which is both wrong and alarming.
 */
export function recoveryDecision(
  status: FramePageStatus | null,
  autoAttempts: number,
  hadPage: boolean,
): RecoveryDecision {
  if (!status) return { action: "none", reason: "unknown" };
  switch (status.state) {
    case "reclaimed":
      return autoAttempts < MAX_AUTO_REOPEN_ATTEMPTS
        ? { action: "auto-reopen", reason: "reclaimed" }
        : { action: "offer-reopen", reason: "reclaimed" };
    case "unavailable":
      // Every page of the session is gone. If there never was one, this is not a
      // reclaim at all — it is the ordinary "waiting for the agent" state.
      if (!hadPage) return { action: "none", reason: "unknown" };
      // Otherwise the page the user was watching is gone and the recovered page has
      // no ID to reuse, so the automatic path has nothing to act on: the user's
      // reopen (which opens the last known URL) is the only sensible recovery.
      return { action: "offer-reopen", reason: "no-pages" };
    default:
      // The page is alive, so the stream's failure is transport-side: reopening the
      // page would hide the real problem behind a second tab.
      return { action: "none", reason: "live" };
  }
}
