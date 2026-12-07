import { useEffect, useMemo, useRef, useState } from "react";
import { Alert, Button, Input, Segmented, Space, Spin, Tooltip, Typography } from "antd";
import { ReloadOutlined, ExportOutlined, ChromeOutlined } from "@ant-design/icons";
import { useI18n } from "../../i18n";
import { previewStaticUrl } from "../../lib/previewUrl";

/**
 * Web App Preview dock panel.
 *
 * Two modes, auto-detected from the address bar input:
 *   - Static: serves files from the session workspace (local or SSH) via
 *     /api/preview/static/{path} with SPA fallback to index.html. Input is a
 *     workspace-relative path such as "/" or "/index.html".
 *   - Dev server: reverse-proxies a dev server running on 127.0.0.1:{port}
 *     via /api/preview/proxy/{port}/ (vite dev on 5173, etc.). Input is a
 *     port ("5173", ":5173") or a localhost URL ("http://localhost:5173").
 *
 * The iframe cannot attach an Authorization header, so when the server
 * requires a web token it is forwarded as a ?token= query parameter.
 */
export type PreviewPanelProps = {
  /** Session working directory used as the static preview root. */
  workspaceDir?: string;
  /** Web token forwarded as ?token= when the server requires auth. */
  token?: string | null;
  /**
   * Controlled address. When provided, the parent owns the address so a link
   * in the conversation can drive the panel; omit it and the panel keeps its
   * own state starting at "/" exactly as before.
   *
   * It is deliberately NOT a pure controlled input: the panel keeps rendering
   * its own draft and only adopts `address` when the parent pushes a NEW
   * request (see addressRequestId). That way a user who types over the address
   * bar is not snapped back to the last clicked link on every parent render.
   */
  address?: string;
  /** Notified on every user edit of the address bar, so the parent can stay in sync. */
  onAddressChange?: (address: string) => void;
  /**
   * Monotonic id for the parent's "open this address" requests. Required to
   * re-open the SAME address after the user navigated the panel elsewhere —
   * comparing the address string alone cannot see a repeated request.
   */
  addressRequestId?: number;
};

type AddressTarget =
  | { kind: "static"; path: string }
  | { kind: "dev"; port: string }
  | { kind: "url"; url: string };

type DeviceWidth = "desktop" | "tablet" | "mobile";

const DEVICE_WIDTHS: Record<DeviceWidth, string> = {
  desktop: "100%",
  tablet: "768px",
  mobile: "390px",
};

const DEVICE_OPTIONS: Array<{ value: DeviceWidth; label: string }> = [
  { value: "desktop", label: "Desktop" },
  { value: "tablet", label: "Tablet" },
  { value: "mobile", label: "Mobile" },
];

/**
 * How long an iframe may stay silent before the panel stops pretending it is
 * still loading. A frame refused by X-Frame-Options / CSP is reported by the
 * browser as a document that either never finishes or renders its own error
 * text, so a timeout is the only signal available to us.
 */
export const PREVIEW_LOAD_TIMEOUT_MS = 10_000;

type LoadState = "loading" | "ready" | "failed";

export function parsePreviewAddress(input: string): AddressTarget {
  const trimmed = input.trim();
  const urlMatch = trimmed.match(/^https?:\/\/(?:localhost|127\.0\.0\.1):(\d+)(?:\/.*)?$/i);
  if (urlMatch) return { kind: "dev", port: urlMatch[1] };
  if (/^https?:\/\//i.test(trimmed)) return { kind: "url", url: trimmed };
  const colonPort = trimmed.match(/^:(\d+)$/);
  if (colonPort) return { kind: "dev", port: colonPort[1] };
  if (/^\d+$/.test(trimmed)) return { kind: "dev", port: trimmed };
  const path = trimmed.startsWith("/") ? trimmed : `/${trimmed}`;
  return { kind: "static", path };
}

export function buildPreviewSrc(
  target: AddressTarget,
  opts: { workspaceDir?: string; token?: string | null; reloadKey?: number }
): string {
  const params = new URLSearchParams();
  if (opts.token) params.set("token", opts.token);
  if (typeof opts.reloadKey === "number" && opts.reloadKey > 0) params.set("_", String(opts.reloadKey));
  const qs = params.toString();

  if (target.kind === "static") {
    // The `/api` prefix for this route is owned by lib/previewUrl: it is what pushes
    // the request past the webui's SPA fallback and onto the API mux.
    // encodePath: false — the address bar value is already a URL path segment form
    // (`%20` stays `%20`), so the panel must not re-encode what the user typed.
    return previewStaticUrl({
      path: target.path === "/" ? "" : target.path.replace(/^\//, ""),
      root: opts.workspaceDir,
      token: opts.token,
      params: { _: typeof opts.reloadKey === "number" && opts.reloadKey > 0 ? opts.reloadKey : null },
      encodePath: false,
    });
  }
  if (target.kind === "url") {
    // External URL: embed directly (server-side /preview/http proxy not
    // needed; most sites without X-Frame-Options restrictions render fine).
    return target.url;
  }
  return `/api/preview/proxy/${target.port}/${qs ? `?${qs}` : ""}`;
}

/**
 * Key of one "open this address" request. Kept as a pure function (rather than
 * inline in the effect) so the "a repeated request must re-apply, an unrelated
 * re-render must not" rule is testable without a DOM.
 */
export function previewAddressRequestKey(address: string | undefined, requestId: number | undefined): string | null {
  if (address === undefined) {
    return null;
  }
  return `${requestId ?? 0}\u0000${address}`;
}

export function PreviewPanel({ workspaceDir, token, address: controlledAddress, onAddressChange, addressRequestId }: PreviewPanelProps) {
  const { t } = useI18n();
  // The address bar edits this draft; the parent's request only overwrites it
  // when it is a NEW request (see the effect below).
  const [address, setAddress] = useState(controlledAddress ?? "/");
  const [device, setDevice] = useState<DeviceWidth>("desktop");
  const [reloadKey, setReloadKey] = useState(0);
  const [loadState, setLoadState] = useState<LoadState>("loading");

  // Last parent request already merged into the draft. Null until one arrives.
  const appliedRequestKey = useRef<string | null>(null);
  const requestKey = previewAddressRequestKey(controlledAddress, addressRequestId);

  useEffect(() => {
    if (requestKey === null || requestKey === appliedRequestKey.current) {
      return;
    }
    appliedRequestKey.current = requestKey;
    // A new request replaces whatever is in the bar, including a manual address:
    // clicking a link is an explicit "show me THIS" instruction.
    setAddress(controlledAddress ?? "/");
  }, [requestKey, controlledAddress]);

  const target = useMemo(() => parsePreviewAddress(address), [address]);
  const src = useMemo(
    () => buildPreviewSrc(target, { workspaceDir, token, reloadKey }),
    [target, workspaceDir, token, reloadKey]
  );
  const isDev = target.kind === "dev";
  const isExternalURL = target.kind === "url";

  // Every new src starts a fresh load attempt: show the spinner, then either the
  // frame's own load event or the timeout decides.
  useEffect(() => {
    setLoadState("loading");
    const timer = window.setTimeout(() => {
      setLoadState((current) => (current === "ready" ? current : "failed"));
    }, PREVIEW_LOAD_TIMEOUT_MS);
    return () => window.clearTimeout(timer);
  }, [src]);

  const refresh = () => setReloadKey((k) => k + 1);
  const openInNewWindow = () => {
    window.open(src, "_blank", "noopener,noreferrer");
  };
  const updateAddress = (next: string) => {
    setAddress(next);
    onAddressChange?.(next);
  };

  return (
    <div style={{ display: "flex", flexDirection: "column", height: "100%", minHeight: 0 }}>
      <Space.Compact style={{ padding: "8px 8px 4px", width: "100%" }}>
        <Input
          aria-label="Preview address"
          value={address}
          onChange={(e) => updateAddress(e.target.value)}
          onPressEnter={refresh}
          placeholder='Static path ("/") or dev server port ("5173")'
          prefix={<ChromeOutlined />}
          allowClear
        />
        <Tooltip title="Reload">
          <Button aria-label="Reload preview" icon={<ReloadOutlined />} onClick={refresh} />
        </Tooltip>
        <Tooltip title={t("preview.openInNewWindow")}>
          <Button aria-label="Open preview in new window" icon={<ExportOutlined />} onClick={openInNewWindow} />
        </Tooltip>
      </Space.Compact>
      <Space style={{ padding: "0 8px 4px", width: "100%", justifyContent: "space-between" }}>
        <Segmented
          size="small"
          value={device}
          onChange={(v) => setDevice(v as DeviceWidth)}
          options={DEVICE_OPTIONS}
        />
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          {isDev ? `Dev server :${target.port}` : isExternalURL ? "External URL" : "Static workspace"}
        </Typography.Text>
      </Space>
      {loadState === "failed" ? (
        // Not a silent white rectangle: name the likely cause and offer the
        // escape hatch that always works.
        <div style={{ padding: "0 8px 8px" }}>
          <Alert
            type="warning"
            showIcon
            message={t("preview.embedFailedTitle")}
            description={t("preview.embedFailedHint")}
            action={
              <Button size="small" type="primary" icon={<ExportOutlined />} onClick={openInNewWindow}>
                {t("preview.openInNewWindow")}
              </Button>
            }
          />
        </div>
      ) : isExternalURL ? (
        // A blocked external frame can also load "successfully" as the browser's
        // own refusal document, which no load event can distinguish. Keep the
        // escape hatch visible for the whole lifetime of an external preview.
        <Typography.Text type="secondary" style={{ padding: "0 8px 4px", fontSize: 12 }}>
          {t("preview.externalHint")}{" "}
          <Typography.Link onClick={openInNewWindow}>{t("preview.openInNewWindow")}</Typography.Link>
        </Typography.Text>
      ) : null}
      <div
        style={{
          flex: 1,
          minHeight: 0,
          overflow: "auto",
          padding: "4px 8px 8px",
          background: "#f5f5f5",
        }}
      >
        <div
          style={{
            position: "relative",
            width: DEVICE_WIDTHS[device],
            maxWidth: "100%",
            height: "100%",
            margin: "0 auto",
            background: "#fff",
            border: "1px solid #d9d9d9",
            borderRadius: 4,
            overflow: "hidden",
          }}
        >
          {loadState === "loading" ? (
            <div
              style={{
                position: "absolute",
                inset: 0,
                display: "flex",
                flexDirection: "column",
                alignItems: "center",
                justifyContent: "center",
                gap: 8,
                background: "#fff",
                zIndex: 1,
              }}
            >
              <Spin />
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {t("preview.loading")}
              </Typography.Text>
            </div>
          ) : null}
          <iframe
            key={reloadKey}
            title="Web app preview"
            src={src}
            onLoad={() => setLoadState("ready")}
            style={{ width: "100%", height: "100%", border: "none" }}
            sandbox="allow-scripts allow-same-origin allow-forms allow-popups allow-downloads"
          />
        </div>
      </div>
    </div>
  );
}
