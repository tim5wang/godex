import { request } from "./apiClient";
import type { SideQueryResult } from "./types";

/** submitSideQuestion starts a /btw side question.
 *
 *  This deliberately does NOT go through submitMessage/executeCommand: those
 *  paths submit a turn, which the backend queues behind the running task. The
 *  server answers with 202 and the answer arrives over the session event stream
 *  as side_query_* events, or is re-fetched with getSideQuestion after a reload
 *  (nothing is journalled, so the timeline is not the source of truth here). */
export function submitSideQuestion(token: string | null, sessionId: string, question: string) {
  return request<SideQueryResult>(
    `/sessions/${encodeURIComponent(sessionId)}/side-query`,
    { method: "POST", body: JSON.stringify({ question }) },
    token,
  );
}

/** getSideQuestion re-fetches one side question by id.
 *
 *  Used after a reconnect: because side_queries are never recorded, a reloaded
 *  client that still holds the id pulls the answer instead of finding it in the
 *  timeline. A 404 means the in-memory entry was evicted. */
export function getSideQuestion(token: string | null, sessionId: string, sideQueryId: string) {
  return request<SideQueryResult>(
    `/sessions/${encodeURIComponent(sessionId)}/side-query/${encodeURIComponent(sideQueryId)}`,
    { method: "GET" },
    token,
  );
}
