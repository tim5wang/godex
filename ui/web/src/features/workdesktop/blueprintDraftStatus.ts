import type { ArchitectureDeliveryCard } from "../../lib/apiWorkContext";

/**
 * Why this is a separate, pure module.
 *
 * A draft that cannot be published is one of TWO states, and the server only started
 * telling them apart after they were conflated: `stale` is a version conflict (the
 * blueprint has a newer revision than the draft was drawn on) and `expired` is a closed
 * review window with the revision untouched. The first build reported both as "this
 * draft was drawn on an older blueprint", so a draft whose blueprint had never moved
 * (revision stayed 0) sent its author hunting for a concurrent edit that did not exist.
 *
 * The mapping from status to wording, and the remaining-time arithmetic, are the whole
 * substance of that fix, so they live here where they can be tested without a DOM, no
 * react-query, and no clock.
 */

/** Draft states as the server reports them (workcontext draftStatus). */
export type DraftStatus = "draft" | "committed" | "withdrawn" | "stale" | "expired";

/** True when the draft can no longer be published, whatever the reason. */
export function isUnpublishableDraft(status: DraftStatus | string): boolean {
  return status === "stale" || status === "expired";
}

/**
 * draftStatusMessageKey names the message for a draft status.
 *
 * `stale` and `expired` must NOT share a sentence: they need opposite next steps, and
 * only one of them means "someone else changed the blueprint". The rest fall back to the
 * shared status vocabulary, which already has wording for draft/committed/withdrawn.
 */
export function draftStatusMessageKey(status: DraftStatus | string): string {
  switch (status) {
    case "stale":
      return "workDesktop.blueprintDraftStale";
    case "expired":
      return "workDesktop.blueprintDraftExpired";
    default:
      return `chat.capabilities.draftStatuses.${status}`;
  }
}

/** Whole minutes left, rounded UP so "12" never becomes "11" a second after it is shown. */
export function draftRemainingMinutes(expiresAt: string, now: number = Date.now()): number | null {
  const deadline = Date.parse(expiresAt);
  if (Number.isNaN(deadline)) {
    return null;
  }
  const ms = deadline - now;
  if (ms <= 0) {
    return 0;
  }
  return Math.ceil(ms / 60_000);
}

/**
 * draftExpiryNotice turns a deadline into what the UI should say about the remaining
 * time, or null when there is nothing honest to add.
 *
 * A countdown exists because the window can close while the author is away from the
 * screen: the server used to expire drafts after 30 minutes silently, so the first
 * signal the author got was a failure that looked like a version conflict. The TTL is
 * now hours, and the remaining time plus an urgent variant at the end replaces the
 * reminder the card asked for — no scheduler, no extra notification channel.
 */
export function draftExpiryNotice(
  expiresAt: string,
  now: number = Date.now(),
): { minutes: number; urgent: boolean } | null {
  const minutes = draftRemainingMinutes(expiresAt, now);
  if (minutes === null || minutes <= 0) {
    return null;
  }
  return { minutes, urgent: minutes <= 5 };
}

/** The key for a remaining-time notice, with the urgent variant at the end. */
export function draftExpiryMessageKey(notice: { urgent: boolean }): string {
  return notice.urgent ? "workDesktop.blueprintDraftExpiresSoon" : "workDesktop.blueprintDraftExpiresIn";
}

/** A translator, structurally the `t` from useI18n. Typed here so the row text can be
 *  computed (and asserted) without mounting a component or a query provider. */
export type DraftTranslator = (key: string, vars?: Record<string, string | number>) => string;

/**
 * draftRowLabel is the text of one saved-draft row.
 *
 * Returned as a function rather than inlined in the component so the exact sentence the
 * row shows can be asserted against the real message tree. The previous defect was
 * wording, and wording is only verifiable where it is produced.
 */
export function draftRowLabel(
  card: Pick<ArchitectureDeliveryCard, "status" | "summary">,
  t: DraftTranslator,
  understood = true,
): string {
  if (!understood) {
    // A card this client cannot interpret is never dropped: its summary is all the owner gets.
    return card.summary;
  }
  if (isUnpublishableDraft(card.status)) {
    return t(draftStatusMessageKey(card.status));
  }
  return `${t("chat.capabilities.draftTitle")} · ${t(`chat.capabilities.draftStatuses.${card.status}`)}`;
}

/** The countdown line for a pending draft, or null when nothing honest can be said. */
export function draftExpiryText(expiresAt: string, t: DraftTranslator, now: number = Date.now()): string | null {
  const notice = draftExpiryNotice(expiresAt, now);
  return notice ? t(draftExpiryMessageKey(notice), { minutes: notice.minutes }) : null;
}

/**
 * draftActionable reports whether the owner can still publish this card.
 *
 * Both the countdown and this test are client-side: they only decide what to OFFER. The
 * server re-checks the deadline and the revision, so a stale clock on a laptop can
 * never publish something it should not.
 */
export function draftActionable(card: ArchitectureDeliveryCard, now: number = Date.now()): boolean {
  return card.status === "draft" && (draftRemainingMinutes(card.expires_at, now) ?? 0) > 0;
}
