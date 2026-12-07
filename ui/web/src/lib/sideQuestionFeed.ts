import type { FeedItem } from "./types";
import type { SideQuestionEntry } from "../features/chat/sideQuestionStore";

/** Derives the main-feed rendering of side questions from the in-memory store.
 *
 *  Why derivation instead of timeline events: the backend refuses to journal the
 *  four side_query_* types (recordableEvent returns false), so these entries must
 *  never reach appendTimelineEvent — that would fake a conversation turn the
 *  history does not have and the model will not remember. Same reasoning as
 *  pendingSendsForFeed(), which renders local-only sends that the snapshot has
 *  not confirmed yet.
 *
 *  Consequence: the items vanish on reload. That is the intended "leave no
 *  trace" behaviour, not a bug — do not persist them.
 */
export function sideQuestionsForFeed(entries: SideQuestionEntry[], sessionId: string | undefined): FeedItem[] {
  if (!sessionId) {
    return [];
  }
  return entries
    .filter((entry) => entry.sessionId === sessionId)
    .map(sideQuestionToFeedItem);
}

export function sideQuestionToFeedItem(entry: SideQuestionEntry): FeedItem {
  return {
    // Prefixed so a side question can never collide with a real message id.
    id: `side-question:${entry.id}`,
    sessionId: entry.sessionId,
    kind: "side_question",
    title: entry.question,
    body: entry.answer,
    timestamp: new Date(entry.startedAt).toISOString(),
    status: entry.status,
    error: entry.error,
    durationMs: entry.durationMs,
    summary: entry.question,
  };
}
