import { APIError } from "../../lib/apiClient";
import type { DesktopVNCSession, DesktopVNCStatus } from "./apiDesktopVNC";

/**
 * Why this module is pure and separate from the panel.
 *
 * Every decision the remote-screen viewer makes about "what do we tell the user" is
 * here, as a total function from (probe result | error | RFB event) to a notice. The
 * panel only renders the notice. Two reasons:
 *
 *   - The failure modes worth naming are exactly the ones a user must ACT on (Screen
 *     Sharing off, no password on the node, allowlist refusal, no permission), and each
 *     must be told apart from a generic transport error. That mapping is the substance
 *     of this feature, so it is unit-tested in the node environment (no DOM, no WS).
 *   - A WebSocket that is refused BEFORE the upgrade gives the browser no body: the
 *     center answers 409 with `{error, hint, target}` but the socket only sees code
 *     1006. So the explanation has to come from the status probe, which means the
 *     panel must know how to combine "socket died" with "the probe still says ...".
 */

export type DesktopViewPhase = "idle" | "checking" | "connecting" | "live" | "ended" | "failed";

/**
 * A user-facing outcome. Each kind maps to exactly one message key, so a new kind
 * cannot ship without wording (see desktopViewMessages).
 */
export type DesktopViewNoticeKind =
  | "not-listening"
  | "no-credential"
  | "forward-denied"
  | "node-not-local"
  | "forbidden"
  | "session-expired"
  | "upgrade-failed"
  | "security-failed"
  | "socket-closed"
  | "probe-failed";

export interface DesktopViewNotice {
  kind: DesktopViewNoticeKind;
  /** Raw detail from the server/RFB when there is one. Shown as secondary text. */
  detail?: string;
  /** The RFB endpoint the notice is about, when the server named one. */
  target?: string;
  /** The TARGET machine's OS when the node reported one, so the not-listening
   *  instruction can name that platform's actual fix instead of assuming macOS. */
  os?: string;
}

/**
 * screenSharingNotice gates a connect attempt on the node's own probe.
 *
 * `listening === false` blocks: opening a ticket for a port that is closed would burn a
 * session row in the audit trail and answer the user with an unexplained socket death,
 * while the actionable fact ("Screen Sharing is off on that machine") is already known.
 *
 * A false `configured` is deliberately NOT a block: a server using RFB security type
 * "None" (what this project's own fake_rfb does) accepts a viewer with no password at
 * all, so refusing here would break a working setup. It becomes a WARNING, and if the
 * server actually demands credentials the `credentialsrequired` event names it exactly.
 */
export function screenSharingNotice(status: DesktopVNCStatus): DesktopViewNotice | null {
  if (status.listening) {
    return null;
  }
  return { kind: "not-listening", target: status.target, detail: status.hint, os: status.os };
}

/** True when the panel should surface the node's "no password" state as a warning. */
export function missesCredential(status: DesktopVNCStatus): boolean {
  return status.listening && !status.configured;
}

/**
 * noticeForSessionError explains a failure to MINT the ticket (the signaling half).
 *
 * These DO carry a body, so the server's own words are available: 403 is the NodeAccess
 * decision, 410 a ticket that is gone, and anything else is reported with its message.
 */
export function noticeForSessionError(err: unknown): DesktopViewNotice {
  if (err instanceof APIError) {
    if (err.status === 403) {
      return { kind: "forbidden", detail: err.message };
    }
    if (err.status === 410) {
      return { kind: "session-expired", detail: err.message };
    }
    return { kind: "upgrade-failed", detail: `${err.status}: ${err.message}` };
  }
  return { kind: "probe-failed", detail: errorText(err) };
}

/**
 * noticeForProbeError explains a failed status probe.
 *
 * Kept apart from a failed session: an unreachable probe means "the node did not answer",
 * which is a different next step from "the node answered that its screen is not shared".
 */
export function noticeForProbeError(err: unknown): DesktopViewNotice {
  if (err instanceof APIError && err.status === 403) {
    return { kind: "forbidden", detail: err.message };
  }
  return { kind: "probe-failed", detail: errorText(err) };
}

/**
 * noticeForSocketFailure explains a media socket that opened and then failed.
 *
 * The socket itself says nothing useful (a pre-upgrade refusal surfaces as code 1006),
 * so the answer has to be reconstructed. Two inputs, in this order:
 *
 *   - probe says not listening → the server went away; that is the real cause.
 *   - the ticket says the node is on NO hop this instance can dial
 *     (`reachable_through: "none"`) → the view cannot be opened from here at all. That
 *     is a topology fact, not a configuration error, and it is the defect this parameter
 *     fixes: it used to fall through to the allowlist message and send the operator to
 *     edit a correct `control.forward_allow` on a machine that was never involved.
 *   - otherwise → the center could not open a stream to a node it CAN reach, which in
 *     this deployment is the node's `control.forward_allow` default-deny refusal.
 *
 * `session` is optional so a caller that never minted a ticket (the probe itself
 * failed) still gets a notice. Only the EXPLICIT "none" triggers the topology branch:
 * an absent field means an older server that cannot answer the question, and guessing
 * from silence is the same mistake in the other direction.
 */
export function noticeForSocketFailure(
  probe: DesktopVNCStatus | null,
  detail?: string,
  session?: Pick<DesktopVNCSession, "reachable_through"> | null,
): DesktopViewNotice {
  if (probe && !probe.listening) {
    return { kind: "not-listening", target: probe.target, detail: probe.hint, os: probe.os };
  }
  if (session?.reachable_through === "none") {
    return { kind: "node-not-local", target: probe?.target, detail };
  }
  if (probe && probe.listening) {
    return { kind: "forward-denied", target: probe.target, detail };
  }
  return { kind: "upgrade-failed", detail };
}

/**
 * noticeForRFBEvent maps the noVNC events this viewer subscribes to onto notices.
 *
 * `credentialsrequired` is the important one and must NOT lead to a password box: the
 * password is the NODE's (GODEX_DESKTOP_VNC_PASSWORD), so the only correct answer is
 * "that machine has no password configured" — an instruction, not an input.
 */
export function noticeForRFBEvent(name: string, detail?: string): DesktopViewNotice | null {
  switch (name) {
    case "credentialsrequired":
      return { kind: "no-credential", detail };
    case "securityfailure":
      return { kind: "security-failed", detail };
    // noVNC's own event names: "disconnect" (not "disconnected") and
    // "credentialsrequired"/"securityfailure" from the handshake state machine.
    case "disconnect":
      return { kind: "socket-closed", detail };
    default:
      return null;
  }
}

/**
 * notListeningActionKey picks the ONE instruction that matches the target machine's OS.
 *
 * The fix differs per platform, and that is the whole point: macOS ships a VNC server
 * (the only step is switching Screen Sharing on), while a Linux or Windows desktop
 * usually has none installed, so "open System Settings → Sharing" names a pane that
 * does not exist there. A single macOS sentence was shipped for every target and sent a
 * Linux operator looking for a setting that could not be found.
 *
 * The node reports its own `os`; an unknown value falls back to the key that names
 * every platform, because guessing one is how the original defect happened.
 */
export function notListeningActionKey(goos?: string): string {
  switch ((goos ?? "").trim().toLowerCase()) {
    case "darwin":
      return "desktopView.notListeningActionMacos";
    case "linux":
      return "desktopView.notListeningActionLinux";
    case "windows":
      return "desktopView.notListeningActionWindows";
    default:
      return "desktopView.notListeningActionUnknown";
  }
}

/** Whether the notice should offer the Screen Sharing settings path as the fix. */
export function offersScreenSharingSettings(notice: DesktopViewNotice | null): boolean {
  return notice?.kind === "not-listening";
}

function errorText(err: unknown): string {
  if (err instanceof Error) {
    return err.message;
  }
  return String(err);
}
