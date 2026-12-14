import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { godexPalette } from "../../theme/palette";
import { Button, Empty, Space, Spin, Tooltip, Typography, App as AntApp } from "antd";
import {
  PushpinOutlined,
  PushpinFilled,
  ExportOutlined,
  FullscreenExitOutlined,
  FullscreenOutlined,
  ChromeOutlined,
  DownOutlined,
  UpOutlined,
  UserSwitchOutlined,
} from "@ant-design/icons";
import { apiURL, authHeaders, request } from "../../lib/apiClient";
import { useI18n } from "../../i18n";
import { useBrowserViewStore } from "./browserViewStore";
import { BrowserActionLog } from "./BrowserActionLog";
import { VIEWPORT_DEBOUNCE_MS, fitFrameBox, viewportMessage, viewportQueryParams } from "./frameViewport";
import {
  INPUT_FLUSH_MS,
  MAX_ACTIONS_PER_BATCH,
  type BoxRect,
  type BrowserInputAction,
  type InputPump,
  createInputPump,
  inputBatch,
  isHoverDue,
  keyActions,
  moveActions,
  pointerButton,
  pressActions,
  wheelActions,
} from "./browserInput";
import { type FramePageStatus, recoveryDecision } from "./frameRecovery";

/**
 * Browser use dock panel (PRD docs/prd-browser-use-inside.md, 方案 A).
 *
 * Shows the page the agent is operating as a live JPEG frame stream:
 *   - WS endpoint /api/browser/frames?session={sessionId} (web token auth)
 *   - Frame message contract: {page_id, url, title, codec, jpeg, width, height}
 *     (jpeg = base64; width/height = the PAGE's real viewport in CSS pixels, not
 *     the JPEG size — the backend may have downsampled the payload)
 *
 * Display geometry follows the frame, not the other way round (P1): the picture
 * box keeps the page's aspect ratio and is scaled to the panel, so a narrow dock no
 * longer letterboxes a 640px image into a thumbnail, and fullscreen renders the
 * page large. The panel also tells the backend how big it is — once at connect
 * (`width`/`height` query params) and on every settled resize (`{type:"viewport"}`
 * uplink, debounced) — so the server can re-tier resolution/frame rate and set the
 * page viewport without recreating the page.
 *
 * Fallback (方案 B): when the frame stream is unavailable (endpoint missing,
 * auth failed, connection dropped) the panel shows the last known URL card
 * and can open the URL in a Preview-style iframe container.
 *
 * `browser.view` SSE events drive auto-activation + follow (see
 * useChatSessionState). `follow` here is the pin toggle on the toolbar: when
 * off, events keep updating the view but never steal focus from another tab.
 */
export type BrowserPanelProps = {
  sessionId: string;
  token?: string | null;
  /** Session workspace dir, forwarded to the preview iframe fallback. */
  workspaceDir?: string;
};

type StreamState = "idle" | "connecting" | "live" | "degraded";

/** One frame-stream message, as sent by the backend. */
type FrameMessage = {
  page_id?: string;
  url?: string;
  title?: string;
  codec?: string;
  jpeg?: string;
  width?: number;
  height?: number;
  error?: string;
  // Legacy/mock shape (camelCase pageID) stays accepted: the mock stream and
  // older backends used it, and rejecting it would silently blank the panel.
  pageID?: string;
};

/** Mock toggle for联调 when the backend WS endpoint is not ready yet:
 *  open the chat with ?browserMock=1 to see the panel render synthetic
 *  frames through the exact same frame message path. */
function mockEnabled(): boolean {
  if (typeof window === "undefined") return false;
  return new URLSearchParams(window.location.search).get("browserMock") === "1";
}

/**
 * Build the <img> source from one frame payload.
 *
 * The wire message carries `codec` (empty = jpeg) so this preview layer is not
 * hardcoded to JPEG: a future HEVC/AV1 transport can ship the same message shape
 * and only the MIME type changes here. Base64 payloads are used rather than
 * binary frames because the receiver is a plain <img>, which keeps the built-in
 * preview dependency-free.
 */
function dataURLFromFrame(payload: unknown, codec?: string): string | null {
  if (typeof payload !== "string" || !payload) return null;
  if (payload.startsWith("data:")) return payload;
  const format = (codec || "jpeg").trim() || "jpeg";
  return `data:image/${format};base64,${payload}`;
}

export function BrowserPanel({ sessionId, token, workspaceDir }: BrowserPanelProps) {
  const { t } = useI18n();
  const { message: antMessage } = AntApp.useApp();
  const view = useBrowserViewStore((state) => state.view);
  const follow = useBrowserViewStore((state) => state.follow);
  const setFollow = useBrowserViewStore((state) => state.setFollow);

  const [streamState, setStreamState] = useState<StreamState>("idle");
  const [frameSrc, setFrameSrc] = useState<string | null>(null);
  // URL/title carried by the latest frame message (more current than the SSE
  // view when navigation happened between events).
  const [frameInfo, setFrameInfo] = useState<{ url?: string; title?: string }>({});
  // The page's real viewport size, from the frame message. Drives the aspect
  // ratio of the picture box; falls back to filling the panel until it arrives.
  const [frameSize, setFrameSize] = useState<{ width: number; height: number } | null>(null);
  // Measured size of the display box (panel, or the fullscreen layer).
  const [containerSize, setContainerSize] = useState<{ width: number; height: number } | null>(null);
  const [previewOpen, setPreviewOpen] = useState(false);
  const [actionLogExpanded, setActionLogExpanded] = useState(false);
  const [isFullscreen, setIsFullscreen] = useState(false);
  // Why the picture is missing, in terms the user can act on:
  //   none       — nothing wrong yet
  //   expired    — the page this panel was watching was reclaimed (reopen it)
  //   connection — the stream failed for any other reason (retrying/refresh helps)
  // Kept apart because "page expired" and "connection failed" used to share one
  // message ("frame stream unavailable"), leaving the user unable to tell whether
  // to refresh or whether the page was simply gone.
  const [streamFailure, setStreamFailure] = useState<"none" | "expired" | "connection">("none");
  // The live frame stream's handles.
  //
  // The transport is a fetch/SSE stream, NOT a WebSocket: a remote node is reached
  // through /control/nodes/{id}/proxy, and that forward path cannot carry an
  // upgrade (no Hijack on the node-side writer, and Connection/Upgrade headers are
  // not forwarded). Connecting a WebSocket there failed at the target's own
  // upgrader with a 400 — the panel was black on every remote node. A flushed
  // text/event-stream response needs no upgrade and travels the same path the
  // remote chat streams already use.
  const streamAbortRef = useRef<AbortController | null>(null);
  // The display box the CURRENT stream was opened with. An SSE stream has no
  // uplink channel, so a changed box is re-negotiated by reconnecting with the new
  // query params (the page and its pump are shared; only the subscriber moves).
  const streamViewportRef = useRef<{ width: number; height: number } | null>(null);
  const firstFrameTimerRef = useRef<number | null>(null);
  // Reopen bookkeeping for the automatic path: how many times the panel already
  // reopened a reclaimed page for THIS failure episode. Reset as soon as frames flow
  // again, so a later reclaim still gets its one silent repair. The counter is what
  // keeps automatic recovery from becoming a reconnect storm.
  const autoReopenAttemptsRef = useRef(0);
  const hadFrameRef = useRef(false);
  // Latest URL the panel saw. A reclaimed page is reopened AT that URL, and the
  // recovery callback must not capture a stale one (the agent may have navigated
  // between the reclaim and the reopen).
  const currentUrlRef = useRef("");
  // Assigned right after `connect` is defined: the recovery path rebuilds the socket
  // without forcing every callback to depend on `connect` (a dependency that would
  // rebuild the socket on unrelated re-renders).
  const reconnectRef = useRef<() => void>(() => {});
  // Same reason for the failure handler: it depends on the translator, and routing a
  // LOCALE change through `connect` would tear down a healthy stream just because the
  // user switched language. The socket handler calls through this ref instead.
  const handleStreamFailureRef = useRef<(pageID: string) => void>(() => {});
  const mock = useMemo(mockEnabled, []);

  // ---- manual input (P2) --------------------------------------------------
  //
  // "Takeover" is explicit on purpose. The panel does NOT try to guess that the
  // user is busy (a hover is not intent); the user says so, the backend refuses
  // agent automation for that page, and the picture says so with a coloured border
  // so nobody forgets to hand it back.
  const [takeover, setTakeover] = useState(false);
  const [inputError, setInputError] = useState<string | null>(null);
  // The page the backend is streaming. Input must name it: a session can hold
  // several pages and acting on "the default one" could click in the wrong tab.
  const takeoverRef = useRef(false);
  // pageIDRef is the page frames are ACTUALLY arriving from (authoritative: input
  // acts on it). streamPageRef is the page this panel asked to subscribe to. They
  // differ for one round trip after the agent opens a new page, which is exactly
  // the gap that used to require a manual refresh.
  const pageIDRef = useRef("");
  const streamPageRef = useRef((view?.pageID || "").trim());
  const hoverSentAtRef = useRef(0);
  const frameBoxRef = useRef<HTMLDivElement | null>(null);
  // The black frame area itself, NOT the panel root: the picture must be sized by
  // the space it actually gets. Measuring the root (which also contains the
  // toolbar, takeover banner and action log) made the picture taller than its
  // container, and a centred oversized child under `overflow: auto` hides its top
  // edge — the page header was cut off and the user could not scroll up to it.
  const frameViewportRef = useRef<HTMLDivElement | null>(null);
  // Latest frame/box sizes for the flush callback (a request must use the size at
  // send time, not the size captured when the queue was created).
  const geometryRef = useRef<{ frame: { width: number; height: number } | null }>({ frame: null });
  geometryRef.current.frame = frameSize;

  const boxRect = useCallback((): BoxRect | null => {
    const node = frameBoxRef.current;
    if (!node) return null;
    const rect = node.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) return null;
    return { left: rect.left, top: rect.top, width: rect.width, height: rect.height };
  }, []);

  // sendInputBatch delivers ONE batch over the wire. Assigning it to a ref keeps the
  // pump's closures from freezing the first render's session/token/page, while the
  // pump itself stays a stable object (its queue must survive re-renders).
  const sendInputBatchRef = useRef<(actions: BrowserInputAction[]) => Promise<void>>(async () => {});
  sendInputBatchRef.current = async (actions: BrowserInputAction[]) => {
    const rect = boxRect();
    if (!rect) return;
    const batch = inputBatch(
      sessionId,
      { width: rect.width, height: rect.height },
      geometryRef.current.frame,
      actions,
      pageIDRef.current || undefined,
    );
    if (!batch) return;
    // Best-effort by design: a rejected input must never take the picture down, so
    // the error is surfaced and the frame stream is left alone.
    try {
      await request("/browser/input", { method: "POST", body: JSON.stringify(batch) }, token ?? null);
      setInputError(null);
    } catch (err: unknown) {
      // Surface the server's message: it names WHICH action could not be mapped or
      // which key is unsupported, which is the only way to fix a mis-scaled panel.
      const message = err instanceof Error ? err.message : String(err);
      setInputError(t("browser.inputFailed", { message }, `Manual input failed: ${message}`));
    }
  };

  // One pump for the panel's lifetime. It owns scroll coalescing and the single
  // in-flight request: a wheel flick produces ONE accumulated scroll instead of
  // dozens of queued ones, and a slow round trip accumulates rather than stacking
  // requests (the "scroll once, then it stutters for ten seconds" report).
  const [inputPump] = useState<InputPump>(() =>
    createInputPump({
      send: (actions) => sendInputBatchRef.current(actions),
      flushMs: INPUT_FLUSH_MS,
      maxPerBatch: MAX_ACTIONS_PER_BATCH,
    }),
  );

  const queueInput = useCallback(
    (actions: BrowserInputAction[]) => {
      if (actions.length === 0) return;
      inputPump.enqueue(actions);
    },
    [inputPump],
  );

  const setTakeoverState = useCallback(
    (active: boolean) => {
      takeoverRef.current = active;
      setTakeover(active);
      if (!active) {
        // Handing back drops anything queued: those bytes belonged to the moment
        // the user gave the page away and must not arrive after the agent resumes.
        inputPump.reset();
      }
    },
    [inputPump],
  );

  const toggleTakeover = useCallback(() => {
    const next = !takeoverRef.current;
    const pageID = pageIDRef.current;
    if (!pageID) {
      setInputError(t("browser.inputNoPage", undefined, "Wait for the first frame before taking over."));
      return;
    }
    // Optimistic: the picture must respond under the user's finger. A rejected
    // request rolls the state back so the UI never claims control it does not have.
    setTakeoverState(next);
    void request(
      "/browser/takeover",
      { method: "POST", body: JSON.stringify({ session: sessionId, page_id: pageID, active: next }) },
      token ?? null,
    )
      .then(() => {
        setInputError(null);
        // Feedback that the AGENT can act again. Without this the user has no way
        // to tell "I handed the page back" from "I clicked and nothing happened",
        // and a silent resume is exactly what makes the agent look broken.
        if (!next) {
          void antMessage.success(t("browser.takeoverReleased", undefined, "Page handed back — agent automation resumed."));
        }
      })
      .catch((err: unknown) => {
        setTakeoverState(!next);
        const message = err instanceof Error ? err.message : String(err);
        setInputError(t("browser.inputFailed", { message }, `Manual input failed: ${message}`));
      });
  }, [antMessage, sessionId, setTakeoverState, t, token]);

  // ---- pointer / keyboard capture -----------------------------------------
  //
  // Every handler below is inert unless the user has taken control: forwarding
  // events in the default state would make the panel fight whatever the agent is
  // doing, which is the exact problem the takeover switch exists to prevent.

  const handlePointerDown = useCallback(
    (event: React.MouseEvent<HTMLDivElement>) => {
      if (!takeoverRef.current) return;
      const button = pointerButton(event.button);
      const rect = boxRect();
      if (!button || !rect) return;
      // Focus the frame so keyboard input has a target without the user having to
      // click twice (the first click would otherwise only move focus).
      event.currentTarget.focus({ preventScroll: true });
      const actions = pressActions("down", rect, event.clientX, event.clientY, button, event.detail);
      if (actions) queueInput(actions);
    },
    [boxRect, queueInput],
  );

  const handlePointerUp = useCallback(
    (event: React.MouseEvent<HTMLDivElement>) => {
      if (!takeoverRef.current) return;
      const button = pointerButton(event.button);
      const rect = boxRect();
      if (!button || !rect) return;
      const actions = pressActions("up", rect, event.clientX, event.clientY, button, event.detail);
      if (actions) queueInput(actions);
    },
    [boxRect, queueInput],
  );

  const handlePointerMove = useCallback(
    (event: React.MouseEvent<HTMLDivElement>) => {
      if (!takeoverRef.current) return;
      const now = Date.now();
      // Hover is the flood risk: a pointer sweep fires hundreds of events and each
      // one is a CDP roundtrip. Throttled to HOVER_THROTTLE_MS (75ms), which is
      // imperceptible to the user and ~20x cheaper on the bus.
      if (!isHoverDue(hoverSentAtRef.current, now)) return;
      const rect = boxRect();
      if (!rect) return;
      const actions = moveActions(rect, event.clientX, event.clientY);
      if (actions.length === 0) return;
      hoverSentAtRef.current = now;
      queueInput(actions);
    },
    [boxRect, queueInput],
  );

  // Leaving the picture resets the throttle so re-entry reports a position at once
  // (otherwise the cursor would look frozen for up to one window).
  const handlePointerLeave = useCallback(() => {
    hoverSentAtRef.current = 0;
  }, []);

  // The page's own context menu is what a right click is FOR; the panel's browser
  // menu would replace it, so it is suppressed only while the user has control.
  const handleContextMenu = useCallback((event: React.MouseEvent<HTMLDivElement>) => {
    if (!takeoverRef.current) return;
    event.preventDefault();
  }, []);

  const handleKeyDown = useCallback(
    (event: React.KeyboardEvent<HTMLDivElement>) => {
      if (!takeoverRef.current) return;
      // Esc hands the page back. It is a panel-level shortcut, not a page key: the
      // user needs a way out that does not require finding the button again (and it
      // matches how fullscreen already exits).
      if (event.key === "Escape") {
        event.preventDefault();
        toggleTakeover();
        return;
      }
      const actions = keyActions({
        key: event.key,
        ctrlKey: event.ctrlKey,
        metaKey: event.metaKey,
        altKey: event.altKey,
        isComposing: event.nativeEvent.isComposing,
      });
      if (!actions) {
        // Dropping silently would look like a broken keyboard. The two reasons are
        // IME (no composition support) and modifier combos (no modifier support),
        // and both deserve to be visible rather than mysterious.
        if (!event.ctrlKey && !event.metaKey && !event.altKey && event.key.length === 1) {
          setInputError(
            t("browser.imeUnsupported", undefined, "Chinese/Japanese/Korean input (IME) is not supported here — type ASCII, or paste inside the page."),
          );
        }
        return;
      }
      event.preventDefault();
      queueInput(actions);
    },
    [queueInput, t, toggleTakeover],
  );

  // Wheel must be a NATIVE non-passive listener: React attaches wheel listeners as
  // passive, and a passive listener cannot preventDefault — the panel would scroll
  // in addition to the forwarded wheel, so the picture and the page would move at
  // once. Re-attached whenever the picture appears (the node only exists then).
  useEffect(() => {
    const node = frameBoxRef.current;
    if (!node) return;
    const onWheel = (event: WheelEvent) => {
      if (!takeoverRef.current) return;
      const node = frameBoxRef.current;
      if (!node) return;
      // Always stop the panel's own scrolling, even when the event is dropped for
      // being outside the picture: the frame region must never scroll by itself.
      event.preventDefault();
      const rect = boxRect();
      if (!rect) return;
      const actions = wheelActions(rect, event.clientX, event.clientY, event.deltaX, event.deltaY, event.deltaMode);
      if (actions.length === 0) return;
      queueInput(actions);
    };
    node.addEventListener("wheel", onWheel, { passive: false });
    return () => node.removeEventListener("wheel", onWheel);
    // Re-attached when the picture appears (the node only exists then). Keyed on the
    // stream state + frame rather than the derived `showFrame` because the derived
    // value is declared later in the component.
  }, [boxRect, queueInput, takeover, streamState, frameSrc]);

  // Anything still queued when the panel goes away must still be delivered: a click
  // whose mouseup was the last event before unmount would otherwise be swallowed.
  useEffect(() => {
    return () => {
      inputPump.flush();
    };
  }, [inputPump]);

  // Container ref for the frame viewport (the box that gets fullscreened).
  const surfaceRef = useRef<HTMLDivElement | null>(null);
  // Latest announced viewport, so `connect` can send it as query params without
  // becoming dependent on size state (a resize must never rebuild the socket).
  const viewportRef = useRef<{ width: number; height: number } | null>(null);

  const currentUrl = frameInfo.url || view?.url || "";
  const currentTitle = frameInfo.title || view?.title || "";
  currentUrlRef.current = currentUrl;

  const teardown = useCallback(() => {
    if (firstFrameTimerRef.current) {
      window.clearTimeout(firstFrameTimerRef.current);
      firstFrameTimerRef.current = null;
    }
    if (streamAbortRef.current) {
      // Aborting is the only teardown an SSE read needs: it also cancels the fetch,
      // which closes the response body instead of leaking a connection.
      streamAbortRef.current.abort();
      streamAbortRef.current = null;
    }
    streamViewportRef.current = null;
  }, []);

  const handleFrame = useCallback((msg: FrameMessage) => {
    setStreamState("live");
    // Frames are flowing again, so the failure episode is over: the reopen budget is
    // restored and the expired/connection notice is cleared. Without this reset a
    // single reclaim would permanently disable the (allowed one) silent repair.
    hadFrameRef.current = true;
    autoReopenAttemptsRef.current = 0;
    setStreamFailure("none");
    // Remember which page the frames come from: manual input acts on THAT page.
    // Both spellings are accepted (page_id on the wire, pageID from the mock).
    const incomingPageID = (msg.page_id || msg.pageID || "").trim();
    if (incomingPageID) pageIDRef.current = incomingPageID;
    if (msg.url || msg.title) {
      setFrameInfo((prev) => ({ url: msg.url || prev.url, title: msg.title || prev.title }));
    }
    if (msg.width && msg.height) {
      setFrameSize({ width: msg.width, height: msg.height });
    }
    const src = dataURLFromFrame(msg.jpeg, msg.codec);
    if (src) setFrameSrc(src);
    if (firstFrameTimerRef.current) {
      window.clearTimeout(firstFrameTimerRef.current);
      firstFrameTimerRef.current = null;
    }
  }, []);

  // Synthetic mock stream for frontend联调 without the backend endpoint.
  const startMock = useCallback(() => {
    if (!sessionId) return;
    let seq = 0;
    setStreamState("connecting");
    const timer = window.setInterval(() => {
      seq += 1;
      const url = `https://example.com/page/${seq}`;
      const title = `Mock page ${seq}`;
      // Draw a cheap synthetic frame so the <img> render path is exercised.
      const canvas = document.createElement("canvas");
      canvas.width = 640;
      canvas.height = 400;
      const ctx = canvas.getContext("2d");
      if (ctx) {
        const hue = (seq * 37) % 360;
        ctx.fillStyle = `hsl(${hue}, 60%, 80%)`;
        ctx.fillRect(0, 0, 640, 400);
        ctx.fillStyle = "#222";
        ctx.font = "bold 24px system-ui, sans-serif";
        ctx.fillText(title, 24, 60);
        ctx.font = "16px system-ui, sans-serif";
        ctx.fillText(url, 24, 96);
        ctx.fillText(`frame #${seq} · ${new Date().toLocaleTimeString()}`, 24, 360);
      }
      const jpeg = canvas.toDataURL("image/jpeg", 0.7);
      // Feed through the same handler as a real frame message, including the
      // viewport size the real backend now reports.
      handleFrame({ page_id: `mock-${seq}`, url, title, jpeg, width: 640, height: 400 });
    }, 500);
    streamAbortRef.current = {
      abort: () => window.clearInterval(timer),
    } as unknown as AbortController;
    return timer;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId, handleFrame]);

  // Reopen, automatically at most once per failure episode.
  //
  // The POST is the only thing here that CREATES a page, so it is deliberately
  // reachable from exactly two places: the automatic path below (which runs only
  // when the probe says the page was reclaimed, and only while the attempt budget
  // lasts) and the user's button. A reconnect on its own never opens anything.
  const reopenPage = useCallback(async (): Promise<boolean> => {
    try {
      const result = await request<{ page_id?: string }>(
        "/browser/frames/reopen",
        { method: "POST", body: JSON.stringify({ session: sessionId, url: currentUrlRef.current || undefined }) },
        token ?? null,
      );
      // The page ID the panel holds is the RECLAIMED one: drop it so nothing (input
      // especially) targets a page that no longer exists, and let the fresh frames
      // re-teach it.
      pageIDRef.current = result?.page_id || "";
      // Control over a page that no longer exists cannot survive it: the takeover
      // record died with the page, so the badge must not keep claiming it.
      setTakeoverState(false);
      return true;
    } catch (err: unknown) {
      const message = err instanceof Error ? err.message : String(err);
      setInputError(t("browser.reopenFailed", { message }, `Could not reopen the page: ${message}`));
      return false;
    }
  }, [sessionId, setTakeoverState, t, token]);

  // handleStreamFailure decides WHY the picture stopped, then does the one thing the
  // answer allows. It is the only place that tells "your page expired" apart from
  // "the stream is broken", which the panel used to collapse into one message.
  const handleStreamFailure = useCallback(
    (pageID: string) => {
      setStreamState((prev) => (prev === "live" ? prev : "degraded"));
      const probePath = `/browser/frames/status?session=${encodeURIComponent(sessionId)}${
        pageID ? `&page=${encodeURIComponent(pageID)}` : ""
      }`;
      void request<FramePageStatus>(probePath, { method: "GET" }, token ?? null)
        .then((status) => {
          const decision = recoveryDecision(status, autoReopenAttemptsRef.current, hadFrameRef.current);
          switch (decision.action) {
            case "auto-reopen":
              // Counted BEFORE the attempt so a reopen that hangs still consumes the
              // single allowance; the budget is restored by handleFrame when frames
              // flow again, never by a failure path.
              autoReopenAttemptsRef.current += 1;
              return reopenPage().then((ok) => {
                if (ok) {
                  setStreamFailure("none");
                  reconnectRef.current();
                  return;
                }
                setStreamFailure("expired");
              });
            case "offer-reopen":
              setStreamFailure("expired");
              return;
            default:
              // Either the page is alive (the failure is transport-side) or there was
              // never a page. Never a reopen: opening a page the agent did not ask for
              // to cover up a network problem is exactly the wrong repair.
              setStreamFailure(hadFrameRef.current ? "connection" : "none");
          }
        })
        .catch(() => {
          // The probe itself failed, which says nothing about the PAGE — but it does say
          // the server could not be reached, so this is reported as a connection
          // failure. Never a reopen: opening a page to cover a network problem would
          // hide the problem behind a duplicate tab.
          setStreamFailure("connection");
        });
    },
    [reopenPage, sessionId, token],
  );
  handleStreamFailureRef.current = handleStreamFailure;

  const connect = useCallback(() => {
    teardown();
    if (!sessionId) {
      setStreamState("degraded");
      return;
    }
    if (mock) {
      startMock();
      return;
    }
    setStreamState("connecting");
    const params = new URLSearchParams();
    if (token) params.set("token", token);
    // Announce the display box up front so the FIRST frame already has the right
    // layout and encoding tier (otherwise the first frame is a mis-sized one that
    // is corrected a round-trip later).
    const initialViewport = viewportRef.current;
    if (initialViewport) {
      const sizeParams = viewportQueryParams(initialViewport.width, initialViewport.height);
      for (const [key, value] of Object.entries(sizeParams)) params.set(key, value);
    }
    // Name the page explicitly when known. Without it the server resolves "the most
    // recently used page" AT SUBSCRIBE TIME, so a page the agent opens a moment
    // later stays invisible to this socket until the panel is remounted.
    if (streamPageRef.current) params.set("page", streamPageRef.current);
    const path = apiURL("/browser/frames/stream");
    const url = `${path}?session=${encodeURIComponent(sessionId)}&${params.toString()}`;
    const controller = new AbortController();
    streamAbortRef.current = controller;
    streamViewportRef.current = initialViewport;
    // If the first frame does not arrive in time the pump is most likely dead — fall
    // back to the URL card (方案 B). Cleared by handleFrame the moment one arrives.
    firstFrameTimerRef.current = window.setTimeout(() => {
      // A stream that opens and then never delivers a frame is a transport/tier
      // problem, not a reclaim: the page check would say "live". Reported as a
      // connection failure so the user is not told their page expired.
      setStreamState((prev) => (prev === "live" ? prev : "degraded"));
      setStreamFailure((prev) => (prev === "none" ? "connection" : prev));
    }, 6000);
    void (async () => {
      try {
        const resp = await fetch(url, {
          method: "GET",
          headers: { Accept: "text/event-stream", ...authHeaders(token ?? null) },
          signal: controller.signal,
        });
        if (!resp.ok || !resp.body) {
          // 404 means the session has no page yet; 403 means the page was reclaimed or
          // is not this session's. Both are questions the status probe answers — never
          // guessed here, because "expired" and "broken transport" need opposite fixes.
          handleStreamFailureRef.current(pageIDRef.current);
          return;
        }
        const reader = resp.body.getReader();
        const decoder = new TextDecoder();
        let buffer = "";
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          buffer += decoder.decode(value, { stream: true });
          let boundary = buffer.indexOf("\n\n");
          while (boundary >= 0) {
            const raw = buffer.slice(0, boundary);
            buffer = buffer.slice(boundary + 2);
            boundary = buffer.indexOf("\n\n");
            // Only "data:" lines are frames. The server's ": keepalive" comments hold
            // the stream open across a static page and carry nothing to render.
            const payload = raw
              .split("\n")
              .filter((line) => line.startsWith("data:"))
              .map((line) => line.slice(5).trim())
              .join("\n");
            if (!payload) continue;
            try {
              const msg = JSON.parse(payload) as FrameMessage;
              if (msg.error) {
                // The stream itself reported a failure. Ask WHY before deciding: the
                // page may have been reclaimed (answerable) or the pump may have died.
                handleStreamFailureRef.current(pageIDRef.current);
                continue;
              }
              handleFrame(msg);
            } catch {
              // Non-JSON payload — ignore (contract messages are JSON).
            }
          }
        }
        // A stream that ends on its own (pump stopped, page closed) delivers nothing
        // more until the panel reconnects, so it is a failure from here.
        if (!controller.signal.aborted) {
          handleStreamFailureRef.current(pageIDRef.current);
        }
      } catch {
        // Abort is our own teardown, not a failure; anything else is.
        if (!controller.signal.aborted) {
          handleStreamFailureRef.current(pageIDRef.current);
        }
      }
    })();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId, token, mock, teardown, startMock]);

  // Assigned here (not in the dependency lists above) so the recovery path can
  // rebuild the socket without making every callback depend on `connect`.
  reconnectRef.current = connect;

  // handleReopenClick is the user-initiated recovery. It refreshes the socket after a
  // successful reopen and, on failure, leaves the expired card in place rather than
  // looping: the automatic path is capped at one attempt, and the manual button is
  // the user asking again explicitly.
  const handleReopenClick = useCallback(() => {
    void reopenPage().then((ok) => {
      if (ok) reconnectRef.current();
    });
  }, [reopenPage]);

  useEffect(() => {
    connect();
    return () => {
      teardown();
    };
  }, [connect, teardown]);

  // Follow the page the agent opens AFTER this panel subscribed. Subscribing once
  // at mount is what made "open a page" require a manual refresh: at mount the page
  // did not exist yet, the socket failed with "no pages", and nothing ever asked
  // again. Only a genuinely different page id reconnects, so a chatty view stream
  // cannot turn this into a reconnect storm.
  const viewPageID = (view?.pageID || "").trim();
  useEffect(() => {
    if (!viewPageID || streamPageRef.current === viewPageID) return;
    streamPageRef.current = viewPageID;
    reconnectRef.current();
  }, [viewPageID]);

  // Measure the display box and negotiate it with the backend.
  //
  // Debounced on purpose: every announcement can relayout the page (responsive CSS
  // re-evaluates against the new viewport), so dragging the dock edge must not send
  // one announcement per pixel. The stream transport has no uplink channel, so a
  // settled size is applied by reopening the stream with new query params: the page
  // and its frame pump are shared, so the picture survives a re-tier.
  const reportViewport = useCallback((width: number, height: number) => {
    const msg = viewportMessage(width, height);
    if (!msg) return;
    const prev = viewportRef.current;
    if (prev && prev.width === msg.width && prev.height === msg.height) return;
    viewportRef.current = { width: msg.width, height: msg.height };
    // An SSE stream has no uplink, so a changed box is applied by reconnecting with
    // the new size. The page and its frame pump are shared, so this re-tiers the
    // encoding without recreating the page or losing the picture.
    //
    // opened === null means the stream was opened before the first measurement
    // arrived, so this IS the first size worth applying — skipping it would leave
    // the panel encoded for a viewport that was never announced.
    const opened = streamViewportRef.current;
    if (opened && opened.width === msg.width && opened.height === msg.height) return;
    reconnectRef.current();
  }, []);

  useEffect(() => {
    // Measure the frame area, not the panel root: the announced viewport and the
    // picture box must both describe the space the page is actually drawn in.
    const surface = frameViewportRef.current;
    if (!surface || typeof ResizeObserver === "undefined") return;
    let timer: number | null = null;
    const observer = new ResizeObserver((entries) => {
      const rect = entries[0]?.contentRect;
      if (!rect) return;
      setContainerSize({ width: rect.width, height: rect.height });
      if (timer) window.clearTimeout(timer);
      timer = window.setTimeout(() => {
        timer = null;
        reportViewport(rect.width, rect.height);
      }, VIEWPORT_DEBOUNCE_MS);
    });
    observer.observe(surface);
    return () => {
      if (timer) window.clearTimeout(timer);
      observer.disconnect();
    };
  }, [reportViewport]);

  // Fullscreen: prefer the native Fullscreen API so Esc works for free (the
  // browser exits fullscreen and fires fullscreenchange). The state is derived
  // from document.fullscreenElement rather than from the click, so an Esc exit
  // (or the OS/browser leaving fullscreen) always lands back in the dock
  // correctly instead of leaving the button stuck on "exit".
  const [fullscreenSupported] = useState(
    () => typeof document !== "undefined" && Boolean(document.documentElement?.requestFullscreen),
  );

  useEffect(() => {
    const onFullscreenChange = () => {
      const active = Boolean(document.fullscreenElement) && document.fullscreenElement === surfaceRef.current;
      setIsFullscreen(active);
    };
    document.addEventListener("fullscreenchange", onFullscreenChange);
    return () => document.removeEventListener("fullscreenchange", onFullscreenChange);
  }, []);

  const toggleFullscreen = useCallback(() => {
    const surface = surfaceRef.current;
    if (!surface) return;
    if (document.fullscreenElement) {
      void document.exitFullscreen?.();
      return;
    }
    const request = surface.requestFullscreen?.bind(surface);
    if (!request) return;
    // Some browsers reject the promise when the gesture is not user-initiated;
    // swallow it so the panel simply stays in the dock.
    void request().catch(() => undefined);
  }, []);

  // Follow the last known view: keep the toolbar URL/title fresh even when
  // the frame stream is down (the card + preview fallback read from here).
  const effectiveTitle = currentTitle || "Agent browser";
  const effectiveUrl = currentUrl || t("browser.waitingForPage", undefined, "Waiting for agent to open a page…");

  const openPreview = () => setPreviewOpen((open) => !open);
  const openInNewWindow = () => {
    if (currentUrl) window.open(currentUrl, "_blank", "noopener,noreferrer");
  };

  const showFrame = streamState === "live" && frameSrc;
  const showFallbackCard = streamState === "degraded" || (!showFrame && !frameSrc);

  // The picture box keeps the page's own aspect ratio, scaled to the panel (or
  // the fullscreen layer). Because the box already has the frame's ratio,
  // `object-fit: contain` inside it has nothing to letterbox — that is what turns
  // "tiny thumbnail in a black frame" into "the page filling the window".
  const pictureBox = fitFrameBox(containerSize, frameSize);

  return (
    <div
      ref={surfaceRef}
      style={{
        display: "flex",
        flexDirection: "column",
        height: "100%",
        minHeight: 0,
        // The fullscreen layer paints its own background: the element is taken out
        // of the dock, so it needs an explicit one or it shows the page behind it.
        ...(isFullscreen ? { background: "#111" } : null),
      }}
      data-testid="browser-panel"
      data-fullscreen={isFullscreen ? "true" : "false"}
    >
      {/* Toolbar: title / URL / pin (follow) toggle */}
      <div style={{ padding: "8px 8px 4px", borderBottom: "1px solid #f0f0f0", flexShrink: 0 }}>
        <Space style={{ width: "100%", justifyContent: "space-between" }} size={4}>
          <Typography.Text strong ellipsis style={{ maxWidth: 150 }} title={effectiveTitle}>
            {effectiveTitle}
          </Typography.Text>
          <Space size={2}>
            <Tooltip title={follow ? "Auto-follow agent browser (on)" : "Auto-follow agent browser (off)"}>
              <Button
                type="text"
                size="small"
                icon={follow ? <PushpinFilled style={{ color: godexPalette.info }} /> : <PushpinOutlined />}
                aria-label="Toggle auto-follow"
                data-testid="browser-follow-toggle"
                onClick={() => setFollow(!follow)}
              />
            </Tooltip>
            <Tooltip title={actionLogExpanded ? "Collapse action log" : "Expand action log"}>
              <Button
                type="text"
                size="small"
                icon={actionLogExpanded ? <DownOutlined /> : <UpOutlined />}
                aria-label="Toggle browser action log size"
                data-testid="browser-action-log-toggle"
                onClick={() => setActionLogExpanded((open) => !open)}
              />
            </Tooltip>
            {fullscreenSupported ? (
              <Tooltip
                title={
                  isFullscreen
                    ? t("browser.exitFullscreenHint", undefined, "Exit fullscreen (Esc)")
                    : t("browser.maximizeHint", undefined, "Show the agent browser fullscreen")
                }
              >
                <Button
                  type="text"
                  size="small"
                  icon={isFullscreen ? <FullscreenExitOutlined /> : <FullscreenOutlined />}
                  aria-label={
                    isFullscreen
                      ? t("browser.exitFullscreen", undefined, "Exit fullscreen")
                      : t("browser.maximize", undefined, "Maximize")
                  }
                  data-testid="browser-fullscreen-toggle"
                  onClick={toggleFullscreen}
                />
              </Tooltip>
            ) : null}
            {/* Manual control switch (P2). Visible even before the first frame so a
                user who only wants to drive the page can find it, but disabled until
                the page ID is known (input must name its page). */}
            <Tooltip
              title={
                takeover
                  ? t("browser.takeoverReleaseHint", undefined, "Hand the page back to the agent")
                  : t("browser.takeoverHint", undefined, "Take control: click, type and scroll the page yourself (agent automation pauses)")
              }
            >
              <Button
                type={takeover ? "primary" : "text"}
                danger={takeover}
                size="small"
                icon={<UserSwitchOutlined />}
                aria-label={takeover ? t("browser.takeoverRelease", undefined, "Hand back") : t("browser.takeoverTake", undefined, "Take control")}
                aria-pressed={takeover}
                data-testid="browser-takeover-toggle"
                disabled={!showFrame}
                onClick={toggleTakeover}
              >
                {takeover ? t("browser.takeoverRelease", undefined, "Hand back") : t("browser.takeoverTake", undefined, "Take control")}
              </Button>
            </Tooltip>
            <Tooltip title="Open in new window">
              <Button
                type="text"
                size="small"
                icon={<ExportOutlined />}
                aria-label="Open browser view in new window"
                disabled={!currentUrl}
                onClick={openInNewWindow}
              />
            </Tooltip>
          </Space>
        </Space>
        <Typography.Text
          type="secondary"
          style={{ fontSize: 12, display: "block", marginTop: 2 }}
          ellipsis={{ tooltip: effectiveUrl }}
        >
          {effectiveUrl}
        </Typography.Text>
        {/* Takeover banner: the coloured frame already says "you are driving", but a
            forgotten takeover is the failure mode that makes the AGENT look broken
            (its actions are refused), so the reason is spelled out here too. */}
        {takeover ? (
          <Typography.Text
            style={{ fontSize: 12, display: "block", marginTop: 2, color: godexPalette.warning }}
            // The IME caveat is worth reading once, not on every screenshot: as a
            // tooltip it stops stealing vertical space from the page itself.
            title={t("browser.takeoverNoIme", undefined, "Typing supports ASCII and the usual keys; Chinese/Japanese input (IME) is not supported.")}
            data-testid="browser-takeover-banner"
          >
            {t("browser.takeoverActive", undefined, "You are controlling this page — agent automation is paused.")}
          </Typography.Text>
        ) : null}
        {inputError ? (
          <Typography.Text type="danger" style={{ fontSize: 12, display: "block", marginTop: 2 }} data-testid="browser-input-error">
            {inputError}
          </Typography.Text>
        ) : null}
      </div>

      {/* Live action log: what the agent is doing right now. A frame alone
          cannot convey progress or which step failed. Hidden in fullscreen: the
          point of the fullscreen layer is the picture. */}
      {isFullscreen ? null : <BrowserActionLog expanded={actionLogExpanded} />}

      {/* Frame viewport */}
      <div
        ref={frameViewportRef}
        // `hidden`, not `auto`: the picture is sized to fit this box, so anything
        // overflowing is a stale measurement, and scrolling it would be a way to
        // lose the page header off the top edge instead of correcting it.
        style={{ flex: 1, minHeight: 0, overflow: "hidden", background: "#111", display: "flex", alignItems: "center", justifyContent: "center" }}
      >
        {showFrame ? (
          <div
            ref={frameBoxRef}
            style={{
              ...pictureBox,
              display: "flex",
              alignItems: "center",
              justifyContent: "center",
              position: "relative",
              // Takeover is shown as a coloured frame around the picture: it is
              // visible in fullscreen too (where the toolbar is hidden) and does not
              // cover any page pixels the user needs to click.
              ...(takeover
                ? { outline: `2px solid ${godexPalette.warning}`, outlineOffset: 0, cursor: "default" }
                : { cursor: "default" }),
            }}
            data-testid="browser-frame-box"
            data-takeover={takeover ? "true" : "false"}
            onMouseDown={handlePointerDown}
            onMouseUp={handlePointerUp}
            onMouseMove={handlePointerMove}
            onMouseLeave={handlePointerLeave}
            // React's wheel listener is passive by default, so the browser's own
            // scroll would run ALONGSIDE the forwarded wheel event — the panel would
            // scroll and the page would scroll, at different rates. The ref-based
            // native listener below is the only way to preventDefault it.
            onContextMenu={handleContextMenu}
            tabIndex={takeover ? 0 : -1}
            onKeyDown={handleKeyDown}
            aria-label={takeover ? t("browser.takeoverFrameLabel", undefined, "Agent browser page — you have control") : undefined}
          >
            <img
              src={frameSrc}
              alt={`Agent browser: ${effectiveTitle}`}
              style={{ width: "100%", height: "100%", objectFit: "contain", display: "block", pointerEvents: "none", userSelect: "none" }}
              draggable={false}
            />
            {takeover ? (
              <div
                style={{
                  position: "absolute",
                  top: 6,
                  left: 6,
                  display: "flex",
                  alignItems: "center",
                  gap: 6,
                  padding: "2px 4px 2px 8px",
                  borderRadius: 4,
                  background: godexPalette.warning,
                  color: "#fff",
                  fontSize: 11,
                  fontWeight: 600,
                }}
                data-testid="browser-takeover-badge"
                // The badge carries a live button, so it must receive clicks — but
                // they must NOT reach the page-input handlers underneath (returning
                // control would otherwise also click the page at that spot).
                onMouseDown={(event) => event.stopPropagation()}
                onMouseUp={(event) => event.stopPropagation()}
                onClick={(event) => event.stopPropagation()}
                onWheel={(event) => event.stopPropagation()}
              >
                <span>{t("browser.takeoverBadge", undefined, "You have control")}</span>
                {/* In-place hand-back: the sticker is always visible while the user
                    holds the page, so returning control must not require scrolling
                    back to the toolbar to find the toggle. */}
                <Button
                  size="small"
                  danger
                  type="primary"
                  icon={<UserSwitchOutlined />}
                  data-testid="browser-takeover-badge-release"
                  onClick={(event) => {
                    event.stopPropagation();
                    toggleTakeover();
                  }}
                >
                  {t("browser.takeoverRelease", undefined, "Hand back")}
                </Button>
              </div>
            ) : null}
          </div>
        ) : streamState === "connecting" ? (
          <Space direction="vertical" align="center" style={{ color: "#ccc", padding: 16 }}>
            <Spin size="small" />
            <Typography.Text style={{ color: "#ccc", fontSize: 12 }}>
              {t("browser.connecting", undefined, "Connecting to browser frame stream…")}
            </Typography.Text>
          </Space>
        ) : (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description={
              <Space direction="vertical" align="center" size={6}>
                <Typography.Text style={{ color: "#ccc", fontSize: 12 }} data-testid="browser-stream-failure">
                  {mock
                    ? "Mock frame stream (browserMock=1)"
                    : streamFailure === "expired"
                      ? t("browser.pageExpired", undefined, "This page was closed after sitting idle — it has expired.")
                      : streamFailure === "connection"
                        ? t("browser.streamConnectionFailed", undefined, "Cannot reach the frame stream (connection failed).")
                        : t("browser.streamUnavailable", undefined, "Frame stream unavailable")}
                </Typography.Text>
                {/* The recovery action is only offered for a RECLAIMED page: for a
                    connection failure reopening would open a duplicate tab and still
                    show nothing, which is the confusion this whole card removes. */}
                {!mock && streamFailure === "expired" ? (
                  <Button size="small" type="primary" data-testid="browser-reopen-page" onClick={handleReopenClick}>
                    {t("browser.reopenPage", undefined, "Reopen page")}
                  </Button>
                ) : null}
              </Space>
            }
            style={{ margin: 0 }}
          />
        )}
      </div>

      {/* 方案 B fallback: URL card + Preview iframe attempt */}
      {showFallbackCard && !isFullscreen ? (
        <div style={{ padding: 8, borderTop: "1px solid #f0f0f0", flexShrink: 0 }}>
          <Space direction="vertical" size={6} style={{ width: "100%" }}>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {mock
                ? "联调 mock：按约定消息契约 {page_id,url,title,jpeg,width,height} 生成合成帧"
                : t(
                    "browser.fallbackDegraded",
                    undefined,
                    "The frame stream is unavailable, so the URL below is followed instead (fallback B).",
                  )}
            </Typography.Text>
            <Button size="small" icon={<ChromeOutlined />} onClick={openPreview} data-testid="browser-open-preview">
              {previewOpen ? "Close Preview iframe" : "Open Preview iframe"}
            </Button>
            {previewOpen && currentUrl ? (
              <div
                style={{
                  height: 260,
                  background: "#fff",
                  border: "1px solid #d9d9d9",
                  borderRadius: 4,
                  overflow: "hidden",
                }}
              >
                <iframe
                  title="Browser URL preview (fallback)"
                  src={currentUrl}
                  style={{ width: "100%", height: "100%", border: "none" }}
                  sandbox="allow-scripts allow-same-origin allow-forms allow-popups allow-downloads"
                />
              </div>
            ) : null}
          </Space>
        </div>
      ) : null}
    </div>
  );
}
