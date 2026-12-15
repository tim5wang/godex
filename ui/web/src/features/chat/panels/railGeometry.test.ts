import { describe, expect, it } from "vitest";
import {
  RAIL_BAR_PITCH,
  RAIL_MARK_MAX_WIDTH,
  RAIL_MARK_MIN_WIDTH,
  RAIL_MARK_PITCH,
  RAIL_WAVE_RADIUS,
  activeSlot,
  excerpt,
  foldPlan,
  markIndent,
  markWidth,
  nearestMark,
  railSlots,
  turnAtScrollTop,
  waveWeight,
} from "./railGeometry";

describe("waveWeight", () => {
  it("peaks at the pointer and falls to nothing at the radius", () => {
    expect(waveWeight(5, 5)).toBe(1);
    expect(waveWeight(5 + RAIL_WAVE_RADIUS, 5)).toBe(0);
    // Half a radius out the raised cosine is exactly halfway.
    expect(waveWeight(3, 5, 4)).toBeCloseTo(0.5, 10);
  });

  it("is symmetric, so the bump travels instead of brushing", () => {
    expect(waveWeight(7, 5)).toBeCloseTo(waveWeight(3, 5), 10);
  });

  it("is flat when the pointer is off the rail", () => {
    expect(waveWeight(0, -1)).toBe(0);
    expect(waveWeight(9, 5)).toBe(0);
  });
});

describe("markWidth / markIndent", () => {
  it("never leaves the declared range", () => {
    for (let index = 0; index < 20; index += 1) {
      const width = markWidth(index, 6);
      expect(width).toBeGreaterThanOrEqual(RAIL_MARK_MIN_WIDTH);
      expect(width).toBeLessThanOrEqual(RAIL_MARK_MAX_WIDTH);
    }
  });

  it("widens the mark under the pointer and leaves distant ones slim", () => {
    expect(markWidth(6, 6)).toBe(RAIL_MARK_MAX_WIDTH);
    expect(markWidth(0, 6)).toBe(RAIL_MARK_MIN_WIDTH);
    expect(markIndent(6, 6)).toBeGreaterThan(0);
    expect(markIndent(0, 6)).toBe(0);
  });
});

describe("foldPlan", () => {
  it("leaves a short conversation every own mark", () => {
    const plan = foldPlan(5, 168);
    expect(plan).toEqual({ size: 1, bars: 0 });
    expect(railSlots(5, plan)).toHaveLength(5);
  });

  it("folds a long one until it fits the room", () => {
    const room = 168;
    const plan = foldPlan(80, room);
    const height = (80 - plan.bars * plan.size) * RAIL_MARK_PITCH + plan.bars * RAIL_BAR_PITCH;
    expect(height).toBeLessThanOrEqual(room);
    expect(plan.size).toBeGreaterThan(1);
  });

  it("keeps the newest turns unfolded — that is where a reader returns to", () => {
    const plan = foldPlan(80, 168);
    const slots = railSlots(80, plan);
    const last = slots[slots.length - 1];
    expect(last).toEqual({ start: 79, end: 79 });
    // ...and the first ones folded, counted from the start.
    expect(slots[0].start).toBe(0);
    expect(slots[0].end).toBeGreaterThan(0);
  });

  it("covers every turn exactly once", () => {
    const slots = railSlots(57, foldPlan(57, 168));
    const covered: number[] = [];
    for (const slot of slots) {
      for (let index = slot.start; index <= slot.end; index += 1) {
        covered.push(index);
      }
    }
    expect(covered).toEqual(Array.from({ length: 57 }, (_, index) => index));
  });

  it("is stable as a conversation streams: a new turn rarely reshapes the bars", () => {
    const before = foldPlan(60, 168);
    const after = foldPlan(61, 168);
    // Either identical, or the bars only grew by one — never a wholesale refold.
    expect(after.size).toBe(before.size);
    expect(after.bars - before.bars).toBeLessThanOrEqual(1);
  });
});

describe("activeSlot", () => {
  const slots = [
    { start: 0, end: 2 },
    { start: 3, end: 3 },
  ];

  it("finds the slot holding the visible turn", () => {
    expect(activeSlot(slots, 1)).toBe(0);
    expect(activeSlot(slots, 3)).toBe(1);
  });

  it("reports nothing when no turn is visible", () => {
    expect(activeSlot(slots, -1)).toBe(-1);
    expect(activeSlot(slots, 9)).toBe(-1);
  });
});

describe("turnAtScrollTop", () => {
  const tops = [0, 100, 240, 500];

  it("picks the last turn whose top has passed the visible top", () => {
    expect(turnAtScrollTop(tops, 0)).toBe(0);
    expect(turnAtScrollTop(tops, 120)).toBe(1);
    expect(turnAtScrollTop(tops, 600)).toBe(3);
  });

  it("clamps above the first turn rather than going negative", () => {
    expect(turnAtScrollTop(tops, -50)).toBe(0);
  });

  it("follows the newest turn when the view is pinned to the bottom", () => {
    expect(turnAtScrollTop(tops, 0, true)).toBe(3);
  });

  it("reports nothing for an empty transcript", () => {
    expect(turnAtScrollTop([], 0)).toBe(-1);
  });
});

describe("nearestMark", () => {
  it("matches the centre closest to the pointer", () => {
    expect(nearestMark([10, 30, 60], 32)).toBe(1);
    expect(nearestMark([10, 30, 60], 59)).toBe(2);
  });

  it("reports nothing when the rail has no marks", () => {
    expect(nearestMark([], 20)).toBe(-1);
  });
});

describe("excerpt", () => {
  it("collapses whitespace so a preview is one line", () => {
    expect(excerpt("  one\n\ntwo\tthree  ")).toBe("one two three");
  });

  it("cuts with an ellipsis instead of silently", () => {
    const cut = excerpt("abcdefghij", 5);
    expect(cut).toBe("abcd…");
    expect(cut).toHaveLength(5);
  });
});
