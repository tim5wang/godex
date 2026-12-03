import { create } from "zustand";

/**
 * Latest known browser view of the active session, fed by three sources:
 *   - `browser.view` SSE events (backend): pushed when the agent operates the
 *     browser tool. Drives auto-activation of the Browser dock panel and
 *     provides URL/title for the fallback card.
 *   - `browser.step` SSE events (backend): one per executed script primitive
 *     (op/target/ok/ms/error). This is the action log — what the agent is doing
 *     right now — which a frame stream alone cannot convey.
 *   - WS frame messages ({pageID,url,title,jpeg}): the frame stream carries the
 *     same URL/title per frame, so the panel updates them live.
 *
 * `follow` controls whether a `browser.view` event auto-activates the panel
 * (default on). Turning it off keeps the view updated but never steals focus
 * from the tab the user is looking at.
 */
export interface BrowserViewInfo {
  pageID?: string;
  url?: string;
  title?: string;
  updatedAt?: number;
}

/** One executed browser script primitive, as pushed by the backend. */
export interface BrowserStepInfo {
  index: number;
  op: string;
  target?: string;
  ok: boolean;
  ms: number;
  error?: string;
  receivedAt: number;
}

/**
 * Steps kept for display. A long script can emit hundreds; the panel renders a
 * tail window because nobody reads a 500-row log, and keeping it unbounded
 * would grow memory for the whole session lifetime.
 */
export const BROWSER_STEP_LIMIT = 50;

interface BrowserViewStore {
  view: BrowserViewInfo | null;
  follow: boolean;
  steps: BrowserStepInfo[];
  /** True while a script is executing (steps arriving); the panel shows a pulse. */
  running: boolean;
  setView: (view: BrowserViewInfo) => void;
  setFollow: (follow: boolean) => void;
  addStep: (step: Omit<BrowserStepInfo, "receivedAt">) => void;
  setRunning: (running: boolean) => void;
  clearSteps: () => void;
  clear: () => void;
}

export const useBrowserViewStore = create<BrowserViewStore>((set) => ({
  view: null,
  follow: true,
  steps: [],
  running: false,
  setView: (view) => set({ view: { ...view, updatedAt: Date.now() } }),
  setFollow: (follow) => set({ follow }),
  addStep: (step) =>
    set((state) => {
      // index 1 marks the start of a new script run. Dropping the previous
      // run's steps keeps two separate scripts from reading as one continuous
      // log (the panel is a live view, not an audit trail — the full step list
      // is already in the tool result).
      const base = step.index === 1 ? [] : state.steps;
      const next = [...base, { ...step, receivedAt: Date.now() }];
      return {
        steps: next.length <= BROWSER_STEP_LIMIT ? next : next.slice(next.length - BROWSER_STEP_LIMIT),
        running: true,
      };
    }),
  setRunning: (running) => set({ running }),
  clearSteps: () => set({ steps: [], running: false }),
  clear: () => set({ view: null, steps: [], running: false }),
}));
