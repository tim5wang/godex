import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  MAX_ACTIONS_PER_BATCH,
  type BrowserInputAction,
  type InputPump,
  createInputPump,
  enqueueInputActions,
  isMergeableScroll,
} from "./browserInput";

// The two rules pinned here are the two halves of the reported "scroll one notch,
// then it keeps stuttering for ten seconds" bug, and they are only useful TOGETHER:
//
//   - coalescing alone still stacks one request per slow round trip on a bad link;
//   - backpressure alone still leaves dozens of redundant scrolls queued.
//
// So both are asserted, plus the correctness that must survive them: nothing is
// dropped and nothing is reordered (a reordered drag is a wrong-place click).

const scroll = (x: number, y: number, dy: number): BrowserInputAction => ({ type: "scroll", x, y, delta_x: 0, delta_y: dy });

describe("scroll coalescing", () => {
  it("sums consecutive scrolls at the same pointer into one action", () => {
    // A wheel flick is dozens of events; only the final offset is meaningful.
    const merged = enqueueInputActions([], [scroll(320, 200, 120), scroll(320, 200, 120), scroll(320, 200, 120)]);
    expect(merged).toEqual([scroll(320, 200, 360)]);
  });

  it("does not merge across a different pointer position", () => {
    // The wheel goes to whatever is UNDER the cursor, so a scroll somewhere else is
    // a different gesture: summing them would scroll the wrong pane.
    const merged = enqueueInputActions([], [scroll(320, 200, 120), scroll(10, 10, 120)]);
    expect(merged).toHaveLength(2);
  });

  it("does not merge a scroll into a non-scroll action", () => {
    const press: BrowserInputAction = { type: "down", x: 320, y: 200, button: "left", click_count: 1 };
    const merged = enqueueInputActions([press], [scroll(320, 200, 120)]);
    expect(merged).toEqual([press, scroll(320, 200, 120)]);
  });

  it("keeps a click and a drag in order, and never folds them together", () => {
    // down → move → up is a drag; a merged/sorted queue would click at the wrong
    // place instead.
    const actions: BrowserInputAction[] = [
      { type: "down", x: 10, y: 10, button: "left", click_count: 1 },
      { type: "move", x: 40, y: 40 },
      { type: "up", x: 80, y: 80, button: "left", click_count: 1 },
    ];
    expect(enqueueInputActions([], actions)).toEqual(actions);
  });

  it("keeps down/up pairs of a double click intact", () => {
    const actions: BrowserInputAction[] = [
      { type: "down", x: 5, y: 5, button: "left", click_count: 1 },
      { type: "up", x: 5, y: 5, button: "left", click_count: 1 },
      { type: "down", x: 5, y: 5, button: "left", click_count: 2 },
      { type: "up", x: 5, y: 5, button: "left", click_count: 2 },
    ];
    expect(enqueueInputActions([], actions)).toEqual(actions);
  });

  it("recognizes only same-point scroll pairs as mergeable", () => {
    expect(isMergeableScroll(scroll(1, 2, 3), scroll(1, 2, 3))).toBe(true);
    expect(isMergeableScroll(scroll(1, 2, 3), scroll(1, 2.5, 3))).toBe(false);
    expect(isMergeableScroll(undefined, scroll(1, 2, 3))).toBe(false);
    expect(isMergeableScroll(scroll(1, 2, 3), { type: "key", key: "Enter" })).toBe(false);
  });
});

// ---- pump ------------------------------------------------------------------

type SendCall = BrowserInputAction[];

/** A hand-driven harness: the pump's timers and transport are fully controlled, so
 *  an in-flight window can be held open for as long as the assertions need. */
function newHarness() {
  const sends: SendCall[] = [];
  const settled: Array<{ resolve: () => void; reject: (err: unknown) => void }> = [];
  const timers = new Map<number, { fn: () => void; ms: number }>();
  let nextTimer = 1;
  const errors: unknown[] = [];
  let sentCount = 0;

  const pump: InputPump = createInputPump({
    send: (actions) => {
      sends.push(actions);
      return new Promise<void>((resolve, reject) => {
        settled.push({ resolve, reject });
      });
    },
    setTimer: (fn, ms) => {
      const handle = nextTimer++;
      timers.set(handle, { fn, ms });
      return handle;
    },
    clearTimer: (handle) => {
      timers.delete(handle);
    },
    onSent: () => {
      sentCount += 1;
    },
    onError: (err) => {
      errors.push(err);
    },
  });

  return {
    pump,
    sends,
    errors,
    sentCount: () => sentCount,
    timers,
    /** Run every scheduled timer (the pump's flush window). */
    fireTimers: () => {
      for (const [, timer] of [...timers]) {
        timers.delete(timer as unknown as number);
        timer.fn();
      }
      timers.clear();
    },
    resolveLast: () => settled[settled.length - 1]?.resolve(),
    rejectLast: (err: unknown) => settled[settled.length - 1]?.reject(err),
  };
}

/** Drain the promise chain inside the pump (send → settle callback). */
async function settle() {
  for (let i = 0; i < 6; i += 1) {
    await Promise.resolve();
  }
}

describe("input pump: in-flight backpressure", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it("sends one request and holds the next until the first settles", async () => {
    const h = newHarness();
    h.pump.enqueue([scroll(10, 10, 100)]);
    h.pump.flush();
    await settle();
    expect(h.sends).toHaveLength(1);
    expect(h.pump.inFlight()).toBe(true);

    // A second gesture arrives while the first request is still out. It must NOT
    // produce a second concurrent request...
    h.pump.enqueue([{ type: "key", key: "Enter" }]);
    h.pump.flush();
    await settle();
    expect(h.sends).toHaveLength(1);
    // ...and it must not be dropped either.
    expect(h.pump.pending()).toEqual([{ type: "key", key: "Enter" }]);

    // When the first settles, the queued actions go out as the next batch.
    h.resolveLast();
    await settle();
    expect(h.pump.inFlight()).toBe(false);
    h.fireTimers();
    await settle();
    expect(h.sends).toHaveLength(2);
    expect(h.sends[1]).toEqual([{ type: "key", key: "Enter" }]);
  });

  it("accumulates a burst into ONE next batch instead of one request per event", async () => {
    const h = newHarness();
    h.pump.enqueue([scroll(10, 10, 100)]);
    h.pump.flush();
    await settle();
    expect(h.sends).toHaveLength(1);

    // Twenty wheel events while the first request is still out.
    for (let i = 0; i < 20; i += 1) {
      h.pump.enqueue([scroll(10, 10, 10)]);
    }
    await settle();
    expect(h.sends).toHaveLength(1);
    // Coalesced to a single action, not twenty.
    expect(h.pump.pending()).toEqual([scroll(10, 10, 200)]);

    h.resolveLast();
    await settle();
    h.fireTimers();
    await settle();
    expect(h.sends).toHaveLength(2);
    expect(h.sends[1]).toEqual([scroll(10, 10, 200)]);
  });

  it("never loses a drag's order while a request is in flight", async () => {
    const h = newHarness();
    h.pump.enqueue([scroll(10, 10, 100)]);
    h.pump.flush();
    await settle();

    const drag: BrowserInputAction[] = [
      { type: "down", x: 10, y: 10, button: "left", click_count: 1 },
      { type: "move", x: 30, y: 30 },
      { type: "move", x: 60, y: 60 },
      { type: "up", x: 60, y: 60, button: "left", click_count: 1 },
    ];
    for (const action of drag) {
      h.pump.enqueue([action]);
    }
    h.resolveLast();
    await settle();
    h.fireTimers();
    await settle();
    expect(h.sends[1]).toEqual(drag);
  });

  it("keeps sending after a failed batch instead of wedging the channel", async () => {
    const h = newHarness();
    h.pump.enqueue([{ type: "key", key: "a" }]);
    h.pump.flush();
    await settle();
    h.pump.enqueue([{ type: "key", key: "b" }]);
    h.rejectLast(new Error("network down"));
    await settle();
    expect(h.errors).toHaveLength(1);
    expect(h.pump.inFlight()).toBe(false);
    h.fireTimers();
    await settle();
    expect(h.sends[1]).toEqual([{ type: "key", key: "b" }]);
  });

  it("caps one batch at the server's limit and keeps the remainder", async () => {
    const h = newHarness();
    const actions: BrowserInputAction[] = Array.from({ length: MAX_ACTIONS_PER_BATCH + 3 }, () => ({
      type: "move" as const,
      x: 1,
      y: 1,
    }));
    h.pump.enqueue(actions);
    await settle();
    // A full queue flushes at once (no waiting out the window).
    expect(h.sends).toHaveLength(1);
    expect(h.sends[0]).toHaveLength(MAX_ACTIONS_PER_BATCH);
    h.resolveLast();
    await settle();
    h.fireTimers();
    await settle();
    expect(h.sends[1]).toHaveLength(3);
  });

  it("drops the queue on reset (handing the page back)", () => {
    const h = newHarness();
    h.pump.enqueue([scroll(10, 10, 100), { type: "key", key: "a" }]);
    h.pump.reset();
    expect(h.pump.pending()).toEqual([]);
    // The pending flush timer is cancelled too, so nothing goes out afterwards.
    h.fireTimers();
    expect(h.sends).toHaveLength(0);
  });

  it("schedules at most one flush window for a burst", () => {
    const h = newHarness();
    h.pump.enqueue([{ type: "move", x: 1, y: 1 }]);
    h.pump.enqueue([{ type: "move", x: 2, y: 2 }]);
    h.pump.enqueue([{ type: "move", x: 3, y: 3 }]);
    expect(h.timers.size).toBe(1);
  });
});
