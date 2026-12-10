import { describe, expect, it } from "vitest";
import {
  HOVER_THROTTLE_MS,
  INPUT_FLUSH_MS,
  MAX_ACTIONS_PER_BATCH,
  boxLocalPoint,
  clickActions,
  inputBatch,
  isHoverDue,
  keyActions,
  moveActions,
  normalizeWheelDelta,
  pointerButton,
  pressActions,
  wheelActions,
} from "./browserInput";

// The manual-input channel has two silent failure modes, and both are pinned here:
// a coordinate that is off by the scaling factor (clicks land elsewhere) and a
// keystroke that is forwarded when it cannot be reproduced (a Cmd+A that types "a",
// an IME composition that inserts garbage).

const rect = { left: 100, top: 50, width: 640, height: 400 };

describe("boxLocalPoint", () => {
  it("converts a viewport position into a position inside the picture", () => {
    expect(boxLocalPoint(rect, 100, 50)).toEqual({ x: 0, y: 0 });
    expect(boxLocalPoint(rect, 420, 250)).toEqual({ x: 320, y: 200 });
    expect(boxLocalPoint(rect, 740, 450)).toEqual({ x: 640, y: 400 });
  });

  it("refuses points outside the picture instead of clamping them", () => {
    // Clamping would turn "released over the toolbar" into "clicked the page's
    // corner", which is exactly the accidental click this channel must not make.
    expect(boxLocalPoint(rect, 99, 250)).toBeNull();
    expect(boxLocalPoint(rect, 420, 49)).toBeNull();
    expect(boxLocalPoint(rect, 741, 250)).toBeNull();
    expect(boxLocalPoint(rect, 420, 451)).toBeNull();
  });

  it("refuses a degenerate box or a non-finite pointer", () => {
    expect(boxLocalPoint({ left: 0, top: 0, width: 0, height: 400 }, 0, 0)).toBeNull();
    expect(boxLocalPoint(rect, Number.NaN, 250)).toBeNull();
  });
});

describe("clickActions", () => {
  it("sends the box-local point and the button, letting the server scale it", () => {
    expect(clickActions(rect, 420, 250)).toEqual([{ type: "click", x: 320, y: 200, button: "left", click_count: 1 }]);
    expect(clickActions(rect, 420, 250, "right")).toEqual([
      { type: "click", x: 320, y: 200, button: "right", click_count: 1 },
    ]);
  });

  it("drops a click outside the picture", () => {
    expect(clickActions(rect, 0, 0)).toBeNull();
  });

  it("carries the event's click count so dblclick fires natively", () => {
    // Chromium derives `dblclick` from a press reporting clickCount 2, so the
    // second press of a double click must carry the browser's own detail value.
    expect(clickActions(rect, 420, 250, "left", 2)?.[0].click_count).toBe(2);
  });

  it("clamps an out-of-range click count", () => {
    expect(clickActions(rect, 420, 250, "left", 0)?.[0].click_count).toBe(1);
    expect(clickActions(rect, 420, 250, "left", 99)?.[0].click_count).toBe(3);
    expect(clickActions(rect, 420, 250, "left", Number.NaN)?.[0].click_count).toBe(1);
  });
});

describe("pressActions", () => {
  it("sends the halves of a press at their own positions", () => {
    // Down and up at DIFFERENT points is what makes a drag: a whole `click` action
    // would collapse the gesture into one point.
    expect(pressActions("down", rect, 110, 60)).toEqual([{ type: "down", x: 10, y: 10, button: "left", click_count: 1 }]);
    expect(pressActions("up", rect, 730, 440)).toEqual([{ type: "up", x: 630, y: 390, button: "left", click_count: 1 }]);
  });

  it("drops a half that lands outside the picture", () => {
    expect(pressActions("up", rect, 0, 0)).toBeNull();
  });
});

describe("pointerButton", () => {
  it("maps the DOM button index to the wire name", () => {
    expect(pointerButton(0)).toBe("left");
    expect(pointerButton(1)).toBe("middle");
    expect(pointerButton(2)).toBe("right");
  });

  it("drops the thumb buttons the channel does not support", () => {
    expect(pointerButton(3)).toBeNull();
    expect(pointerButton(4)).toBeNull();
  });
});

describe("moveActions", () => {
  it("sends hover coordinates inside the picture and nothing outside it", () => {
    expect(moveActions(rect, 420, 250)).toEqual([{ type: "move", x: 320, y: 200 }]);
    expect(moveActions(rect, 10, 10)).toEqual([]);
  });
});

describe("hover throttling", () => {
  it("allows the first move and then only one per window", () => {
    expect(isHoverDue(0, 1000)).toBe(true);
    expect(isHoverDue(1000, 1030)).toBe(false);
    expect(isHoverDue(1000, 1075)).toBe(true);
  });

  it("keeps the window in the 50-100ms range", () => {
    // Too small floods the CDP bus; too large makes the cursor look stuck.
    expect(HOVER_THROTTLE_MS).toBeGreaterThanOrEqual(50);
    expect(HOVER_THROTTLE_MS).toBeLessThanOrEqual(100);
  });
});

describe("wheel", () => {
  it("passes pixel deltas through and converts line/page modes", () => {
    expect(normalizeWheelDelta(120, 0)).toBe(120);
    // A classic mouse wheel reports LINES: 3 lines must not become 3 pixels.
    expect(normalizeWheelDelta(3, 1)).toBe(48);
    expect(normalizeWheelDelta(1, 2)).toBe(800);
    expect(normalizeWheelDelta(Number.NaN, 0)).toBe(0);
  });

  it("parks the wheel at the pointer so inner panes scroll", () => {
    expect(wheelActions(rect, 420, 250, 0, 120)).toEqual([
      { type: "scroll", x: 320, y: 200, delta_x: 0, delta_y: 120 },
    ]);
  });

  it("drops a zero-delta or out-of-picture wheel", () => {
    expect(wheelActions(rect, 420, 250, 0, 0)).toEqual([]);
    expect(wheelActions(rect, 0, 0, 0, 120)).toEqual([]);
  });
});

describe("keyActions", () => {
  it("forwards the named keys the page needs", () => {
    expect(keyActions({ key: "Enter" })).toEqual([{ type: "key", key: "Enter" }]);
    expect(keyActions({ key: "Escape" })).toEqual([{ type: "key", key: "Escape" }]);
    expect(keyActions({ key: "Backspace" })).toEqual([{ type: "key", key: "Backspace" }]);
    expect(keyActions({ key: "ArrowDown" })).toEqual([{ type: "key", key: "ArrowDown" }]);
    // The space bar arrives as " "; the wire format names it.
    expect(keyActions({ key: " " })).toEqual([{ type: "key", key: "Space" }]);
  });

  it("forwards printable ASCII", () => {
    expect(keyActions({ key: "a" })).toEqual([{ type: "key", key: "a" }]);
    expect(keyActions({ key: "?" })).toEqual([{ type: "key", key: "?" }]);
  });

  it("drops modifier combos instead of typing the bare letter", () => {
    // Without modifier support, sending "a" for Cmd+A would INSERT an "a" into the
    // page — a destructive substitute for "select all".
    expect(keyActions({ key: "a", metaKey: true })).toBeNull();
    expect(keyActions({ key: "a", ctrlKey: true })).toBeNull();
    expect(keyActions({ key: "a", altKey: true })).toBeNull();
  });

  it("drops IME and unidentified keys", () => {
    // Chinese/Japanese/Korean composition needs compositionstart/end support that
    // this channel does not have; guessing would insert wrong text.
    expect(keyActions({ key: "中" })).toBeNull();
    expect(keyActions({ key: "あ" })).toBeNull();
    expect(keyActions({ key: "🚀" })).toBeNull();
    expect(keyActions({ key: "Process" })).toBeNull();
    expect(keyActions({ key: "Unidentified" })).toBeNull();
    expect(keyActions({ key: "Dead" })).toBeNull();
    expect(keyActions({ key: "a", isComposing: true })).toBeNull();
    expect(keyActions({ key: "" })).toBeNull();
  });

  it("drops function keys the server does not accept", () => {
    expect(keyActions({ key: "F13" })).toBeNull();
  });
});

describe("inputBatch", () => {
  it("carries the session, box, page viewport and actions", () => {
    const batch = inputBatch("session-1", { width: 640, height: 400 }, { width: 1280, height: 800 }, [
      { type: "click", x: 10, y: 10 },
    ], "p1");
    expect(batch).toEqual({
      session: "session-1",
      page_id: "p1",
      box: { width: 640, height: 400 },
      frame: { width: 1280, height: 800 },
      actions: [{ type: "click", x: 10, y: 10 }],
    });
  });

  it("omits an unknown page viewport so the server measures it", () => {
    const batch = inputBatch("session-1", { width: 640, height: 400 }, null, [{ type: "key", key: "Tab" }]);
    expect(batch?.frame).toBeUndefined();
    expect(batch?.page_id).toBeUndefined();
  });

  it("refuses an empty batch or a degenerate box", () => {
    // A request with no actions is pure overhead, and a zero box would make the
    // server's scaling undefined.
    expect(inputBatch("session-1", { width: 640, height: 400 }, null, [])).toBeNull();
    expect(inputBatch("session-1", { width: 0, height: 400 }, null, [{ type: "key", key: "Tab" }])).toBeNull();
    expect(inputBatch("", { width: 640, height: 400 }, null, [{ type: "key", key: "Tab" }])).toBeNull();
  });

  it("caps the action list at the server's batch limit", () => {
    const actions = Array.from({ length: MAX_ACTIONS_PER_BATCH + 5 }, () => ({ type: "move" as const, x: 1, y: 1 }));
    const batch = inputBatch("session-1", { width: 640, height: 400 }, null, actions);
    expect(batch?.actions).toHaveLength(MAX_ACTIONS_PER_BATCH);
  });

  it("coalesces bursts faster than a gesture", () => {
    // Pointer gestures arrive as several events; the flush window must be short
    // enough that a click still feels immediate.
    expect(INPUT_FLUSH_MS).toBeGreaterThan(0);
    expect(INPUT_FLUSH_MS).toBeLessThanOrEqual(80);
  });
});
