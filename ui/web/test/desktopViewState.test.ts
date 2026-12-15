import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { APIError } from "../src/lib/apiClient";
import {
  noticeForProbeError,
  noticeForRFBEvent,
  noticeForSessionError,
  noticeForSocketFailure,
  offersScreenSharingSettings,
  screenSharingNotice,
} from "../src/features/desktop/desktopViewState";

// Unit tests for the remote-screen viewer's decision layer.
//
// These matter because the failure modes worth naming are the ones a user must ACT on,
// and each has a different next step:
//
//   Screen Sharing off  → turn it on in macOS System Settings
//   no password on node → set GODEX_DESKTOP_VNC_PASSWORD (never a password box)
//   forward_allow block → add the target to control.forward_allow
//   403                 → ask an operator for node access
//
// A WebSocket refused BEFORE its upgrade gives the browser no body (code 1006), so
// these mappings are the only place the real cause can be recovered from.

const STATUS_LISTENING = { target: "127.0.0.1:5900", listening: true, configured: true };
const STATUS_OFF = { target: "127.0.0.1:5900", listening: false, configured: false, hint: "enable Screen Sharing" };

describe("screenSharingNotice", () => {
  it("blocks a session when the node says its RFB server is not listening", () => {
    const notice = screenSharingNotice(STATUS_OFF);
    expect(notice?.kind).toBe("not-listening");
    expect(notice?.target).toBe("127.0.0.1:5900");
    // The node's own hint is carried through as secondary detail.
    expect(notice?.detail).toBe("enable Screen Sharing");
  });

  it("lets the attempt proceed when the server is listening", () => {
    expect(screenSharingNotice(STATUS_LISTENING)).toBeNull();
  });

  it("offers the macOS settings path exactly for the not-listening notice", () => {
    // This is what makes the notice ACTIONABLE rather than a stack trace: the same
    // rule decides whether the "System Settings → … → Screen Sharing" line is shown.
    expect(offersScreenSharingSettings(screenSharingNotice(STATUS_OFF))).toBe(true);
    expect(offersScreenSharingSettings({ kind: "forward-denied" })).toBe(false);
    expect(offersScreenSharingSettings(null)).toBe(false);
  });
});

describe("desktop connection preflight", () => {
  it("blocks a denied target before starting a helper or requesting a ticket", () => {
    expect(screenSharingNotice({ ...STATUS_OFF, forward_allowed: false })?.kind).toBe("forward-denied");
    expect(screenSharingNotice({ ...STATUS_LISTENING, forward_allowed: false })?.kind).toBe("forward-denied");
  });

  it("supports unauthenticated RFB and older nodes without policy status", () => {
    expect(screenSharingNotice({ ...STATUS_LISTENING, configured: false })).toBeNull();
  });

  it("offers X11 setup without a contradictory manual installation hint", () => {
    expect(screenSharingNotice({ ...STATUS_OFF, setup: "install" })?.detail).toBeUndefined();
  });
});

describe("noticeForSessionError", () => {
  it("names a NodeAccess refusal as forbidden (403), not as a transport failure", () => {
    const notice = noticeForSessionError(new APIError(403, "forbidden"));
    expect(notice.kind).toBe("forbidden");
  });

  it("treats a gone ticket as expired (410)", () => {
    expect(noticeForSessionError(new APIError(410, "session expired or already used")).kind).toBe(
      "session-expired",
    );
  });

  it("keeps the status in the detail for any other status", () => {
    const notice = noticeForSessionError(new APIError(500, "boom"));
    expect(notice.kind).toBe("upgrade-failed");
    expect(notice.detail).toContain("500");
  });

  it("reports a non-API failure as a probe failure rather than inventing a cause", () => {
    expect(noticeForSessionError(new Error("network down")).kind).toBe("probe-failed");
  });
});

describe("noticeForProbeError", () => {
  it("separates an authorization refusal from an unreachable node", () => {
    expect(noticeForProbeError(new APIError(403, "forbidden")).kind).toBe("forbidden");
    expect(noticeForProbeError(new APIError(502, "bad gateway")).kind).toBe("probe-failed");
  });
});

describe("noticeForSocketFailure", () => {
  // The socket itself says nothing useful — a refusal before the upgrade surfaces as
  // code 1006 with no body — so the panel re-probes and this decides what to say.
  it("blames the server being off when the re-probe says it stopped listening", () => {
    const notice = noticeForSocketFailure(STATUS_OFF, "close 1006");
    expect(notice.kind).toBe("not-listening");
  });

  it("names the allowlist only when the target confirms a refusal", () => {
    const notice = noticeForSocketFailure({ ...STATUS_LISTENING, forward_allowed: false }, "close 1006");
    expect(notice.kind).toBe("forward-denied");
    expect(notice.target).toBe("127.0.0.1:5900");
  });

  // The reported defect: a node that lives on neither this instance nor its center has
  // no dialable hop at all, and that used to fall through to the allowlist wording —
  // sending the operator to edit a control.forward_allow that was already correct.
  it("blames the topology when the ticket says no hop can reach the node", () => {
    const notice = noticeForSocketFailure(STATUS_LISTENING, "close 1006", { reachable_through: "none" });
    expect(notice.kind).toBe("node-not-local");
    expect(notice.kind).not.toBe("forward-denied");
  });

  it("does not guess that a failed connection was denied", () => {
    for (const hop of ["center", "hub", "local", undefined] as const) {
      for (const forward_allowed of [true, undefined]) {
        const notice = noticeForSocketFailure({ ...STATUS_LISTENING, forward_allowed }, "close 1006", { reachable_through: hop });
        expect(notice.kind).toBe("upgrade-failed");
      }
    }
  });

  it("still prefers the server being off over any topology claim", () => {
    // A node whose RFB server stopped listening is the more specific answer even when
    // the ticket also says there is no hop: guessing topology over evidence is the bug.
    const notice = noticeForSocketFailure(STATUS_OFF, "close 1006", { reachable_through: "none" });
    expect(notice.kind).toBe("not-listening");
  });

  it("falls back to a generic upgrade failure when the re-probe also failed", () => {
    expect(noticeForSocketFailure(null, "close 1006").kind).toBe("upgrade-failed");
  });
});

describe("noticeForRFBEvent", () => {
  it("turns credentialsrequired into an instruction, never a password box", () => {
    // The password belongs to the NODE (GODEX_DESKTOP_VNC_PASSWORD). The only correct
    // UI answer is "that machine has no password configured" — there is no input here
    // by design (hard boundary for this card).
    expect(noticeForRFBEvent("credentialsrequired")?.kind).toBe("no-credential");
  });

  it("maps the two other handshake failures it subscribes to", () => {
    expect(noticeForRFBEvent("securityfailure", "auth failed")?.kind).toBe("security-failed");
    // noVNC dispatches "disconnect", not "disconnected".
    expect(noticeForRFBEvent("disconnect")?.kind).toBe("socket-closed");
  });

  it("returns null for events it has no wording for, so nothing is invented", () => {
    expect(noticeForRFBEvent("desktopname")).toBeNull();
  });
});

describe("viewer defaults and module boundaries", () => {
  // The runtime switch is `viewOnly` in noVNC, but its guarantee lives in a library the
  // next version could change. These read the panel source because the property under
  // test is "how is the viewer constructed", which the type system does not model.
  //
  // Comments are stripped first: the panel's own doc comments NAME the noVNC methods it
  // must not call (to explain why), and a raw substring check would fail on the prose
  // that documents the rule.
  const panelSource = readFileSync(resolve(__dirname, "../src/features/desktop/DesktopPanel.tsx"), "utf8");
  const panel = panelSource.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "");

  it("sets viewOnly on the RFB instance", () => {
    expect(panel).toMatch(/rfb\.viewOnly\s*=\s*true/);
  });

  it("lets noVNC handle native input without synthesizing events or syncing the clipboard", () => {
    for (const method of ["sendKey", "sendCtrlAltDel", "sendCredentials", "clipboardPasteFrom"]) {
      expect(panel).not.toContain(method);
    }
  });

  it("has no password input at all", () => {
    // Hard boundary for this card: the credential comes from the node's environment.
    expect(panel).not.toMatch(/<Input[^>]*[Pp]assword/);
    expect(panel).not.toContain("sendCredentials");
  });

  it("loads noVNC through a dynamic import, never a value import", () => {
    // A value import would fold ~180 KB of viewer into the chat chunk, which is
    // imported eagerly by ChatPageView. A TYPE-only import is fine and expected: it is
    // erased at build time and is what keeps `viewOnly` type-checked.
    expect(panel).toMatch(/await import\("@novnc\/novnc"\)/);
    const valueImport = /^\s*import\s+(?!type\b)[^;]*?from\s+["']@novnc\/novnc["']/m;
    expect(panel).not.toMatch(valueImport);
    expect(panelSource).toMatch(/^\s*import\s+type\s+RFBType\s+from\s+["']@novnc\/novnc["']/m);
  });

  it("does not reach into features/browser", () => {
    expect(panel).not.toContain("features/browser");
    expect(panel).not.toContain("browserViewStore");
    expect(panel).not.toContain("BrowserPanel");
  });
});
