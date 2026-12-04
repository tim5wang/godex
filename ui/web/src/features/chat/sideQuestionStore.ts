import { create } from "zustand";

/** One side question as the Web panel knows it.
 *
 *  The backend never journals a side question (recordableEvent returns false for
 *  all four side_query_* types), so this store is the only place the answer
 *  exists in the browser. It is intentionally NOT the chat timeline: a side
 *  question must not read as main-conversation output, and it must disappear
 *  when the panel is cleared. */
export interface SideQuestionEntry {
  id: string;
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
  /** setQuestion records the question the moment the user submits, so the card
   *  shows before the first event arrives (the model call may take seconds). */
  begin: (id: string, question: string) => void;
  applyDelta: (id: string, delta: string) => void;
  complete: (id: string, answer: string, meta?: { model?: string; suppressedToolCalls?: number; durationMs?: number }) => void;
  fail: (id: string, error: string) => void;
  clear: () => void;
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

export const useSideQuestionStore = create<SideQuestionStore>((set) => ({
  entries: [],
  begin: (id, question) =>
    set((state) => ({ entries: upsert(state.entries, id, { question, answer: "", status: "running", error: undefined }) })),
  applyDelta: (id, delta) =>
    set((state) => {
      const existing = state.entries.find((entry) => entry.id === id);
      return { entries: upsert(state.entries, id, { answer: (existing?.answer ?? "") + delta, status: "running" }) };
    }),
  complete: (id, answer, meta) =>
    set((state) => ({
      entries: upsert(state.entries, id, {
        answer,
        status: "completed",
        error: undefined,
        model: meta?.model,
        suppressedToolCalls: meta?.suppressedToolCalls,
        durationMs: meta?.durationMs,
      }),
    })),
  fail: (id, error) => set((state) => ({ entries: upsert(state.entries, id, { status: "failed", error }) })),
  clear: () => set({ entries: [] }),
}));
