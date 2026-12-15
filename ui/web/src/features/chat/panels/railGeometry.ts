/**
 * Pure geometry and text helpers for the chat turn rail (the wavy column hugging
 * the left edge of the transcript).
 *
 * Kept out of the component so the wave shape, the fold plan and the excerpt
 * rules can be unit-tested without a DOM or a renderer: the rail's own value is
 * exactly the arithmetic deciding which mark is where and how tall the bump is,
 * and that is the part that silently rots when it is only exercised by hand.
 *
 * The measure names ARE the CSS contract: RAIL_MARK_PITCH / RAIL_BAR_PITCH are
 * the heights the stylesheet uses for a dot and for a folded run.
 */

/** Height of one single-turn mark, in px. Mirrors `.chat-timeline-mark`. */
export const RAIL_MARK_PITCH = 11;
/** Height of one folded-run bar, in px. Mirrors `.chat-timeline-mark[data-group]`. */
export const RAIL_BAR_PITCH = 16;
/** Slimmest a mark gets when the pointer is far away. */
export const RAIL_MARK_MIN_WIDTH = 11;
/** Widest a mark gets at the crest of the wave. */
export const RAIL_MARK_MAX_WIDTH = 27;
/** How many marks on either side the wave reaches. */
export const RAIL_WAVE_RADIUS = 4;
/** The wave's crest leans this far toward the transcript, in px. */
export const RAIL_MARK_LEAN = 6;

/**
 * How strongly a mark is lifted by the wave, 0 (flat) .. 1 (crest).
 *
 * A raised cosine rather than a gaussian: it reaches exactly 0 at the radius so
 * a mark at the edge of the wave is not displaced at all, which keeps the column
 * from twitching as the pointer travels. Symmetric in distance, so the bump looks
 * like one wave travelling with the pointer instead of a one-sided brush.
 */
export function waveWeight(index: number, focus: number, radius = RAIL_WAVE_RADIUS): number {
  if (focus < 0 || radius <= 0) {
    return 0;
  }
  const distance = Math.abs(index - focus);
  if (distance >= radius) {
    return 0;
  }
  return 0.5 * (1 + Math.cos((Math.PI * distance) / radius));
}

/** Pixel width of a mark under the wave. */
export function markWidth(index: number, focus: number, radius = RAIL_WAVE_RADIUS): number {
  const weight = waveWeight(index, focus, radius);
  const width = RAIL_MARK_MIN_WIDTH + (RAIL_MARK_MAX_WIDTH - RAIL_MARK_MIN_WIDTH) * weight;
  return Math.round(width);
}

/**
 * Horizontal push of a mark under the wave, in px. The crest leans toward the
 * transcript: with the width change this reads as a crest rolling down the
 * column rather than a set of bars being resized.
 */
export function markIndent(index: number, focus: number, radius = RAIL_WAVE_RADIUS): number {
  return Math.round(RAIL_MARK_LEAN * waveWeight(index, focus, radius));
}

/**
 * The mark nearest a vertical position, given the centre of each mark.
 *
 * Linear rather than binary: the column holds at most a dozen marks (see
 * `foldPlan`), so a scan is both faster than the setup a search needs and the
 * only version that cannot be wrong about a mark list that just changed.
 */
export function nearestMark(centers: number[], position: number): number {
  if (centers.length === 0) {
    return -1;
  }
  let best = 0;
  let bestDistance = Math.abs(centers[0] - position);
  for (let index = 1; index < centers.length; index += 1) {
    const distance = Math.abs(centers[index] - position);
    if (distance < bestDistance) {
      bestDistance = distance;
      best = index;
    }
  }
  return best;
}

export interface RailFoldPlan {
  /** How many turns one leading bar stands for (1 = no folding). */
  size: number;
  /** How many leading bars there are. */
  bars: number;
}

/**
 * When every turn cannot have its own mark, the earliest turns fold into bars of
 * equal size and the latest keep their own marks.
 *
 * Counted from the first turn on purpose: a new turn then rarely re-shapes the
 * bars, so marks do not jump under the pointer while a conversation streams. The
 * tail stays unfolded because that is where a reader is and where they go back to.
 */
export function foldPlan(count: number, room: number): RailFoldPlan {
  if (count <= 0) {
    return { size: 1, bars: 0 };
  }
  if (count * RAIL_MARK_PITCH <= room) {
    return { size: 1, bars: 0 };
  }
  for (let size = 2; size < count; size += 1) {
    for (let bars = 1; bars * size <= count - 2; bars += 1) {
      const height = (count - bars * size) * RAIL_MARK_PITCH + bars * RAIL_BAR_PITCH;
      if (height <= room) {
        return { size, bars };
      }
    }
  }
  return { size: 1, bars: 0 };
}

export interface RailSlot {
  /** First turn index this slot stands for. */
  start: number;
  /** Last turn index this slot stands for (=== start for a single mark). */
  end: number;
}

/** Turn the fold plan into the ordered slot list the rail renders. */
export function railSlots(count: number, plan: RailFoldPlan): RailSlot[] {
  const slots: RailSlot[] = [];
  const folded = Math.min(plan.bars * plan.size, count);
  for (let bar = 0; bar < plan.bars; bar += 1) {
    const start = bar * plan.size;
    const end = start + plan.size - 1;
    if (start >= folded) {
      break;
    }
    slots.push({ start, end: Math.min(end, count - 1) });
  }
  for (let index = folded; index < count; index += 1) {
    slots.push({ start: index, end: index });
  }
  return slots;
}

/** Which slot is the reader inside? `-1` when the rail should show nothing. */
export function activeSlot(slots: RailSlot[], activeTurn: number): number {
  if (activeTurn < 0) {
    return -1;
  }
  for (let index = 0; index < slots.length; index += 1) {
    const slot = slots[index];
    if (activeTurn >= slot.start && activeTurn <= slot.end) {
      return index;
    }
  }
  return -1;
}

/** Collapse whitespace and cut to `limit`, with an ellipsis when cut. */
export function excerpt(text: string, limit = 120): string {
  const flat = text.replace(/\s+/g, " ").trim();
  if (flat.length <= limit) {
    return flat;
  }
  return `${flat.slice(0, Math.max(0, limit - 1)).trimEnd()}…`;
}

/**
 * Pick the turn the reader is looking at, given the turn tops and the top of the
 * visible area.
 *
 * Binary search: the transcript can hold hundreds of turns and this runs on every
 * scroll frame and on every streamed chunk, so measuring each turn would put the
 * whole conversation on the critical path of scrolling.
 */
export function turnAtScrollTop(tops: number[], visibleTop: number, atBottom = false): number {
  if (tops.length === 0) {
    return -1;
  }
  if (atBottom) {
    return tops.length - 1;
  }
  let low = 0;
  let high = tops.length;
  while (low < high) {
    const mid = (low + high) >>> 1;
    if (tops[mid] <= visibleTop) {
      low = mid + 1;
    } else {
      high = mid;
    }
  }
  return Math.max(0, low - 1);
}
