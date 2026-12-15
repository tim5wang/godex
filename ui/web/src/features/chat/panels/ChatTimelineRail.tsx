import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type KeyboardEvent as ReactKeyboardEvent, type PointerEvent as ReactPointerEvent, type RefObject } from "react";
import { useI18n } from "../../../i18n";
import {
  activeSlot,
  excerpt,
  foldPlan,
  markIndent,
  markWidth,
  nearestMark,
  railSlots,
  turnAtScrollTop,
} from "./railGeometry";

/**
 * The turn rail: a short column of marks hugging the left edge of the transcript,
 * one per turn, that rolls under the pointer as a wave and previews what it
 * holds.
 *
 * Three rules shape it, and all three are about not fighting the reader:
 *
 *  1. It lives OUTSIDE the transcript's content flow and is positioned in CSS, so
 *     folded work and streamed output cannot move its hit targets: a mark stays
 *     under the pointer while the answer below it grows.
 *  2. It stays short. A column as tall as the window reads as scattered noise; a
 *     short one reads as a single control. Long conversations therefore fold
 *     their earliest turns into bars and keep the newest as dots — the tail is
 *     where a reader is, and where they return to.
 *  3. It never measures the whole transcript. One binary search over the turn
 *     tops per frame, not one rect per turn: this runs on every scroll frame and
 *     every streamed chunk.
 */

interface RailTurn {
  node: HTMLElement;
  /** What the user said (the input side of the turn). */
  text: string;
  /** The opening words of what came back (the output side). */
  answer: string;
}

interface RailSlotView {
  start: number;
  end: number;
}

/** Most height the column may take, in px (see rule 2). */
const RAIL_REACH = 168;
/** Gap kept between the column and the transcript's own edges. */
const RAIL_MARGIN = 12;
/** Delay before a preview closes, so the pointer can travel into it. */
const CLOSE_DELAY = 140;

function flatText(node: Element | null | undefined): string {
  const text = node?.textContent ?? "";
  return text.replace(/\s+/g, " ").trim();
}

/**
 * The bubble's own prose. Tool rows and thinking blocks are deliberately
 * excluded: a preview quoting "Ran bash" would say nothing about the turn.
 *
 * Assistant turns render prose in `.chat-feed-v2-text`, while user turns render it
 * through the plain copy frame — and that frame also carries the turn-id /
 * timestamp meta and the action buttons. Quoting those would put "msg-12 · 23:40"
 * in front of what the person actually asked, so they are stripped before reading.
 */
function bubbleProse(node: HTMLElement): string {
  const prose = node.querySelectorAll<HTMLElement>(".chat-feed-v2-text");
  if (prose.length > 0) {
    return excerpt(Array.from(prose, (element) => flatText(element)).join(" "), 240);
  }
  const frame = node.querySelector<HTMLElement>(".message-copy-frame") ?? node;
  const clone = frame.cloneNode(true) as HTMLElement;
  for (const noise of Array.from(clone.querySelectorAll(".message-action-buttons, .chat-feed-v2-meta, .ant-btn"))) {
    noise.remove();
  }
  return excerpt(flatText(clone), 240);
}

/**
 * Group rendered bubbles into turns: a user bubble opens a turn and everything
 * after it belongs to that turn until the next user bubble. A conversation that
 * opens with assistant output anchors its first turn there rather than dropping
 * it.
 */
export function collectRailTurns(scroller: HTMLElement): RailTurn[] {
  const nodes = Array.from(scroller.querySelectorAll<HTMLElement>(".chat-feed-v2-bubble"));
  const turns: RailTurn[] = [];
  let answerParts: string[] = [];

  const foldAnswer = () => {
    const last = turns[turns.length - 1];
    if (last && answerParts.length > 0) {
      last.answer = excerpt(answerParts.join(" "), 240);
    }
    answerParts = [];
  };

  for (const node of nodes) {
    if (node.classList.contains("chat-feed-v2-bubble-user")) {
      foldAnswer();
      turns.push({ node, text: bubbleProse(node), answer: "" });
      continue;
    }
    if (turns.length === 0) {
      turns.push({ node, text: bubbleProse(node), answer: "" });
      continue;
    }
    const prose = bubbleProse(node);
    if (prose) {
      answerParts.push(prose);
    }
  }
  foldAnswer();
  return turns;
}

export function ChatTimelineRail({ scrollerRef }: { scrollerRef: RefObject<HTMLDivElement | null> }) {
  const { t } = useI18n();
  const [turns, setTurns] = useState<RailTurn[]>([]);
  const [slots, setSlots] = useState<RailSlotView[]>([]);
  const [active, setActive] = useState(-1);
  const [focus, setFocus] = useState(-1);
  const [openSlot, setOpenSlot] = useState(-1);

  const holderRef = useRef<HTMLDivElement | null>(null);
  const railRef = useRef<HTMLDivElement | null>(null);
  const previewRef = useRef<HTMLDivElement | null>(null);
  const centers = useRef<number[]>([]);
  const turnsRef = useRef<RailTurn[]>([]);
  const shapeRef = useRef("");
  const staleRef = useRef(true);
  const frameRef = useRef(0);
  const closeRef = useRef(0);

  /** Cache each mark's centre so a pointer move costs one scan, not N rects. */
  const measure = useCallback(() => {
    const holder = holderRef.current;
    if (!holder) {
      centers.current = [];
      return;
    }
    const holderTop = holder.getBoundingClientRect().top;
    centers.current = Array.from(holder.children, (child) => {
      const rect = child.getBoundingClientRect();
      return rect.top - holderTop + rect.height / 2;
    });
  }, []);

  const update = useCallback(() => {
    frameRef.current = 0;
    const scroller = scrollerRef.current;
    // The transcript is the only prerequisite. The marks holder does NOT exist on
    // the first pass (the rail renders nothing until it has found two turns), so
    // requiring it here would deadlock: no holder -> no scan -> no turns -> the
    // component keeps returning null and the holder is never created.
    if (!scroller) {
      return;
    }

    if (staleRef.current) {
      staleRef.current = false;
      const next = collectRailTurns(scroller);
      const changed =
        next.length !== turnsRef.current.length ||
        next.some((turn, index) => turn.node !== turnsRef.current[index]?.node);
      if (changed) {
        turnsRef.current = next;
        setTurns(next);
      }
    }

    const list = turnsRef.current;
    if (list.length < 2) {
      setActive(-1);
      setSlots((current) => (current.length === 0 ? current : []));
      shapeRef.current = "";
      return;
    }

    const scrollerRect = scroller.getBoundingClientRect();
    const tops = list.map((turn) => turn.node.getBoundingClientRect().top - scrollerRect.top);
    const atBottom = scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop < 2;
    setActive(turnAtScrollTop(tops, 64, atBottom));

    // The budget is the transcript's own height, capped so the column reads as one
    // control rather than a scattered column down the whole window. Measuring the
    // marks holder instead would be circular: folding shrinks the holder, which
    // would then ask for more folding.
    const room = Math.min(RAIL_REACH, scrollerRect.height - RAIL_MARGIN * 2);
    const plan = foldPlan(list.length, room);
    const shape = `${list.length}:${plan.size}:${plan.bars}`;
    // A resize may refold the marks, but never under a pointer that is using them.
    if (shape !== shapeRef.current && openSlot < 0) {
      shapeRef.current = shape;
      setSlots(railSlots(list.length, plan));
      return;
    }
    measure();
  }, [measure, openSlot, scrollerRef]);

  const schedule = useCallback(() => {
    if (frameRef.current) {
      return;
    }
    frameRef.current = requestAnimationFrame(update);
  }, [update]);

  // Re-scan on scroll, resize and any change to the feed (streamed output grows it).
  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller) {
      return;
    }    scroller.addEventListener("scroll", schedule, { passive: true });
    window.addEventListener("resize", schedule);
    const resize = new ResizeObserver(schedule);
    resize.observe(scroller);
    const mutations = new MutationObserver(() => {
      staleRef.current = true;
      schedule();
    });
    mutations.observe(scroller, { childList: true, subtree: true, characterData: true });
    schedule();
    return () => {
      scroller.removeEventListener("scroll", schedule);
      window.removeEventListener("resize", schedule);
      resize.disconnect();
      mutations.disconnect();
      if (frameRef.current) {
        cancelAnimationFrame(frameRef.current);
        frameRef.current = 0;
      }
      window.clearTimeout(closeRef.current);
    };
  }, [schedule, scrollerRef]);

  // Measurements are only meaningful once the marks are in the DOM.
  useEffect(() => {
    measure();
  }, [measure, slots]);

  const keepOpen = useCallback(() => {
    window.clearTimeout(closeRef.current);
  }, []);

  const leaveSoon = useCallback(() => {
    setFocus(-1);
    window.clearTimeout(closeRef.current);
    closeRef.current = window.setTimeout(() => setOpenSlot(-1), CLOSE_DELAY);
  }, []);

  const jump = useCallback(
    (index: number) => {
      const scroller = scrollerRef.current;
      const turn = turnsRef.current[index];
      if (!scroller || !turn) {
        return;
      }
      setOpenSlot(-1);
      const reduce = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
      const delta = turn.node.getBoundingClientRect().top - scroller.getBoundingClientRect().top;
      scroller.scrollTo({ top: scroller.scrollTop + delta - 16, behavior: reduce ? "auto" : "smooth" });
    },
    [scrollerRef],
  );

  const handlePointerMove = useCallback((event: ReactPointerEvent<HTMLDivElement>) => {
    const holder = holderRef.current;
    if (!holder) {
      return;
    }
    const y = event.clientY - holder.getBoundingClientRect().top;
    const index = nearestMark(centers.current, y);
    setFocus((current) => (current === index ? current : index));
  }, []);

  /**
   * Arrow keys walk the marks; Escape dismisses the preview.
   *
   * The rail is a navigation control, so it has to work without a pointer: only
   * the current mark is tabbable (one tab stop, not one per turn), which means
   * the keyboard needs its own way to move between them.
   */
  const handleKeyDown = useCallback((event: ReactKeyboardEvent<HTMLDivElement>) => {
    const buttons = Array.from(holderRef.current?.children ?? []) as HTMLElement[];
    if (buttons.length === 0) {
      return;
    }
    if (event.key === "Escape") {
      setOpenSlot(-1);
      return;
    }
    const index = buttons.indexOf(document.activeElement as HTMLElement);
    let next: number | undefined;
    if (event.key === "ArrowDown") {
      next = Math.min(buttons.length - 1, index + 1);
    } else if (event.key === "ArrowUp") {
      next = Math.max(0, index - 1);
    } else if (event.key === "Home") {
      next = 0;
    } else if (event.key === "End") {
      next = buttons.length - 1;
    }
    if (next === undefined) {
      return;
    }
    event.preventDefault();
    event.stopPropagation();
    buttons[next]?.focus();
  }, []);

  useLayoutEffect(() => {
    const preview = previewRef.current;
    const rail = railRef.current;
    if (!preview || !rail || openSlot < 0) {
      return;
    }
    const mark = rail.querySelector<HTMLElement>('.chat-timeline-mark[data-open="true"]');
    if (!mark) {
      return;
    }
    // Clamp against the rail's own box: a preview for the first or last mark must
    // stay inside the transcript's height rather than being clipped by it.
    const height = preview.offsetHeight;
    const room = rail.clientHeight;
    const wanted = mark.offsetTop + mark.offsetHeight / 2 - height / 2;
    const top = Math.max(8, Math.min(wanted, room - height - 8));
    preview.style.top = `${Math.max(8, top)}px`;
  }, [openSlot, slots]);

  const current = useMemo(() => activeSlot(slots, active), [active, slots]);
  const openTurn = openSlot >= 0 ? slots[openSlot] : undefined;

  if (turns.length < 2) {
    return null;
  }

  return (
    <div
      className="chat-timeline"
      ref={railRef}
      data-testid="chat-timeline"
      role="navigation"
      aria-label={t("chat.timelineRailLabel", undefined, "Conversation turns")}
      onPointerMove={handlePointerMove}
      onPointerEnter={keepOpen}
      onPointerLeave={leaveSoon}
      onKeyDown={handleKeyDown}
    >
      <div className="chat-timeline-marks" ref={holderRef}>
        {slots.map((slot, index) => {
          const group = slot.start !== slot.end;
          const isActive = index === current;
          return (
            <button
              key={`${slot.start}-${slot.end}`}
              type="button"
              className="chat-timeline-mark"
              data-group={group ? "true" : undefined}
              data-active={isActive ? "true" : undefined}
              data-open={index === openSlot ? "true" : undefined}
              data-start={slot.start}
              data-end={slot.end}
              tabIndex={isActive ? 0 : -1}
              aria-current={isActive ? "step" : undefined}
              aria-label={
                group
                  ? t(
                      "chat.timelineMarkGroup",
                      { from: slot.start + 1, to: slot.end + 1 },
                      `Turns ${slot.start + 1}–${slot.end + 1}`,
                    )
                  : t("chat.timelineMark", { index: slot.start + 1 }, `Turn ${slot.start + 1}`)
              }
              style={
                {
                  "--rail-mark-width": `${markWidth(index, focus)}px`,
                  "--rail-mark-indent": `${markIndent(index, focus)}px`,
                } as CSSProperties
              }
              onPointerEnter={() => {
                keepOpen();
                setOpenSlot(index);
              }}
              onFocus={() => {
                keepOpen();
                setOpenSlot(index);
              }}
              onBlur={leaveSoon}
              onClick={() => jump(slot.start)}
            />
          );
        })}
      </div>

      {openTurn ? (
        <div
          className="chat-timeline-preview"
          ref={previewRef}
          role="group"
          aria-label={t("chat.timelinePreviewLabel", undefined, "Turn preview")}
          onPointerEnter={keepOpen}
          onPointerLeave={leaveSoon}
        >
          <div className="chat-timeline-preview-head">
            <span className="chat-timeline-preview-title">
              {turns[openTurn.start]?.text || t("chat.timelineNoText", undefined, "Attachment only")}
            </span>
            <span className="chat-timeline-preview-range">
              {openTurn.start === openTurn.end
                ? t("chat.timelineMark", { index: openTurn.start + 1 }, `Turn ${openTurn.start + 1}`)
                : t(
                    "chat.timelineMarkGroup",
                    { from: openTurn.start + 1, to: openTurn.end + 1 },
                    `Turns ${openTurn.start + 1}–${openTurn.end + 1}`,
                  )}
            </span>
          </div>
          <div className="chat-timeline-preview-list">
            {Array.from({ length: openTurn.end - openTurn.start + 1 }, (_, offset) => openTurn.start + offset).map(
              (index) => {
                const turn = turns[index];
                if (!turn) {
                  return null;
                }
                return (
                  <button
                    key={`row-${index}`}
                    type="button"
                    className="chat-timeline-row"
                    data-current={index === active ? "true" : undefined}
                    onClick={() => jump(index)}
                  >
                    <span className="chat-timeline-row-index">{index + 1}</span>
                    <span className="chat-timeline-row-body">
                      <span className="chat-timeline-row-input">
                        {turn.text || t("chat.timelineNoText", undefined, "Attachment only")}
                      </span>
                      {turn.answer ? <span className="chat-timeline-row-output">{turn.answer}</span> : null}
                    </span>
                  </button>
                );
              },
            )}
          </div>
        </div>
      ) : null}
    </div>
  );
}
