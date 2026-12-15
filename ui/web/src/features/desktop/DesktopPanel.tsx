import { useCallback, useEffect, useRef, useState } from "react";
import { Alert, Button, Popconfirm, Space, Spin, Tag, Typography } from "antd";
import { FullscreenExitOutlined, FullscreenOutlined, ReloadOutlined, StopOutlined, DesktopOutlined } from "@ant-design/icons";
import type RFBType from "@novnc/novnc";
import { useI18n } from "../../i18n";
import { getConfigView, updateConfig } from "../../lib/api";
import { useNodeContextStore } from "../../store/nodeContext";
import {
  type DesktopVNCSession,
  type DesktopVNCStatus,
  createDesktopVNCSession,
  desktopVNCWebSocketURL,
  fetchDesktopVNCCredentials,
  probeDesktopVNCStatus,
  startDesktopVNC,
} from "./apiDesktopVNC";
import {
  type DesktopViewNotice,
  type DesktopViewPhase,
  notListeningActionKey,
  noticeForProbeError,
  noticeForRFBEvent,
  noticeForSessionError,
  noticeForSocketFailure,
  screenSharingNotice,
} from "./desktopViewState";
import "./desktopView.css";

// Keep the same noVNC host mounted when switching between dock and window.
// The center terminates the WebSocket, while probes and credentials use the node proxy.
export interface DesktopPanelProps {
  token?: string | null;
}

const PHASE_MESSAGE_KEY: Record<DesktopViewPhase, string> = {
  idle: "desktopView.idleHint",
  checking: "desktopView.checking",
  preparing: "desktopView.preparing",
  connecting: "desktopView.connecting",
  live: "desktopView.live",
  ended: "desktopView.ended",
  failed: "",
};

export function DesktopPanel({ token }: DesktopPanelProps) {
  const { t } = useI18n();
  const nodeID = useNodeContextStore((state) => state.nodeID);
  const nodeName = useNodeContextStore((state) => state.nodeName);

  const [controlling, setControlling] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const [phase, setPhase] = useState<DesktopViewPhase>("idle");
  const [notice, setNotice] = useState<DesktopViewNotice | null>(null);
  const [status, setStatus] = useState<DesktopVNCStatus | null>(null);

  const canvasRef = useRef<HTMLDivElement | null>(null);
  const rfbRef = useRef<RFBType | null>(null);
  // Guard against a stale session's handlers writing state after a newer attempt
  // started (the user pressing Retry while the old socket is still dying).
  const attemptRef = useRef(0);
  const setupRef = useRef<AbortController | null>(null);

  const setControl = useCallback((enabled: boolean) => {
    const rfb = rfbRef.current;
    if (!rfb) return;
    rfb.viewOnly = !enabled;
    rfb.focusOnClick = enabled;
    if (enabled) rfb.focus({ preventScroll: true });
    else rfb.blur();
    setControlling(enabled);
  }, []);

  const teardown = useCallback(() => {
    setupRef.current?.abort();
    setupRef.current = null;
    setControlling(false);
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
  useEffect(() => () => {
    attemptRef.current += 1;
    teardown();
  }, [teardown]);

  useEffect(() => {
    if (!expanded) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented) return;
      event.preventDefault();
      setExpanded(false);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [expanded]);

  // Switching node invalidates everything on screen: the current stream belongs to
  // the previous machine, and continuing to show it would mislabel one node's screen
  // as another's.
  useEffect(() => {
    attemptRef.current += 1;
    teardown();
    setPhase("idle");
    setNotice(null);
    setExpanded(false);
    setStatus(null);
  }, [nodeID, token, teardown]);

  const connect = useCallback(async (action?: "allow" | "start" | "install") => {
    const attempt = (attemptRef.current += 1);
    teardown();
    setNotice(null);
    setPhase("checking");
    setStatus(null);

    const isCurrent = () => attemptRef.current === attempt && useNodeContextStore.getState().nodeID === nodeID;

    // Ask the node whether its own Screen Sharing is listening. Without this the
    //    failure mode a user actually hits (Screen Sharing off) would arrive as an
    //    unexplained socket close.
    let probe: DesktopVNCStatus;
    try {
      if (action === "allow") {
        // Use the normal config write route so its authorization and live reload apply.
        const config = await getConfigView(token ?? null);
        if (!isCurrent()) return;
        const key = "control.forward_allow";
        const rules = config.stored_values[key] ?? [];
        const source = config.fields[key]?.source;
        if (!Array.isArray(rules) || source === "env" || source === "dotenv") {
          setNotice({ kind: "forward-denied", target: "127.0.0.1:5900", detail: t("desktopView.allowFailed") });
          setPhase("failed");
          return;
        }
        await updateConfig(token ?? null, {
          values: { [key]: Array.from(new Set([...rules, "127.0.0.1:5900"])) },
        });
        if (!isCurrent()) return;
      }
      probe = await probeDesktopVNCStatus(token ?? null);
    } catch (err) {
      if (!isCurrent()) return;
      setNotice(noticeForProbeError(err));
      setPhase("failed");
      return;
    }
    if (!isCurrent()) return;
    setStatus(probe);

    const blocked = screenSharingNotice(probe);
    let credentials: { username?: string; password?: string } | undefined;
    if (blocked) {
      if (blocked.kind === "not-listening" && probe.setup && action === probe.setup) {
        try {
          setPhase("preparing");
          const setup = new AbortController();
          setupRef.current = setup;
          const started = await startDesktopVNC(token ?? null, action === "install", setup.signal);
          if (!isCurrent()) return;
          setupRef.current = null;
          credentials = { password: started.password };
        } catch (err) {
          if (!isCurrent()) return;
          setNotice({ ...blocked, detail: err instanceof Error ? err.message : String(err) });
          setPhase("failed");
          return;
        }
      } else {
        if (action === "allow" && blocked.kind === "forward-denied") blocked.detail = t("desktopView.allowFailed");
        setNotice(blocked);
        setPhase("failed");
        return;
      }
    } else if (probe.configured) {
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

    // Mint the single-use ticket (the center's signaling half).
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

    // Keep noVNC out of the initial chat bundle.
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

    let connected = false;

    rfb.addEventListener("connect", () => {
      if (!isCurrent()) return;
      connected = true;
      setPhase("live");
    });
    rfb.addEventListener("credentialsrequired", () => {
      if (!isCurrent()) return;
      attemptRef.current += 1;
      setNotice(noticeForRFBEvent("credentialsrequired"));
      rfb.disconnect();
      setPhase("failed");
    });
    rfb.addEventListener("securityfailure", (event) => {
      if (!isCurrent()) return;
      attemptRef.current += 1;
      const detail = (event as CustomEvent<{ status?: number; reason?: string }>).detail;
      setNotice(noticeForRFBEvent("securityfailure", detail?.reason ?? sessionSecurityStatus(detail?.status)));
      setPhase("failed");
    });
    rfb.addEventListener("disconnect", (event) => {
      if (!isCurrent()) return;
      setControlling(false);
      const clean = (event as CustomEvent<{ clean?: boolean }>).detail?.clean;
      // A disconnect we asked for is not news; only report a real drop.
      if (clean) {
        setPhase("ended");
        return;
      }
      if (connected) {
        setNotice(noticeForRFBEvent("disconnect"));
        setPhase("failed");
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
  }, [nodeID, teardown, token, t]);

  const stop = useCallback(() => {
    attemptRef.current += 1;
    teardown();
    setPhase("idle");
    setNotice(null);
    setStatus(null);
  }, [teardown]);

  // A reachable TCP port may never send an RFB greeting. Socket keepalives
  // alone cannot distinguish that case from a healthy static desktop.
  useEffect(() => {
    if (phase !== "connecting") return;
    const timeout = window.setTimeout(() => {
      attemptRef.current += 1;
      teardown();
      setNotice({ kind: "upgrade-failed", detail: t("desktopView.handshakeTimeout") });
      setPhase("failed");
    }, 30_000);
    return () => window.clearTimeout(timeout);
  }, [phase, t, teardown]);

  const busy = phase === "checking" || phase === "preparing" || phase === "connecting";
  const running = busy || phase === "live";
  const setup = notice?.kind === "not-listening" ? status?.setup : undefined;

  return (
    <div className="desktop-view-panel" data-expanded={expanded} data-testid="desktop-view-panel">
      <div className="desktop-view-header">
        <div className="desktop-view-heading">
          <DesktopOutlined />
          <Typography.Text strong ellipsis title={nodeName || nodeID || t("desktopView.localNode")}>
            {nodeName || nodeID || t("desktopView.localNode")}
          </Typography.Text>
          {phase === "live" && (
            <Tag color="green" data-testid="desktop-view-status" data-phase={phase}>
              {t("desktopView.live")}
            </Tag>
          )}
        </div>
        <Space size={4}>
          {phase === "live" && (
            <Button
              size="small"
              type={controlling ? "primary" : "default"}
              aria-pressed={controlling}
              title={t(controlling ? "desktopView.controlHint" : "desktopView.readOnlyNote")}
              onClick={() => setControl(!controlling)}
              data-testid="desktop-view-control"
            >
              {t(controlling ? "desktopView.release" : "desktopView.control")}
            </Button>
          )}
          {running ? (
            <Button size="small" icon={<StopOutlined />} onClick={stop} data-testid="desktop-view-stop">
              {t("desktopView.stop")}
            </Button>
          ) : (
            <Button
              size="small"
              type="primary"
              icon={phase === "failed" ? <ReloadOutlined /> : <DesktopOutlined />}
              onClick={() => void connect()}
              data-testid="desktop-view-start"
            >
              {phase === "failed" ? t("desktopView.retry") : t("desktopView.start")}
            </Button>
          )}
          <Button
            size="small"
            title={t(expanded ? "desktopView.dock" : "desktopView.expand")}
            aria-label={t(expanded ? "desktopView.dock" : "desktopView.expand")}
            icon={expanded ? <FullscreenExitOutlined /> : <FullscreenOutlined />}
            onClick={() => {
              setExpanded(!expanded);
              if (controlling) rfbRef.current?.focus({ preventScroll: true });
            }}
            data-testid="desktop-view-expand"
          />
        </Space>
      </div>
      {notice && (
        <NoticeCard notice={notice} setup={setup}>
          {notice.kind === "forward-denied" && status?.forward_allowed === false && (
            <Popconfirm title={t("desktopView.confirmAllow")} onConfirm={() => void connect("allow")}>
              <Button size="small" data-testid="desktop-view-allow">{t("desktopView.allow")}</Button>
            </Popconfirm>
          )}
          {setup && (
            <Popconfirm
              title={t(setup === "install" ? "desktopView.confirmInstall" : "desktopView.confirmStart")}
              onConfirm={() => void connect(setup)}
            >
              <Button size="small" data-testid="desktop-view-setup">
                {t(setup === "install" ? "desktopView.install" : "desktopView.startX11")}
              </Button>
            </Popconfirm>
          )}
        </NoticeCard>
      )}
      <div className="desktop-view-stage">
        {/* noVNC renders its own canvas into this host element. */}
        <div
          className="desktop-view-canvas-host"
          ref={canvasRef}
          role={controlling ? "application" : "img"}
          data-control={controlling}
          aria-label={t(controlling ? "desktopView.controlHint" : "desktopView.frameLabel")}
          data-testid="desktop-view-canvas"
        />
        {phase !== "live" ? (
          <div className="desktop-view-placeholder">
            {busy ? <Spin size="small" /> : null}
            {PHASE_MESSAGE_KEY[phase] && <span>{t(PHASE_MESSAGE_KEY[phase])}</span>}
          </div>
        ) : null}
      </div>
    </div>
  );
}

function NoticeCard({ notice, setup, children }: {
  notice: DesktopViewNotice;
  setup?: DesktopVNCStatus["setup"];
  children: React.ReactNode;
}) {
  const { t } = useI18n();
  const text = noticeText(notice, t);
  return (
    <Alert
      type={notice.kind === "not-listening" || notice.kind === "no-credential" ? "warning" : "error"}
      showIcon
      message={text.message}
      description={
        <Space direction="vertical" size={2}>
          {setup ? <span>{t("desktopView.setupHint")}</span> : text.action && <span>{text.action}</span>}
          {children}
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

export default DesktopPanel;
