import { describe, expect, it } from "vitest";
import { translate } from "../src/i18n";
import { notListeningActionKey, screenSharingNotice, noticeForSocketFailure } from "../src/features/desktop/desktopViewState";
import { noticeText } from "../src/features/desktop/DesktopPanel";

// The defect: ONE macOS sentence ("System Settings → General → Sharing → Screen
// Sharing") was shown for every target. On a KDE/X11 node with no VNC server installed
// at all, that text names a settings pane which does not exist on that machine, so the
// operator is sent looking for something unfindable.
//
// These tests assert the two halves that must BOTH hold:
//   1. the decision layer picks the key for the target's OS, and
//   2. the renderer actually asks for THAT key (the class of bug from the last round:
//      a key defined in the message tree but never reached by the component).

const STATUS = (over: Partial<{ target: string; listening: boolean; configured: boolean; os?: string; hint?: string }>) => ({
  target: "127.0.0.1:5900",
  listening: false,
  configured: false,
  ...over,
});

describe("notListeningActionKey", () => {
  it("maps each platform to its own instruction", () => {
    expect(notListeningActionKey("darwin")).toBe("desktopView.notListeningActionMacos");
    expect(notListeningActionKey("linux")).toBe("desktopView.notListeningActionLinux");
    expect(notListeningActionKey("windows")).toBe("desktopView.notListeningActionWindows");
  });

  it("refuses to guess: an unknown or absent OS names every platform", () => {
    // Guessing is exactly how the original bug shipped, so nothing is assumed.
    expect(notListeningActionKey(undefined)).toBe("desktopView.notListeningActionUnknown");
    expect(notListeningActionKey("")).toBe("desktopView.notListeningActionUnknown");
    expect(notListeningActionKey("plan9")).toBe("desktopView.notListeningActionUnknown");
  });

  it("normalizes case and whitespace from the wire", () => {
    expect(notListeningActionKey(" Linux ")).toBe("desktopView.notListeningActionLinux");
    expect(notListeningActionKey("DARWIN")).toBe("desktopView.notListeningActionMacos");
  });
});

describe("the notice carries the target OS through to the renderer", () => {
  it("keeps the node-reported os on the not-listening notice", () => {
    expect(screenSharingNotice(STATUS({ os: "linux" }))?.os).toBe("linux");
    // The socket-failure path re-probes and must not lose it either.
    expect(noticeForSocketFailure(STATUS({ os: "linux" }), "close 1006").os).toBe("linux");
  });

  it("renders the Linux instruction for a Linux target, and never the macOS pane", () => {
    const notice = screenSharingNotice(STATUS({ os: "linux" }))!;
    // Real translator, both locales: a key that only exists in one language would
    // resolve to "" here instead of silently shipping an untranslated string.
    for (const locale of ["en", "zh"] as const) {
      const text = noticeText(notice, (key, vars, fallback) => translate(locale, key, vars, fallback));
      expect(text.message, locale).not.toBe("");
      expect(text.action, locale).toBeTruthy();
      expect(text.action, locale).toMatch(/x11vnc|krfb/);
      expect(text.action, locale).not.toContain("System Settings");
      expect(text.action, locale).not.toContain("系统设置");
    }
  });

  it("renders the macOS settings path for a macOS target", () => {
    const notice = screenSharingNotice(STATUS({ os: "darwin" }))!;
    const text = noticeText(notice, (key) => translate("en", key));
    expect(text.action).toContain("System Settings");
    expect(text.action).toContain("Screen Sharing");
    expect(text.action).not.toContain("x11vnc");
  });

  it("renders the Windows instruction for a Windows target", () => {
    const notice = screenSharingNotice(STATUS({ os: "windows" }))!;
    const text = noticeText(notice, (key) => translate("en", key));
    expect(text.action).toMatch(/TightVNC/);
    expect(text.action).not.toContain("System Settings");
  });

  it("names every platform when the node could not report one", () => {
    const notice = screenSharingNotice(STATUS({}))!;
    const text = noticeText(notice, (key) => translate("en", key));
    expect(text.action).toContain("System Settings");
    expect(text.action).toContain("x11vnc");
    expect(text.action).toContain("TightVNC");
  });

  it("asks the renderer for the OS-specific key, not a fixed one", () => {
    // Behavioural version of "the key is really used": record every key the renderer
    // requests, so a future edit that hard-codes one action key fails here.
    const asked: string[] = [];
    const t = (key: string) => {
      asked.push(key);
      return key;
    };
    noticeText(screenSharingNotice(STATUS({ os: "linux" }))!, t);
    expect(asked).toContain("desktopView.notListeningActionLinux");
    expect(asked).not.toContain("desktopView.notListeningActionMacos");
  });

  it("keeps the corrected no-credential wording (no password box, no false claim)", () => {
    // Previous round's fix must survive: the panel states the node has no password
    // configured and never asserts "the target demands one" before connecting.
    const text = noticeText({ kind: "no-credential" }, (key) => translate("en", key));
    expect(text.message).toContain("No VNC password is configured on this node");
    expect(text.message).toContain("GODEX_DESKTOP_VNC_PASSWORD");
    expect(text.action).toContain("no password box");
  });
});
