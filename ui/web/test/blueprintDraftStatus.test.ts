import { describe, expect, it } from "vitest";
import { translate } from "../src/i18n";
import type { ArchitectureDeliveryCard } from "../src/lib/apiWorkContext";
import {
  draftActionable,
  draftExpiryMessageKey,
  draftExpiryNotice,
  draftExpiryText,
  draftRemainingMinutes,
  draftRowLabel,
  draftStatusMessageKey,
  isUnpublishableDraft,
} from "../src/features/workdesktop/blueprintDraftStatus";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

// The defect: draftStatus() in Go returned "stale" for BOTH a version conflict and an
// expired review window, and the only wording said "this draft was drawn on an older
// blueprint". A draft whose blueprint had never moved (revision stayed 0) was reported
// as a conflict, so its author went looking for a concurrent edit that did not exist.
//
// Both halves are asserted: the state mapping, and that the wording for each state is
// reachable through the real translator (a key defined in only one locale, or a key
// whose values are identical, would silently reproduce the confusion).

const NOW = Date.parse("2026-12-14T02:00:00Z");
const inMinutes = (minutes: number) => new Date(NOW + minutes * 60_000).toISOString();

describe("draft status wording", () => {
  it("gives expired and stale DIFFERENT sentences", () => {
    expect(draftStatusMessageKey("expired")).toBe("workDesktop.blueprintDraftExpired");
    expect(draftStatusMessageKey("stale")).toBe("workDesktop.blueprintDraftStale");
    expect(draftStatusMessageKey("expired")).not.toBe(draftStatusMessageKey("stale"));
  });

  it("keeps both a real, distinct translation in each locale", () => {
    for (const locale of ["en", "zh"] as const) {
      const expired = translate(locale, draftStatusMessageKey("expired"));
      const stale = translate(locale, draftStatusMessageKey("stale"));
      expect(expired, locale).not.toBe("");
      expect(stale, locale).not.toBe("");
      // The failure being fixed was the two cases reading the same.
      expect(expired, locale).not.toBe(stale);
    }
  });

  it("says the blueprint did NOT change on expiry, and did on staleness", () => {
    // This is the substance: only `stale` may claim an older blueprint.
    expect(translate("en", draftStatusMessageKey("expired"))).toMatch(/did not change|not a version conflict/i);
    expect(translate("en", draftStatusMessageKey("stale"))).toMatch(/older blueprint|has changed/i);
    expect(translate("zh", draftStatusMessageKey("expired"))).toContain("蓝图本身没有变");
    expect(translate("zh", draftStatusMessageKey("stale"))).toContain("蓝图已经改过");
  });

  it("still routes published/withdrawn/draft through the shared status vocabulary", () => {
    for (const status of ["draft", "committed", "withdrawn"] as const) {
      const key = draftStatusMessageKey(status);
      expect(key).toBe(`chat.capabilities.draftStatuses.${status}`);
      expect(translate("en", key), status).not.toBe("");
      expect(translate("zh", key), status).not.toBe("");
    }
  });

  it("treats only stale and expired as unpublishable", () => {
    expect(isUnpublishableDraft("stale")).toBe(true);
    expect(isUnpublishableDraft("expired")).toBe(true);
    for (const status of ["draft", "committed", "withdrawn"]) {
      expect(isUnpublishableDraft(status), status).toBe(false);
    }
  });
});

describe("remaining-time notice", () => {
  it("rounds up, so a freshly shown countdown never reads one minute short", () => {
    // 11 minutes 30 seconds must read 12, not 11: the user refreshes and sees it drop.
    expect(draftRemainingMinutes(inMinutes(11.5), NOW)).toBe(12);
    expect(draftRemainingMinutes(inMinutes(12), NOW)).toBe(12);
  });

  it("reports zero, not a negative, once the window has closed", () => {
    expect(draftRemainingMinutes(inMinutes(-1), NOW)).toBe(0);
    expect(draftRemainingMinutes(inMinutes(0), NOW)).toBe(0);
  });

  it("returns null for an unparseable deadline instead of inventing a number", () => {
    expect(draftRemainingMinutes("not-a-timestamp", NOW)).toBeNull();
    expect(draftExpiryNotice("not-a-timestamp", NOW)).toBeNull();
  });

  it("offers no countdown once expired, because there is no time left to show", () => {
    expect(draftExpiryNotice(inMinutes(0), NOW)).toBeNull();
    expect(draftExpiryNotice(inMinutes(-30), NOW)).toBeNull();
  });

  it("switches to the urgent wording in the last five minutes", () => {
    expect(draftExpiryNotice(inMinutes(30), NOW)).toEqual({ minutes: 30, urgent: false });
    expect(draftExpiryNotice(inMinutes(6), NOW)?.urgent).toBe(false);
    expect(draftExpiryNotice(inMinutes(5), NOW)).toEqual({ minutes: 5, urgent: true });
    expect(draftExpiryNotice(inMinutes(1), NOW)).toEqual({ minutes: 1, urgent: true });
  });

  it("renders the remaining minutes in both locales, with the number interpolated", () => {
    for (const locale of ["en", "zh"] as const) {
      const normal = translate(locale, draftExpiryMessageKey({ urgent: false }), { minutes: 12 });
      const urgent = translate(locale, draftExpiryMessageKey({ urgent: true }), { minutes: 3 });
      expect(normal, locale).toContain("12");
      expect(urgent, locale).toContain("3");
      // An uninterpolated "{minutes}" would be a silent placeholder leak in the UI.
      expect(normal, locale).not.toContain("{minutes}");
      expect(urgent, locale).not.toContain("{minutes}");
      expect(normal, locale).not.toBe(urgent);
    }
  });
});

describe("draftActionable", () => {
  const card = (status: string, minutes: number): ArchitectureDeliveryCard => ({
    schema_version: 1,
    component: "form",
    summary: "Architecture draft",
    evidence: { kind: "architecture_preview", resource_id: "ctx", id: "p1" },
    status: status as ArchitectureDeliveryCard["status"],
    revision: 0,
    expires_at: inMinutes(minutes),
  });

  it("offers publishing only for an unexpired draft", () => {
    expect(draftActionable(card("draft", 30), NOW)).toBe(true);
    expect(draftActionable(card("draft", -1), NOW)).toBe(false);
  });

  it("never offers it for a stale or expired card", () => {
    expect(draftActionable(card("stale", 30), NOW)).toBe(false);
    expect(draftActionable(card("expired", 30), NOW)).toBe(false);
  });
});

// The previous round's defect class: an i18n key that exists in the message tree but is
// never reached by the renderer (desktopView.live was defined and then unmounted by a
// `phase !== "live"` guard). A key existing is NOT evidence the user sees it, so the two
// surfaces that show draft status are checked for actually calling these helpers.
describe("the renderer really asks for the new wording", () => {
  const source = (path: string) => readFileSync(resolve(__dirname, "../src", path), "utf8");

  it("the saved-draft rows render draftRowLabel, not a hard-coded sentence", () => {
    const rows = source("features/workdesktop/ArchitectureDeliveries.tsx");
    expect(rows).toContain("draftRowLabel(");
    // The old shape: one status check hard-wired to the single stale sentence.
    expect(rows).not.toContain('card.status === "stale" ? t("workDesktop.blueprintDraftStale")');
  });

  it("the pending row renders the countdown line", () => {
    const rows = source("features/workdesktop/ArchitectureDeliveries.tsx");
    expect(rows).toContain("draftExpiryText(");
    expect(rows).toContain('data-testid="wd-blueprint-draft-expiry"');
  });

  it("the draft dialog shows the same status mapping, so both surfaces agree", () => {
    const dialog = source("features/chat/panels/ArchitectureDeliveryButton.tsx");
    expect(dialog).toContain("draftStatusMessageKey(");
  });

  it("every key the new code can ask for exists in BOTH locales", () => {
    // Enumerated from the code paths (not from the message tree), so a typo fails here
    // instead of resolving to "" at render time.
    const keys = [
      draftStatusMessageKey("stale"),
      draftStatusMessageKey("expired"),
      draftStatusMessageKey("draft"),
      draftStatusMessageKey("committed"),
      draftStatusMessageKey("withdrawn"),
      draftExpiryMessageKey({ urgent: false }),
      draftExpiryMessageKey({ urgent: true }),
      "workDesktop.blueprintDraftDiscard",
      "workDesktop.blueprintDraftDiscardConfirm",
    ];
    for (const key of keys) {
      expect(translate("en", key, { minutes: 5 }), `en ${key}`).not.toBe("");
      expect(translate("zh", key, { minutes: 5 }), `zh ${key}`).not.toBe("");
    }
  });
});

describe("draftRowLabel output", () => {
  const t = (locale: "en" | "zh") => (key: string, vars?: Record<string, string | number>) => translate(locale, key, vars);

  it("uses the expiry sentence for an expired card and the conflict one for stale", () => {
    const en = t("en");
    const expired = draftRowLabel({ status: "expired", summary: "x" }, en);
    const stale = draftRowLabel({ status: "stale", summary: "x" }, en);
    expect(expired).toMatch(/review window/i);
    expect(stale).toMatch(/older blueprint/i);
    expect(expired).not.toBe(stale);
  });

  it("keeps a summary for a card this client cannot interpret", () => {
    expect(draftRowLabel({ status: "draft", summary: "opaque card" }, t("en"), false)).toBe("opaque card");
  });

  it("keeps the shared status wording for a still-publishable or published draft", () => {
    expect(draftRowLabel({ status: "committed", summary: "x" }, t("en"))).toContain("Published");
    expect(draftRowLabel({ status: "draft", summary: "x" }, t("zh"))).toContain("草稿");
  });
});

describe("draftExpiryText output", () => {
  it("interpolates the real remaining minutes", () => {
    const text = draftExpiryText(inMinutes(12), (key, vars) => translate("en", key, vars), NOW);
    expect(text).toContain("12");
    expect(text).not.toContain("{minutes}");
  });

  it("renders nothing once the window has closed, rather than '0 min left'", () => {
    expect(draftExpiryText(inMinutes(-1), (key) => key, NOW)).toBeNull();
  });
});
