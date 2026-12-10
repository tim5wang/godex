import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { godexPalette } from "../../theme/palette";
import { Button, Empty, Space, Spin, Tooltip, Typography } from "antd";
import {
  PushpinOutlined,
  PushpinFilled,
  ExportOutlined,
  FullscreenExitOutlined,
  FullscreenOutlined,
  ChromeOutlined,
  DownOutlined,
  UpOutlined,
} from "@ant-design/icons";
import { apiURL } from "../../lib/apiClient";
import { useI18n } from "../../i18n";
import { useBrowserViewStore } from "./browserViewStore";
import { BrowserActionLog } from "./BrowserActionLog";
import { VIEWPORT_DEBOUNCE_MS, fitFrameBox, viewportMessage, viewportQueryParams } from "./frameViewport";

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
  const wsRef = useRef<WebSocket | null>(null);
  const firstFrameTimerRef = useRef<number | null>(null);
  const mock = useMemo(mockEnabled, []);

  // Container ref for the frame viewport (the box that gets fullscreened).
  const surfaceRef = useRef<HTMLDivElement | null>(null);
  // Latest announced viewport, so `connect` can send it as query params without
  // becoming dependent on size state (a resize must never rebuild the socket).
  const viewportRef = useRef<{ width: number; height: number } | null>(null);

  const currentUrl = frameInfo.url || view?.url || "";
  const currentTitle = frameInfo.title || view?.title || "";

  const teardown = useCallback(() => {
    if (firstFrameTimerRef.current) {
      window.clearTimeout(firstFrameTimerRef.current);
      firstFrameTimerRef.current = null;
    }
    if (wsRef.current) {
      wsRef.current.onclose = null;
      wsRef.current.onerror = null;
      wsRef.current.close();
      wsRef.current = null;
    }
  }, []);

  const handleFrame = useCallback((msg: FrameMessage) => {
    setStreamState("live");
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
    wsRef.current = {
      close: () => window.clearInterval(timer),
      onclose: null,
      onerror: null,
    } as unknown as WebSocket;
    return timer;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId, handleFrame]);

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
    const path = apiURL("/browser/frames");
    const wsURL = `${window.location.origin.replace(/^http/, "ws")}${path}?session=${encodeURIComponent(sessionId)}&${params.toString()}`;
    let ws: WebSocket;
    try {
      ws = new WebSocket(wsURL);
    } catch {
      setStreamState("degraded");
      return;
    }
    wsRef.current = ws;
    // If the first frame does not arrive in time the endpoint is most likely
    // not implemented yet — fall back to the URL card (方案 B).
    firstFrameTimerRef.current = window.setTimeout(() => {
      if (ws.readyState !== WebSocket.OPEN) return;
      setStreamState((prev) => (prev === "live" ? prev : "degraded"));
    }, 6000);
    ws.onmessage = (ev) => {
      if (typeof ev.data !== "string") return;
      try {
        const msg = JSON.parse(ev.data) as FrameMessage;
        if (msg.error) {
          setStreamState("degraded");
          return;
        }
        handleFrame(msg);
      } catch {
        // Non-JSON message — ignore (contract messages are JSON).
      }
    };
    ws.onclose = () => {
      setStreamState((prev) => (prev === "live" ? prev : "degraded"));
    };
    ws.onerror = () => {
      setStreamState((prev) => (prev === "live" ? prev : "degraded"));
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId, token, mock, teardown, startMock]);

  useEffect(() => {
    connect();
    return () => {
      teardown();
    };
  }, [connect, teardown]);

  // Measure the display box and negotiate it with the backend.
  //
  // Debounced on purpose: every announcement can relayout the page (responsive CSS
  // re-evaluates against the new viewport), so dragging the dock edge must not send
  // one message per pixel. The size is sent as an uplink message on the EXISTING
  // socket — the page and the stream are never recreated.
  const reportViewport = useCallback((width: number, height: number) => {
    const msg = viewportMessage(width, height);
    if (!msg) return;
    const prev = viewportRef.current;
    if (prev && prev.width === msg.width && prev.height === msg.height) return;
    viewportRef.current = { width: msg.width, height: msg.height };
    const ws = wsRef.current;
    if (!ws || ws.readyState !== WebSocket.OPEN) return; // sent as query params next connect
    try {
      ws.send(JSON.stringify(msg));
    } catch {
      // Advisory message: a failed send must never break the picture.
    }
  }, []);

  useEffect(() => {
    const surface = surfaceRef.current;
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
      </div>

      {/* Live action log: what the agent is doing right now. A frame alone
          cannot convey progress or which step failed. Hidden in fullscreen: the
          point of the fullscreen layer is the picture. */}
      {isFullscreen ? null : <BrowserActionLog expanded={actionLogExpanded} />}

      {/* Frame viewport */}
      <div
        style={{ flex: 1, minHeight: 0, overflow: "auto", background: "#111", display: "flex", alignItems: "center", justifyContent: "center" }}
      >
        {showFrame ? (
          <div style={{ ...pictureBox, display: "flex", alignItems: "center", justifyContent: "center" }} data-testid="browser-frame-box">
            <img
              src={frameSrc}
              alt={`Agent browser: ${effectiveTitle}`}
              style={{ width: "100%", height: "100%", objectFit: "contain", display: "block" }}
            />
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
              <Typography.Text style={{ color: "#ccc", fontSize: 12 }}>
                {mock ? "Mock frame stream (browserMock=1)" : t("browser.streamUnavailable", undefined, "Frame stream unavailable")}
              </Typography.Text>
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
                : "帧流不可用，已降级为 URL 跟随（方案 B）。"}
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
