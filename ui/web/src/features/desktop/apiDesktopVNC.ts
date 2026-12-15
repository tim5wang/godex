import { apiURL, request } from "../../lib/apiClient";
import { useNodeContextStore } from "../../store/nodeContext";

/**
 * Client for 方案 C remote-desktop viewing (M1 backend, M2 panel).
 *
 * Probes, setup and credentials run on the target. Tickets stay on the center.
 *
 *   - GET  /desktop/vnc/status       NODE-scoped: "is this machine's Screen Sharing
 *                                    listening?" Reaches the node through
 *                                    /control/nodes/{id}/proxy (apiURL does that), so it
 *                                    always answers about the node the user is looking at.
 *   - POST /desktop/vnc/start        NODE-scoped: starts temporary X11 sharing.
 *   - POST /desktop/vnc/credentials  NODE-scoped: releases the RFB password the node reads
 *                                    from GODEX_DESKTOP_VNC_PASSWORD. There is no password
 *                                    input in this UI — the secret is the node's, and the
 *                                    panel only consumes what the operator configured.
 *   - POST /desktop/vnc/session      CENTER-scoped: mints the single-use ticket. The media
 *                                    WebSocket is terminated by the CENTER (the relay
 *                                    forward path has no Hijack, so it cannot proxy a WS
 *                                    upgrade), hence the ticket/session split.
 *
 * The media WS is NOT built here from the node proxy path on purpose: see
 * apiClient's CENTER_LOCAL_EXACT, where /desktop/vnc is listed as center-local.
 */

/** What the node answers about its own RFB server. Mirrors desktopVNCStatus in Go. */
export interface DesktopVNCStatus {
  target: string;
  listening: boolean;
  forward_allowed?: boolean;
  setup?: "start" | "install";
  /** Whether a password is configured on the node — never the password itself. */
  configured: boolean;
  /** The node's own OS (GOOS: darwin | linux | windows). Absent when unknown, which
   *  happens for a remote node: the relay hello carries no OS. */
  os?: string;
  hint?: string;
}

/** Mirrors relay.DesktopSession in Go. */
export interface DesktopVNCSession {
  session_id: string;
  node_id: string;
  target: string;
  expires_at: string;
  /** Seconds the single-use ticket stays redeemable (60 by default). */
  ticket_ttl_seconds: number;
  /** The hop this session will dial: "local" (this machine), "hub" (a node connected
   *  to this instance), "center" (a node of the center this instance belongs to), or
   *  "none" when none of the three can reach the node.
   *
   *  It exists because the media socket's refusal never reaches the browser: a WS
   *  refused before the upgrade surfaces as code 1006 with no body. Without this field
   *  the panel inferred "the node says 5900 is listening yet the socket died" →
   *  "control.forward_allow refused it", and pointed the operator at a correct setting.
   *
   *  ABSENT is meaningful and distinct from "none": it means this server is too old to
   *  answer the question (a version skew across the center/node boundary), so the panel
   *  must keep its previous wording rather than claim a topology it was not told about. */
  reachable_through?: "local" | "hub" | "center" | "none";
}

/** Mirrors the node's credential-release response. */
export interface DesktopVNCCredential {
  configured: boolean;
  target: string;
  username?: string;
  password?: string;
  hint?: string;
}

/** The node the user is currently looking at, or null for this machine. */
export function activeDesktopNodeID(): string | null {
  return useNodeContextStore.getState().nodeID;
}

/**
 * probeDesktopVNCStatus asks the target node whether its Screen Sharing server is up.
 *
 * It exists so the panel can give an actionable instruction ("turn Screen Sharing on")
 * instead of surfacing a WebSocket failure that says nothing about the cause. The node
 * answers about ITS OWN loopback: the center cannot probe a remote machine's port.
 */
export async function probeDesktopVNCStatus(token: string | null): Promise<DesktopVNCStatus> {
  return request<DesktopVNCStatus>("/desktop/vnc/status", { method: "GET" }, token);
}

/**
 * fetchDesktopVNCCredentials releases the node's RFB password.
 *
 * Called only when the status probe says a password is configured. A node without
 * GODEX_DESKTOP_VNC_PASSWORD answers `configured: false` plus a hint — that is a
 * normal, non-throwing answer, and the panel turns it into an instruction rather than
 * a password box.
 */
export async function fetchDesktopVNCCredentials(token: string | null): Promise<DesktopVNCCredential> {
  // POST: a credential release is state-changing and auditable; a GET could be fired
  // by an <img> tag or cached by a proxy.
  return request<DesktopVNCCredential>("/desktop/vnc/credentials", { method: "POST" }, token);
}

/**
 * createDesktopVNCSession mints one short-lived, single-use ticket for the media socket.
 *
 * The node is named explicitly only when a remote node is active: with none, the center
 * defaults to ITSELF (the macOS-first "watch this machine" case), and the response's
 * node_id is what the WebSocket must then present — the ticket is bound to it, so
 * guessing an id here would be refused at upgrade time.
 */
export async function createDesktopVNCSession(token: string | null): Promise<DesktopVNCSession> {
  const nodeID = activeDesktopNodeID();
  const query = nodeID ? `?node=${encodeURIComponent(nodeID)}` : "";
  return request<DesktopVNCSession>(`/desktop/vnc/session${query}`, { method: "POST" }, token);
}

/**
 * desktopVNCWebSocketURL builds the media socket address for a minted session.
 *
 * apiURL keeps /desktop/vnc on the center (center-local exact match), which is the only
 * address that can work: the center terminates the WS and pumps opaque RFB bytes into a
 * relay TCP stream. Routing it through /control/nodes/{id}/proxy would hit a forward
 * path with no Hijack and the upgrade would fail.
 */
export function desktopVNCWebSocketURL(session: DesktopVNCSession): string {
  const wsBase = window.location.origin.replace(/^http/, "ws");
  const path = apiURL(
    `/desktop/vnc?node=${encodeURIComponent(session.node_id)}&session=${encodeURIComponent(session.session_id)}`,
  );
  return `${wsBase}${path}`;
}

export function startDesktopVNC(token: string | null, install: boolean, signal: AbortSignal) {
  return request<DesktopVNCCredential>("/desktop/vnc/start", {
    method: "POST",
    body: JSON.stringify({ install }),
    signal: AbortSignal.any([signal, AbortSignal.timeout(140_000)]),
  }, token);
}
