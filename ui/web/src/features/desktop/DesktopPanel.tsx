import { useCallback, useEffect, useRef, useState } from "react";
import { Alert, Button, Space, Spin, Tag, Typography } from "antd";
import { ReloadOutlined, StopOutlined, DesktopOutlined } from "@ant-design/icons";
import type RFBType from "@novnc/novnc";
import { useI18n } from "../../i18n";
import { useNodeContextStore } from "../../store/nodeContext";
import {
  type DesktopVNCSession,
  type DesktopVNCStatus,
  createDesktopVNCSession,
  desktopVNCWebSocketURL,
  fetchDesktopVNCCredentials,
  probeDesktopVNCStatus,
} from "./apiDesktopVNC";
import {
  type DesktopViewNotice,
  type DesktopViewPhase,
  missesCredential,
  notListeningActionKey,
  noticeForProbeError,
  noticeForRFBEvent,
  noticeForSessionError,
  noticeForSocketFailure,
  screenSharingNotice,
} from "./desktopViewState";
import "./desktopView.css";

/**
 * Remote-screen dock panel (方案 C, M2): read-only viewing of a node's screen.
 *
 * Shape of the connection, and why:
 *
 *   probe (node proxy) → ticket (center) → media WebSocket (center) → RFB
 *
 * The center terminates the socket — the relay forward path has no Hijack, so a WS
 * upgrade cannot be proxied through /control/nodes/{id}/proxy. Only the two NODE-scoped
 * calls go through the proxy, which is why they are separate functions in
 * apiDesktopVNC and why /desktop/vnc is center-local in apiClient.
 *
 * READ-ONLY is enforced three ways, because noVNC would otherwise send input:
 *   1. `viewOnly: true` in the RFB options — drops pointer/wheel/keyboard events
 *      before they are encoded (rfb.js `_sendMouse`/`_sendWheel`/`sendKey` all return
 *      early when `_viewOnly` is set).
 *   2. `installInputBlocker` below — a capture-phase listener on the canvas that
 *      stops pointer/key events even if a later noVNC version lost that early return.
 *      This panel must never become a remote-control surface by accident.
 *   3. No password input, no "send ctrl-alt-del", no clipboard sync: the panel's
 *      only upstream bytes are RFB's own framing handshake and update requests.
 *
 * noVNC itself is loaded with `await import("@novnc/novnc")` (same pattern as
 * DiagramBlock's plantuml-encoder) so its ~180 KB never enters the main bundle — the
 * chunk is fetched only when a user actually opens this tab AND presses Start.
 */
export interface DesktopPanelProps {
  token?: string | null;
}

const PHASE_MESSAGE_KEY: Record<DesktopViewPhase, string> = {
  idle: "desktopView.idleHint",
  checking: "desktopView.checking",
  connecting: "desktopView.connecting",
  live: "desktopView.live",
  ended: "desktopView.ended",
  failed: "",
};

export function DesktopPanel({ token }: DesktopPanelProps) {
  const { t } = useI18n();
  const nodeID = useNodeContextStore((state) => state.nodeID);
  const nodeName = useNodeContextStore((state) => state.nodeName);

  const [phase, setPhase] = useState<DesktopViewPhase>("idle");
  const [notice, setNotice] = useState<DesktopViewNotice | null>(null);
  const [status, setStatus] = useState<DesktopVNCStatus | null>(null);
  const [credentialWarning, setCredentialWarning] = useState(false);

  const canvasRef = useRef<HTMLDivElement | null>(null);
  const rfbRef = useRef<RFBType | null>(null);
  // Guard against a stale session's handlers writing state after a newer attempt
  // started (the user pressing Retry while the old socket is still dying).
  const attemptRef = useRef(0);

  const teardown = useCallback(() => {
    const rfb = rfbRef.current;
    rfbRef.current = null;
    if (rfb) {
      try {
        rfb.disconnect();
      } catch {
        // A socket that never finished connecting throws on disconnect; the RFB
        // object is discarded either way, so there is nothing to recover.
      }
    }
    if (canvasRef.current) {
      canvasRef.current.replaceChildren();
    }
  }, []);

  // Unmount must close the socket: leaving it open would keep a relay TCP stream to
  // the node's 5900 alive after the user closed the dock (and the audit row "open").
  useEffect(() => () => teardown(), [teardown]);

  // Switching node invalidates everything on screen: the current stream belongs to
  // the previous machine, and continuing to show it would mislabel one node's screen
  // as another's.
  useEffect(() => {
    attemptRef.current += 1;
    teardown();
    setPhase("idle");
    setNotice(null);
    setStatus(null);
    setCredentialWarning(false);
  }, [nodeID, teardown]);

  const connect = useCallback(async () => {
    const attempt = (attemptRef.current += 1);
    teardown();
    setNotice(null);
    setPhase("checking");
    setStatus(null);
    setCredentialWarning(false);

    const isCurrent = () => attemptRef.current === attempt;

    // 1. Ask the node whether its own Screen Sharing is listening. Without this the
    //    failure mode a user actually hits (Screen Sharing off) would arrive as an
    //    unexplained socket close.
    let probe: DesktopVNCStatus;
    try {
      probe = await probeDesktopVNCStatus(token ?? null);
    } catch (err) {
      if (!isCurrent()) return;
      setNotice(noticeForProbeError(err));
      setPhase("failed");
      return;
    }
    if (!isCurrent()) return;
    setStatus(probe);
    setCredentialWarning(missesCredential(probe));

    const blocked = screenSharingNotice(probe);
    if (blocked) {
      setNotice(blocked);
      setPhase("failed");
      return;
    }

    // 2. Release the node's RFB password when it has one. There is no password input:
    //    the credential belongs to the node (GODEX_DESKTOP_VNC_PASSWORD). If the node
    //    has none we still try — an RFB server using security type "None" accepts the
    //    viewer, and a server that does not will say so via `credentialsrequired`.
    let credentials: { username?: string; password?: string } | undefined;
    if (probe.configured) {
      try {
        const released = await fetchDesktopVNCCredentials(token ?? null);
        if (released.configured && released.password) {
          credentials = { username: released.username ?? "", password: released.password };
        }
      } catch {
        // Non-fatal: fall through and let the RFB handshake answer. A credential that
        // cannot be released is reported by `credentialsrequired` (an instruction),
        // which is more accurate than a probe-time guess.
      }
      if (!isCurrent()) return;
    }

    // 3. Mint the single-use ticket (the center's signaling half).
    let session: DesktopVNCSession;
    try {
      session = await createDesktopVNCSession(token ?? null);
    } catch (err) {
      if (!isCurrent()) return;
      setNotice(noticeForSessionError(err));
      setPhase("failed");
      return;
    }
    if (!isCurrent()) return;
    setPhase("connecting");

    // 4. Lazy-load the viewer. This is the only place the heavy module is imported, so
    //    its chunk is fetched per connect attempt and cached by the browser afterwards.
    let RFB: typeof RFBType;
    try {
      RFB = (await import("@novnc/novnc")).default;
    } catch (err) {
      if (!isCurrent()) return;
      setNotice({ kind: "upgrade-failed", detail: err instanceof Error ? err.message : String(err) });
      setPhase("failed");
      return;
    }
    if (!isCurrent()) return;

    const host = canvasRef.current;
    if (!host) return;

    let rfb: RFBType;
    try {
      rfb = new RFB(host, desktopVNCWebSocketURL(session), {
        credentials,
        // shared=true asks the Mac to keep any other connected viewer: this panel is a
        // watcher, not the owner of the screen, so it must not take the session over.
        shared: true,
      });
    } catch (err) {
      setNotice({ kind: "upgrade-failed", detail: err instanceof Error ? err.message : String(err) });
      setPhase("failed");
      return;
    }
    rfbRef.current = rfb;
    // Read-only, set as early as possible: `viewOnly` also ungrabs the keyboard
    // listener noVNC attaches at connect time, so this must precede the handshake.
    rfb.viewOnly = true;
    rfb.focusOnClick = false;
    rfb.scaleViewport = true;
    rfb.clipViewport = false;
    // Never ask the server to resize its framebuffer for us: a viewer that changes the
    // remote geometry would alter the machine it is supposed to be watching.
    rfb.resizeSession = false;

    installInputBlocker(host);

    rfb.addEventListener("connect", () => {
      if (!isCurrent()) return;
      setPhase("live");
    });
    rfb.addEventListener("credentialsrequired", () => {
      if (!isCurrent()) return;
      setNotice(noticeForRFBEvent("credentialsrequired"));
      rfb.disconnect();
      setPhase("failed");
    });
    rfb.addEventListener("securityfailure", (event) => {
      if (!isCurrent()) return;
      const detail = (event as CustomEvent<{ status?: number; reason?: string }>).detail;
      setNotice(noticeForRFBEvent("securityfailure", detail?.reason ?? sessionSecurityStatus(detail?.status)));
      setPhase("failed");
    });
    rfb.addEventListener("disconnect", (event) => {
      if (!isCurrent()) return;
      const clean = (event as CustomEvent<{ clean?: boolean }>).detail?.clean;
      // A disconnect we asked for is not news; only report a real drop.
      if (clean) {
        setPhase("ended");
        return;
      }
      // Ask the node why, so "Screen Sharing was turned off mid-session" is told apart
      // from "this instance has no hop to that node" (a topology fact) and from "the
      // center could not open a stream to a node it can reach" (a forward_allow refusal).
      // The ticket's reachable_through is the only one of those three the socket itself
      // cannot report: a WS refused before the upgrade reaches the browser as code 1006
      // with no body.
      void probeDesktopVNCStatus(token ?? null)
        .then((after) => {
          if (!isCurrent()) return;
          setStatus(after);
          setNotice(noticeForSocketFailure(after, undefined, session));
        })
        .catch(() => {
          if (!isCurrent()) return;
          setNotice(noticeForSocketFailure(null, undefined, session));
        })
        .finally(() => {
          if (isCurrent()) setPhase("failed");
        });
    });
  }, [teardown, token]);

  const stop = useCallback(() => {
    attemptRef.current += 1;
    teardown();
    setPhase("idle");
    setNotice(null);
  }, [teardown]);

  const busy = phase === "checking" || phase === "connecting";
  const running = phase === "connecting" || phase === "live";

  return (
    <div className="desktop-view-panel" data-testid="desktop-view-panel">
      <div className="desktop-view-header">
        <Space size={6} align="center">
          <DesktopOutlined />
          <Typography.Text strong>{t("desktopView.title")}</Typography.Text>
          <Tag color="blue">{t("desktopView.readOnlyBadge")}</Tag>
        </Space>
        <Space size={4}>
          {running ? (
            <Button size="small" icon={<StopOutlined />} onClick={stop} data-testid="desktop-view-stop">
              {t("desktopView.stop")}
            </Button>
          ) : (
            <Button
              size="small"
              type="primary"
              icon={phase === "failed" ? <ReloadOutlined /> : <DesktopOutlined />}
              loading={busy}
              onClick={() => void connect()}
              data-testid="desktop-view-start"
            >
              {phase === "failed" ? t("desktopView.retry") : t("desktopView.start")}
            </Button>
          )}
        </Space>
      </div>
      <div className="desktop-view-meta">
        <Typography.Text type="secondary" className="desktop-view-subtitle">
          {t("desktopView.subtitle")}
        </Typography.Text>
        <div className="desktop-view-targets">
          <Tag>{t("desktopView.nodeLabel", { node: nodeID ? nodeName || nodeID : t("desktopView.localNode") })}</Tag>
          {status?.target ? <Tag>{t("desktopView.target", { target: status.target })}</Tag> : null}
          {/* The connection state lives here, not in the stage placeholder: that
              overlay is unmounted once `phase === "live"` so it can stop covering the
              canvas, which would otherwise leave a live view with NO status text at
              all — indistinguishable from a frozen one.

              ONE tag covers checking/connecting/live on purpose. Two tags (a
              live-only one plus a phase one) both rendered "Screen connected" once
              live, so the meta row showed the same status twice. */}
          {phase === "checking" || phase === "connecting" || phase === "live" ? (
            <Tag
              color={phase === "live" ? "green" : "default"}
              data-testid="desktop-view-status"
              data-phase={phase}
            >
              {t(PHASE_MESSAGE_KEY[phase])}
            </Tag>
          ) : null}
        </div>
      </div>

      {notice ? <NoticeCard notice={notice} /> : null}
      {credentialWarning && !notice ? (
        <Alert
          type="info"
          showIcon
          message={t("desktopView.noCredential")}
          description={t("desktopView.noCredentialAction")}
          data-testid="desktop-view-credential-warning"
        />
      ) : null}

      <div className="desktop-view-stage">
        {/* noVNC renders its own canvas into this host element. */}
        <div
          className="desktop-view-canvas-host"
          ref={canvasRef}
          role="img"
          aria-label={t("desktopView.frameLabel")}
          data-testid="desktop-view-canvas"
        />
        {phase !== "live" ? (
          <div className="desktop-view-placeholder">
            {busy ? <Spin size="small" /> : null}
            <span>{PHASE_MESSAGE_KEY[phase] ? t(PHASE_MESSAGE_KEY[phase]) : t("desktopView.readOnlyNote")}</span>
          </div>
        ) : null}
      </div>
      <Typography.Text type="secondary" className="desktop-view-footnote">
        {t("desktopView.readOnlyNote")}
      </Typography.Text>
    </div>
  );
}

function NoticeCard({ notice }: { notice: DesktopViewNotice }) {
  const { t } = useI18n();
  const text = noticeText(notice, t);
  return (
    <Alert
      type={notice.kind === "not-listening" || notice.kind === "no-credential" ? "warning" : "error"}
      showIcon
      message={text.message}
      description={
        <Space direction="vertical" size={2}>
          {text.action ? <span>{text.action}</span> : null}
          {notice.detail ? (
            <Typography.Text type="secondary" className="desktop-view-detail">
              {t("desktopView.serverDetail", { detail: notice.detail })}
            </Typography.Text>
          ) : null}
        </Space>
      }
      data-testid={`desktop-view-notice-${notice.kind}`}
    />
  );
}

/** noticeText turns a notice kind into the two strings the Alert shows. */
export function noticeText(
  notice: DesktopViewNotice,
  t: (key: string, vars?: Record<string, string | number>, fallback?: string) => string,
): { message: string; action?: string } {
  switch (notice.kind) {
    case "not-listening":
      // The action names the fix for the TARGET machine's OS: macOS switches its
      // built-in server on, Linux/Windows install one. Showing the macOS sentence for
      // a Linux node pointed an operator at a settings pane that does not exist.
      return { message: t("desktopView.notListening"), action: t(notListeningActionKey(notice.os)) };
    case "no-credential":
      return { message: t("desktopView.noCredential"), action: t("desktopView.noCredentialAction") };
    case "forward-denied":
      return {
        message: t("desktopView.forwardDenied"),
        action: t("desktopView.forwardDeniedAction", { target: notice.target ?? "" }),
      };
    case "node-not-local":
      // Deliberately mentions control.forward_allow ONLY to say not to touch it: the
      // previous wording sent the operator to that setting for a failure it cannot
      // cause, and they went looking there.
      return { message: t("desktopView.nodeNotLocal"), action: t("desktopView.nodeNotLocalAction") };
    case "forbidden":
      return { message: t("desktopView.forbidden") };
    case "session-expired":
      return { message: t("desktopView.sessionExpired"), action: t("desktopView.sessionExpiredAction") };
    case "security-failed":
      return { message: t("desktopView.securityFailed"), action: t("desktopView.securityFailedAction") };
    case "socket-closed":
      return { message: t("desktopView.socketClosed"), action: t("desktopView.socketClosedHint") };
    case "probe-failed":
      return { message: t("desktopView.probeFailed"), action: t("desktopView.probeFailedAction") };
    case "upgrade-failed":
    default:
      return { message: t("desktopView.upgradeFailed"), action: t("desktopView.upgradeFailedAction") };
  }
}

/** NoVNC reports RFB security failures as a numeric status; name it for the reader. */
function sessionSecurityStatus(status?: number): string | undefined {
  if (status === undefined) return undefined;
  return `RFB security status ${status}`;
}

/**
 * installInputBlocker drops pointer and key events on the viewer's canvas.
 *
 * Defence in depth, not the primary switch: noVNC's `viewOnly` already returns early
 * in `_sendMouse`/`_sendWheel`/`sendKey`. This listener exists because the consequence
 * of that internal flag regressing (a version bump, a fork) would be this panel
 * silently becoming a remote-control surface — the one thing the feature promises it
 * is not. Capture phase so it runs before noVNC's own handlers.
 */
function installInputBlocker(host: HTMLElement) {
  const block = (event: Event) => {
    event.stopImmediatePropagation();
    // Not preventable in every case (keydown on a focused canvas is), but stopping
    // propagation is what keeps it away from noVNC's listeners.
  };
  for (const type of [
    "pointerdown",
    "pointerup",
    "pointermove",
    "mousedown",
    "mouseup",
    "mousemove",
    "click",
    "dblclick",
    "contextmenu",
    "wheel",
  ]) {
    host.addEventListener(type, block, { capture: true });
  }
}

export default DesktopPanel;
