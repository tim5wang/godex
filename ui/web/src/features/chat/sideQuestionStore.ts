import { create } from "zustand";

/** One side question as the Web panel knows it.
 *
 *  The backend never journals a side question (recordableEvent returns false for
 *  all four side_query_* types), so this store is the only place the answer
 *  exists in the browser. It is intentionally NOT part of the chat timeline
 *  history: the feed renders it from this store (see sideQuestionFeed.ts) with a
 *  distinct "side question" chrome, so it never reads as main-conversation
 *  output and never survives a reload. */
export interface SideQuestionEntry {
  id: string;
  /** Owning conversation. The backend registry is already per-session; without
   *  this the panel (and the feed) would show another conversation's questions. */
  sessionId: string;
  question: string;
  /** Accumulated text: deltas append, completion replaces with the final answer. */
  answer: string;
  status: "running" | "completed" | "failed";
  error?: string;
  model?: string;
  suppressedToolCalls?: number;
  durationMs?: number;
  startedAt: number;
  updatedAt: number;
}

/** Retained entries. A side question is transient by design, so the panel keeps
 *  only a short tail instead of growing for the whole session lifetime. */
export const SIDE_QUESTION_LIMIT = 10;

interface SideQuestionStore {
  entries: SideQuestionEntry[];
  /** begin records the question the moment the user submits, so the card shows
   *  before the first event arrives (the model call may take seconds). */
  begin: (id: string, sessionId: string, question: string) => void;
  applyDelta: (id: string, sessionId: string, delta: string) => void;
  complete: (
    id: string,
    sessionId: string,
    answer: string,
    meta?: { model?: string; suppressedToolCalls?: number; durationMs?: number },
  ) => void;
  fail: (id: string, sessionId: string, error: string) => void;
  /** retainSession drops every entry that belongs to another conversation; the
   *  chat store clears its own per-session state on a switch for the same
   *  reason. */
  retainSession: (sessionId: string) => void;
  /** clear drops every entry when no sessionId is given, otherwise only the
   *  entries of that conversation. */
  clear: (sessionId?: string) => void;
}

function trim(entries: SideQuestionEntry[]): SideQuestionEntry[] {
  return entries.length <= SIDE_QUESTION_LIMIT ? entries : entries.slice(entries.length - SIDE_QUESTION_LIMIT);
}

/** upsert applies a change to one entry, creating it when the panel never saw
 *  the submission (a reload followed by a re-fetched answer). */
function upsert(entries: SideQuestionEntry[], id: string, patch: Partial<SideQuestionEntry>): SideQuestionEntry[] {
  const index = entries.findIndex((entry) => entry.id === id);
  const now = Date.now();
  if (index < 0) {
    return trim([
      ...entries,
      {
        id,
        sessionId: patch.sessionId ?? "",
        question: patch.question ?? "",
        answer: patch.answer ?? "",
        status: patch.status ?? "running",
        startedAt: patch.startedAt ?? now,
        updatedAt: now,
        ...patch,
      },
    ]);
  }
  const next = [...entries];
  next[index] = { ...next[index], ...patch, updatedAt: now };
  return next;
}

/** entriesForSession is the only read path: a side question belongs to exactly
 *  one conversation, so the panel and the feed both filter before rendering. */
export function entriesForSession(entries: SideQuestionEntry[], sessionId: string | undefined): SideQuestionEntry[] {
  if (!sessionId) {
    return [];
  }
  return entries.filter((entry) => entry.sessionId === sessionId);
}

export const useSideQuestionStore = create<SideQuestionStore>((set) => ({
  entries: [],
  begin: (id, sessionId, question) =>
    set((state) => ({
      entries: upsert(state.entries, id, { sessionId, question, answer: "", status: "running", error: undefined }),
    })),
  applyDelta: (id, sessionId, delta) =>
    set((state) => {
      const existing = state.entries.find((entry) => entry.id === id);
      return { entries: upsert(state.entries, id, { sessionId, answer: (existing?.answer ?? "") + delta, status: "running" }) };
    }),
  complete: (id, sessionId, answer, meta) =>
    set((state) => ({
      entries: upsert(state.entries, id, {
        sessionId,
        answer,
        status: "completed",
        error: undefined,
        model: meta?.model,
        suppressedToolCalls: meta?.suppressedToolCalls,
        durationMs: meta?.durationMs,
      }),
    })),
  fail: (id, sessionId, error) => set((state) => ({ entries: upsert(state.entries, id, { sessionId, status: "failed", error }) })),
  retainSession: (sessionId) =>
    set((state) => {
      const kept = state.entries.filter((entry) => entry.sessionId === sessionId);
      return kept.length === state.entries.length ? state : { entries: kept };
    }),
  clear: (sessionId) =>
    set((state) => (sessionId ? { entries: state.entries.filter((entry) => entry.sessionId !== sessionId) } : { entries: [] })),
}));
