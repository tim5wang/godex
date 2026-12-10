import { describe, expect, it } from "vitest";
import { VIEWPORT_DEBOUNCE_MS, fitFrameBox, viewportMessage, viewportQueryParams } from "./frameViewport";

// The Browser panel's P1 contract is "the picture follows the display": the client
// announces its container size, and the backend re-tiers resolution/frame rate and
// sets the page viewport. These tests pin the two things that silently break that:
// relaying a degenerate size (relayouts the page into a sliver) and laying the
// picture out without the frame's aspect ratio (the thumbnail-with-black-bars bug).

describe("frameViewport negotiation payloads", () => {
  it("rounds a settled container size into an announcement", () => {
    expect(viewportMessage(640.4, 480.6)).toEqual({ type: "viewport", width: 640, height: 481 });
  });

  it("stays silent for sizes that cannot describe a surface", () => {
    // 0/NaN happen during a CSS transition or a collapsed dock; sending them would
    // relayout the page at a size the user never sees.
    expect(viewportMessage(0, 0)).toBeNull();
    expect(viewportMessage(Number.NaN, 400)).toBeNull();
    expect(viewportMessage(80, 400)).toBeNull();
  });

  it("sends the initial size as query params so the FIRST frame is already correct", () => {
    expect(viewportQueryParams(1280, 800)).toEqual({ width: "1280", height: "800" });
    // Degenerate: no params at all, so the backend keeps its default viewport
    // instead of parsing an empty/zero size.
    expect(viewportQueryParams(0, 0)).toEqual({});
  });

  it("debounces resizes instead of announcing every pixel", () => {
    // A drag of the dock edge must collapse into one announcement; the panel sends
    // container size only after this quiet period.
    expect(VIEWPORT_DEBOUNCE_MS).toBeGreaterThanOrEqual(200);
    expect(VIEWPORT_DEBOUNCE_MS).toBeLessThanOrEqual(300);
  });
});

describe("fitFrameBox", () => {
  it("keeps the frame's aspect ratio and fills the limiting axis", () => {
    // A 1280x800 page in a 640x800 dock: the picture is 640x400, not a 640x800
    // letterboxed box — this is the "no more tiny thumbnail with black bars" case.
    const box = fitFrameBox({ width: 640, height: 800 }, { width: 1280, height: 800 });
    expect(box).toEqual({ width: 640, height: 400 });
  });

  it("never exceeds the container on either axis", () => {
    const box = fitFrameBox({ width: 500, height: 300 }, { width: 800, height: 1200 });
    expect(Number(box.width)).toBeLessThanOrEqual(500);
    expect(Number(box.height)).toBeLessThanOrEqual(300);
    // Portrait page in a landscape box: height is the limiting axis.
    expect(box.height).toBe(300);
  });

  it("falls back to filling the container before the first frame", () => {
    // Old backends omit width/height; those frames must still render (as before)
    // rather than collapsing to a zero-size box.
    expect(fitFrameBox(null, null)).toEqual({ width: "100%", height: "100%" });
    expect(fitFrameBox({ width: 400, height: 300 }, null)).toEqual({ width: "100%", height: "100%" });
    expect(fitFrameBox(null, { width: 1280, height: 800 })).toEqual({ width: "100%", height: "100%" });
  });

  it("treats a zero-sized frame as unknown", () => {
    expect(fitFrameBox({ width: 400, height: 300 }, { width: 0, height: 0 })).toEqual({ width: "100%", height: "100%" });
  });
});
