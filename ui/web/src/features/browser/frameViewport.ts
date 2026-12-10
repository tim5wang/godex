/**
 * Frame-stream viewport negotiation (Browser panel P1).
 *
 * The panel used to be a fixed-size picture: the backend encoded at 640px/q70 and
 * the <img> letterboxed it with `object-fit: contain`, so a narrow dock and a
 * fullscreen window looked identical — a thumbnail in both cases. Display size is
 * a CLIENT fact, so the client has to say it: this module builds the announcement
 * (query params at connect time, `{type:"viewport"}` messages afterwards) and the
 * geometry used to lay the picture out without black bars.
 *
 * Backend contract (internal/tools/browser_frames.go, routes_browser_frames.go):
 *   - connect: GB/browser/frames?session=..&width=<cssPx>&height=<cssPx>
 *   - update:  {"type":"viewport","width":<cssPx>,"height":<cssPx>}
 *   - frames carry the page's REAL viewport width/height in CSS pixels (never the
 *     downsampled JPEG size), so `fitFrameBox` keeps the true aspect ratio.
 */

/** Debounce applied to container size changes before announcing them.
 *
 * Every announcement can relayout the page (responsive CSS re-evaluates), so a
 * drag of the dock edge must not fire one per pixel. 250ms sits inside the
 * 200–300ms range the panel needs: fast enough to feel immediate on a fullscreen
 * toggle, slow enough that a drag collapses into one message.
 */
export const VIEWPORT_DEBOUNCE_MS = 250;

/** Smallest box worth announcing; below this the panel is collapsed/animating. */
const MIN_VIEWPORT = 120;

export type BoxSize = { width: number; height: number };

/** viewportMessage builds the WS uplink payload for a container size.
 *  Returns null for sizes that cannot describe a real surface (0/NaN during a
 *  CSS transition, collapsed dock), so the caller stays silent instead of
 *  relaying a degenerate viewport to the page. */
export function viewportMessage(width: number, height: number): { type: "viewport"; width: number; height: number } | null {
  const w = Math.round(width);
  const h = Math.round(height);
  if (!Number.isFinite(w) || !Number.isFinite(h)) return null;
  if (w < MIN_VIEWPORT || h < MIN_VIEWPORT) return null;
  return { type: "viewport", width: w, height: h };
}

/** viewportQueryParams returns the initial display size as query params.
 *  Sent on connect so the FIRST frame already has the right layout/tier, instead
 *  of one wrong-sized frame followed by a correction. */
export function viewportQueryParams(width: number, height: number): Record<string, string> {
  const msg = viewportMessage(width, height);
  if (!msg) return {};
  return { width: String(msg.width), height: String(msg.height) };
}

/**
 * fitFrameBox computes the on-screen box for one frame inside a container.
 *
 * The result has the FRAME's aspect ratio and is scaled to touch the container on
 * at least one axis, so `contain` inside it has nothing left to letterbox — the
 * behaviour the user asked for ("not a tiny thumbnail, but matching the window").
 * Unknown sizes (before the first frame, or an old backend that omits
 * width/height) fall back to filling the container.
 */
export function fitFrameBox(container: BoxSize | null, frame: BoxSize | null): { width: number | string; height: number | string } {
  if (!container || !frame) {
    return { width: "100%", height: "100%" };
  }
  if (container.width <= 0 || container.height <= 0 || frame.width <= 0 || frame.height <= 0) {
    return { width: "100%", height: "100%" };
  }
  const scale = Math.min(container.width / frame.width, container.height / frame.height);
  return {
    width: Math.max(1, Math.floor(frame.width * scale)),
    height: Math.max(1, Math.floor(frame.height * scale)),
  };
}
