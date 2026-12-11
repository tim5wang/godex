/**
 * Manual-input channel for the Browser panel (P2).
 *
 * The panel renders the agent's page as a JPEG frame. Until now that picture was
 * read-only: the user could watch, not intervene. This module is the client half of
 * the opposite direction — turning a pointer/keyboard event on the displayed picture
 * into the wire actions POST /browser/input accepts.
 *
 * Two facts decide the whole design:
 *
 *  1. The user clicks the DISPLAYED picture, not the page. The picture is scaled to
 *     the panel (a 1280px page in a 640px dock) and may be letterboxed, so a raw
 *     offset is not a page coordinate. Everything here converts to the picture box's
 *     own CSS pixels and lets the server apply the box:viewport ratio. Keeping the
 *     conversion server-side is deliberate — the page viewport is a server fact
 *     (it is what the frames report, and the server can measure it), so the single
 *     authoritative scaling lives next to it and is unit-tested there.
 *
 *  2. The browser cannot deliver an IME composition. There is no compositionstart /
 *     compositionend in a CDP-driven page for a client that only sends keystrokes,
 *     so Chinese/Japanese/Korean candidate selection simply cannot work. Rather than
 *     pretending, non-ASCII and modifier combos return null (dropped) and the panel
 *     tells the user. Text that must be typed can be entered a character at a time
 *     through the same ASCII path, or the user can paste inside the page itself.
 */

/** Minimum gap between hover (mousemove) actions.
 *
 * A pointer moving across the picture fires hundreds of events per second; each one
 * is a CDP roundtrip and a re-layout of whatever is under the cursor. 75ms lands in
 * the 50–100ms window the channel needs: smooth enough to feel live, slow enough that
 * a sweep across the panel costs ~13 events instead of ~300.
 */
export const HOVER_THROTTLE_MS = 75;

/** How long actions are coalesced before one request is sent.
 *
 * Pointer gestures arrive in bursts (a click is mousedown+mouseup+click). Batching
 * them into one request keeps the channel at a handful of requests per gesture and
 * preserves their ORDER, which is what makes a drag or a double click behave.
 */
export const INPUT_FLUSH_MS = 50;

/** Cap mirroring the server's per-batch limit; a full queue is flushed early. */
export const MAX_ACTIONS_PER_BATCH = 64;

export type BoxRect = { left: number; top: number; width: number; height: number };

export type BrowserInputAction = {
  type: "click" | "down" | "up" | "move" | "scroll" | "key" | "type";
  x?: number;
  y?: number;
  button?: "left" | "middle" | "right";
  click_count?: number;
  delta_x?: number;
  delta_y?: number;
  key?: string;
  text?: string;
};

/** Wire body of POST /browser/input (mirrors browserInputRequest in Go). */
export type BrowserInputBatch = {
  session: string;
  page_id?: string;
  box: { width: number; height: number };
  frame?: { width: number; height: number };
  actions: BrowserInputAction[];
};

/**
 * boxLocalPoint converts a viewport-relative pointer position into a position inside
 * the picture box, or null when the pointer is outside it.
 *
 * Null rather than a clamped value: a drag that leaves the picture and comes back
 * must not emit a click on the picture's edge, and a pointer released over the
 * toolbar must not click whatever the page has in its corner.
 */
export function boxLocalPoint(rect: BoxRect, clientX: number, clientY: number): { x: number; y: number } | null {
  if (!rect || rect.width <= 0 || rect.height <= 0) return null;
  if (!Number.isFinite(clientX) || !Number.isFinite(clientY)) return null;
  const x = clientX - rect.left;
  const y = clientY - rect.top;
  if (x < 0 || y < 0 || x > rect.width || y > rect.height) return null;
  return { x: round2(x), y: round2(y) };
}

function round2(value: number): number {
  return Math.round(value * 100) / 100;
}

/** clickActions builds the action(s) for one press. A double click sends a two-step
 *  sequence because Chromium derives `dblclick` from the second press, not from a
 *  count claimed by a single event. */
export function clickActions(
  rect: BoxRect,
  clientX: number,
  clientY: number,
  button: "left" | "middle" | "right" = "left",
  clickCount = 1,
): BrowserInputAction[] | null {
  const point = boxLocalPoint(rect, clientX, clientY);
  if (!point) return null;
  return [{ type: "click", x: point.x, y: point.y, button, click_count: clampClickCount(clickCount) }];
}

/**
 * pressActions builds the down or up half of a press.
 *
 * The panel sends the halves rather than a whole `click` because that is what makes
 * DRAGGING work: down at A, moves, up at B arrives in order and the page sees a
 * native drag. `clickCount` comes from the MouseEvent's `detail`, so a double click
 * reports 2 on the second press and the page fires `dblclick` on its own.
 */
export function pressActions(
  phase: "down" | "up",
  rect: BoxRect,
  clientX: number,
  clientY: number,
  button: "left" | "middle" | "right" = "left",
  clickCount = 1,
): BrowserInputAction[] | null {
  const point = boxLocalPoint(rect, clientX, clientY);
  if (!point) return null;
  return [{ type: phase, x: point.x, y: point.y, button, click_count: clampClickCount(clickCount) }];
}

function clampClickCount(value: number): number {
  if (!Number.isFinite(value)) return 1;
  const rounded = Math.round(value);
  if (rounded < 1) return 1;
  if (rounded > 3) return 3;
  return rounded;
}

/**
 * pointerButton maps a MouseEvent's `button` index to the wire name.
 *
 * The DOM reports 0=left, 1=middle, 2=right; the channel has no button 3/4 (the
 * "back"/"forward" thumb buttons), which return null and are dropped.
 */
export function pointerButton(button: number): "left" | "middle" | "right" | null {
  switch (button) {
    case 0:
      return "left";
    case 1:
      return "middle";
    case 2:
      return "right";
    default:
      return null;
  }
}

/** moveActions builds a hover action (or null when the pointer left the picture). */
export function moveActions(rect: BoxRect, clientX: number, clientY: number): BrowserInputAction[] {
  const point = boxLocalPoint(rect, clientX, clientY);
  if (!point) return [];
  return [{ type: "move", x: point.x, y: point.y }];
}

/** normalizeWheelDelta converts a wheel event delta to CSS pixels.
 *
 * deltaMode is part of the DOM spec and Chromium reports LINES for a classic mouse
 * wheel: sending the raw 3 would scroll ~3 pixels instead of ~48 and the page would
 * look stuck. */
export function normalizeWheelDelta(delta: number, deltaMode: number): number {
  if (!Number.isFinite(delta)) return 0;
  switch (deltaMode) {
    case 1: // DOM_DELTA_LINE
      return delta * 16;
    case 2: // DOM_DELTA_PAGE
      return delta * 800;
    default:
      return delta;
  }
}

/** wheelActions builds a wheel action parked at the pointer.
 *
 * The pointer position matters: a wheel event goes to whatever is under the cursor,
 * which is how the page's own scrollable panes scroll instead of the document. */
export function wheelActions(
  rect: BoxRect,
  clientX: number,
  clientY: number,
  deltaX: number,
  deltaY: number,
  deltaMode = 0,
): BrowserInputAction[] {
  const point = boxLocalPoint(rect, clientX, clientY);
  if (!point) return [];
  const dx = normalizeWheelDelta(deltaX, deltaMode);
  const dy = normalizeWheelDelta(deltaY, deltaMode);
  if (dx === 0 && dy === 0) return [];
  return [{ type: "scroll", x: point.x, y: point.y, delta_x: round2(dx), delta_y: round2(dy) }];
}

/**
 * isMergeableScroll reports whether `next` can be folded into the preceding
 * action `prev` instead of being queued on its own.
 *
 * Only two SCROLLS at the SAME pointer position merge, and that is the whole
 * rule. A wheel gesture has "final position" semantics: the intermediate
 * offsets are invisible, so replaying all of them only makes the page crawl for
 * seconds after the user stopped moving. Anything else (a different point, or a
 * scroll following a press/move/key) keeps its own slot: folding across an
 * unrelated action would reorder the gesture and turn, say, a drag into a
 * wrong-place click.
 */
export function isMergeableScroll(prev: BrowserInputAction | undefined, next: BrowserInputAction): boolean {
  if (!prev || prev.type !== "scroll" || next.type !== "scroll") return false;
  return round2(prev.x ?? 0) === round2(next.x ?? 0) && round2(prev.y ?? 0) === round2(next.y ?? 0);
}

/**
 * enqueueInputActions appends `incoming` to `queue`, coalescing consecutive
 * scrolls into one accumulated action.
 *
 * Pure and order-preserving: the queue is the one place where a gesture's order
 * lives (down → moves → up is a drag; a reordered queue is a wrong click), so the
 * merge is deliberately limited to the one case where order carries no meaning.
 */
export function enqueueInputActions(queue: BrowserInputAction[], incoming: BrowserInputAction[]): BrowserInputAction[] {
  const next = queue.slice();
  for (const action of incoming) {
    const tail = next[next.length - 1];
    if (isMergeableScroll(tail, action)) {
      next[next.length - 1] = {
        ...tail,
        delta_x: round2((tail.delta_x ?? 0) + (action.delta_x ?? 0)),
        delta_y: round2((tail.delta_y ?? 0) + (action.delta_y ?? 0)),
      };
      continue;
    }
    next.push(action);
  }
  return next;
}

/**
 * InputPumpOptions wires the pump to its environment.
 *
 * The transport and the clock are injected rather than reached for directly so the
 * two rules this pump exists for — coalescing and in-flight backpressure — are
 * testable as plain functions, with no DOM, no jsdom and no real timers.
 */
export type InputPumpOptions = {
  /** send delivers ONE batch (already capped) and settles when the request is done. */
  send: (actions: BrowserInputAction[]) => Promise<void>;
  setTimer?: (fn: () => void, ms: number) => number;
  clearTimer?: (handle: number) => void;
  flushMs?: number;
  maxPerBatch?: number;
  onSent?: () => void;
  onError?: (err: unknown) => void;
};

/**
 * InputPump owns the outgoing manual-input queue.
 *
 * Two properties decide its whole shape, and both are user-visible rather than
 * cosmetic:
 *
 *  1. COALESCE. A wheel gesture fires dozens of events, but only the final scroll
 *     position is meaningful. Every event used to be queued, so one flick of the
 *     wheel put dozens of scrolls in front of the server and the page kept crawling
 *     for seconds after the user stopped — the reported "scroll one notch, then it
 *     stutters for ten seconds". Consecutive scrolls at the same pointer are now
 *     summed into one action (see enqueueInputActions).
 *
 *  2. BACKPRESSURE. The flush used to fire-and-forget (`void request(...)`), so a
 *     slow round trip stacked several requests on top of each other. At most ONE
 *     request is in flight now; whatever arrives meanwhile is accumulated and sent
 *     when the current one settles. Nothing is dropped: a click's down/up pairs and
 *     a drag's down→move→up order are the reason the queue is ordered at all.
 */
export type InputPump = {
  /** enqueue appends actions, coalescing scrolls, and schedules a flush. */
  enqueue: (actions: BrowserInputAction[]) => void;
  /** flush sends now if it can; while a request is in flight it only accumulates. */
  flush: () => void;
  /** reset drops everything still queued (used when the user hands the page back). */
  reset: () => void;
  /** pending exposes the queued actions (test/diagnostics). */
  pending: () => BrowserInputAction[];
  /** inFlight reports whether a request is currently outstanding. */
  inFlight: () => boolean;
};

export function createInputPump(options: InputPumpOptions): InputPump {
  const setTimer = options.setTimer ?? ((fn: () => void, ms: number) => setTimeout(fn, ms) as unknown as number);
  const clearTimer = options.clearTimer ?? ((handle: number) => clearTimeout(handle));
  const flushMs = options.flushMs ?? INPUT_FLUSH_MS;
  const maxPerBatch = options.maxPerBatch ?? MAX_ACTIONS_PER_BATCH;

  let pending: BrowserInputAction[] = [];
  let timer: number | null = null;
  let inFlight = false;

  const cancelTimer = () => {
    if (timer !== null) {
      clearTimer(timer);
      timer = null;
    }
  };

  const schedule = () => {
    if (timer !== null || inFlight) return;
    timer = setTimer(() => {
      timer = null;
      pump.flush();
    }, flushMs);
  };

  const pump: InputPump = {
    enqueue(actions) {
      if (actions.length === 0) return;
      pending = enqueueInputActions(pending, actions);
      // A full queue goes out at once instead of waiting out the window; the rest
      // (if any) stays queued and is sent by the next round of the same pump.
      if (pending.length >= maxPerBatch) {
        pump.flush();
        return;
      }
      schedule();
    },
    flush() {
      cancelTimer();
      // Backpressure: one request at a time. Anything queued meanwhile is kept, not
      // dropped and not sent in parallel — the settling callback below picks it up.
      if (inFlight || pending.length === 0) return;
      const batch = pending.slice(0, maxPerBatch);
      pending = pending.slice(batch.length);
      inFlight = true;
      Promise.resolve()
        .then(() => options.send(batch))
        .then(
          () => {
            inFlight = false;
            options.onSent?.();
            if (pending.length > 0) schedule();
          },
          (err: unknown) => {
            inFlight = false;
            options.onError?.(err);
            // A failed batch must not wedge the channel: the remaining actions still
            // belong to the user's gesture and are sent next.
            if (pending.length > 0) schedule();
          },
        );
    },
    reset() {
      cancelTimer();
      pending = [];
    },
    pending: () => pending.slice(),
    inFlight: () => inFlight,
  };

  return pump;
}

/** NAMED_KEYS are the non-printable keys the channel supports. */
const NAMED_KEYS = new Set([
  "Enter",
  "Tab",
  "Escape",
  "Backspace",
  "Delete",
  "ArrowUp",
  "ArrowDown",
  "ArrowLeft",
  "ArrowRight",
  "Home",
  "End",
  "PageUp",
  "PageDown",
  " ",
]);

/**
 * keyActions converts one keydown into actions, or null when the key cannot be
 * delivered faithfully.
 *
 * Returns null (dropped, never guessed) for:
 *   - modifier combos (Cmd/Ctrl/Alt): the channel has no modifier support, so
 *     forwarding the bare letter would TYPE it — Cmd+A would insert "a";
 *   - IME composition ("Process", "Unidentified", "Dead", any non-ASCII key), which
 *     cannot be reproduced without composition support;
 *   - keys outside the named set.
 */
export function keyActions(event: {
  key: string;
  ctrlKey?: boolean;
  metaKey?: boolean;
  altKey?: boolean;
  isComposing?: boolean;
}): BrowserInputAction[] | null {
  if (event.isComposing) return null;
  if (event.ctrlKey || event.metaKey || event.altKey) return null;
  const key = event.key;
  if (!key) return null;
  if (NAMED_KEYS.has(key)) {
    return [{ type: "key", key: key === " " ? "Space" : key }];
  }
  // One printable ASCII character goes down as that key; anything else (a CJK
  // character, an emoji, "Unidentified") has no key code and is dropped.
  if (key.length === 1) {
    const code = key.charCodeAt(0);
    if (code < 0x20 || code > 0x7e) return null;
    return [{ type: "key", key }];
  }
  return null;
}

/**
 * isHoverDue is the throttle predicate for mousemove.
 *
 * Pure so the panel can keep the timestamp in a ref and the rule stays testable: a
 * move is due when no move was sent yet, or when the last one is older than the
 * threshold.
 */
export function isHoverDue(lastSentAt: number, now: number, threshold = HOVER_THROTTLE_MS): boolean {
  if (!Number.isFinite(lastSentAt) || lastSentAt <= 0) return true;
  if (!Number.isFinite(now)) return false;
  return now - lastSentAt >= threshold;
}

/** inputBatch assembles the request body. `frame` is the page viewport from the
 *  frames; without it the server measures the page itself. */
export function inputBatch(
  session: string,
  box: { width: number; height: number },
  frame: { width: number; height: number } | null,
  actions: BrowserInputAction[],
  pageID?: string,
): BrowserInputBatch | null {
  if (!session || actions.length === 0) return null;
  if (!(box.width > 0) || !(box.height > 0)) return null;
  const batch: BrowserInputBatch = {
    session,
    box: { width: Math.round(box.width), height: Math.round(box.height) },
    actions: actions.slice(0, MAX_ACTIONS_PER_BATCH),
  };
  if (pageID) batch.page_id = pageID;
  if (frame && frame.width > 0 && frame.height > 0) {
    batch.frame = { width: frame.width, height: frame.height };
  }
  return batch;
}
