/**
 * Classify a link target found in the conversation feed.
 *
 * Two consumers share this module so a link can never mean one thing in the
 * renderer and another in the dock:
 *   - MarkdownRenderer decides whether an <a> should open the Preview dock,
 *     the Files dock, or fall through to the browser's new-window behaviour.
 *   - ChatPageView performs the actual dock switch and, for files, the
 *     workspace containment check.
 *
 * Scope is deliberately narrow: only EXPLICIT markdown links and tool-card
 * artifact paths reach it. Plain prose is never scanned for path-shaped words,
 * because a sentence like "I edited internal/runtime/httpapi/routes_files.go"
 * would then sprout links that mostly point at files the reader never asked
 * about, and every one of them would cost a dock switch.
 */

/** Web URLs that PreviewPanel can embed in its iframe. */
export type WebLinkTarget = { kind: "web"; url: string };

/** A workspace-relative (or absolute-inside-workspace) file path. */
export type FileLinkTarget = { kind: "file"; path: string };

export type ChatLinkTarget = WebLinkTarget | FileLinkTarget | null;

const ABSOLUTE_URL = /^https?:\/\//i;

/**
 * Schemes that must never be routed into the Preview iframe. A `javascript:`
 * link written by a model would execute in the panel's origin, so anything not
 * http(s) stays with the default anchor handling.
 */
const NON_PREVIEWABLE_SCHEME = /^[a-z][a-z0-9+.-]*:/i;

/** Origins that PreviewPanel already serves through its dev-server proxy. */
const DEV_HOSTS = new Set(["localhost", "127.0.0.1", "[::1]"]);

/**
 * True when the URL is a dev server PreviewPanel proxies by port
 * (http://localhost:5173 -> "5173"). Those must go through the proxy rather
 * than the iframe, or the panel would try to reach the user's own machine
 * instead of the remote workspace node.
 */
export function isDevServerURL(url: string): boolean {
  if (!ABSOLUTE_URL.test(url)) {
    return false;
  }
  try {
    const parsed = new URL(url);
    return DEV_HOSTS.has(parsed.hostname.toLowerCase()) && /^\d+$/.test(parsed.port);
  } catch {
    return false;
  }
}

/**
 * Strip the decorations a link around a workspace file tends to pick up:
 * a `file://` scheme, a matching workspaceDir prefix, a leading `./`, and the
 * `:line`/`:line:col` suffix editors add when a path is copied from a stack
 * trace.
 */
export function normalizeWorkspaceFilePath(input: string, workspaceDir?: string): string {
  let path = input.trim();

  if (path.toLowerCase().startsWith("file://")) {
    path = path.slice("file://".length);
    // file:///abs/path keeps one leading slash; the workspace prefix (or the
    // relative-path rule below) then decides what remains.
    try {
      path = decodeURIComponent(path);
    } catch {
      // Malformed percent-encoding: keep the raw text rather than throwing.
    }
  }

  const root = workspaceDir?.trim().replace(/\/+$/, "");
  if (root) {
    if (path === root) {
      return "";
    }
    if (path.startsWith(`${root}/`)) {
      path = path.slice(root.length + 1);
    }
  }

  while (path.startsWith("./")) {
    path = path.slice(2);
  }

  // Trailing ":12" / ":12:5" is a line reference, not part of the name.
  path = path.replace(/:(\d+)(?::\d+)?$/, "");

  return path;
}

/**
 * A path is only eligible for the Files dock when it is a plain relative path.
 * Absolute paths outside the workspace, home-relative paths, URLs and
 * traversal attempts are rejected here, and the caller still probes the file
 * API before switching docks (see ChatPageView.openFileInFiles).
 */
export function isWorkspaceRelativePath(path: string): boolean {
  if (!path || path.startsWith("/") || path.startsWith("~")) {
    return false;
  }
  if (NON_PREVIEWABLE_SCHEME.test(path) || ABSOLUTE_URL.test(path)) {
    return false;
  }
  const segments = path.split("/");
  // Reject traversal and empty interior segments ("a//b") outright.
  if (segments.some((segment) => segment === ".." || segment === "")) {
    return false;
  }
  return true;
}

/**
 * Classify an href from an explicit markdown link.
 *
 * Returns null when the target is neither an embeddable web URL nor a
 * workspace-relative file path, so the caller keeps the existing behaviour
 * (open in a new window) instead of guessing.
 */
export function classifyChatLink(href: string, workspaceDir?: string): ChatLinkTarget {
  const raw = href.trim();
  if (!raw) {
    return null;
  }
  if (ABSOLUTE_URL.test(raw)) {
    // Dev-server URLs are still web links; PreviewPanel's parsePreviewAddress
    // already maps them to the proxy target, so no special casing is needed
    // beyond keeping the original URL here.
    return { kind: "web", url: raw };
  }
  // Any other scheme (mailto:, javascript:, data:, tel:) is not previewable.
  if (NON_PREVIEWABLE_SCHEME.test(raw)) {
    return null;
  }
  const path = normalizeWorkspaceFilePath(raw, workspaceDir);
  if (!isWorkspaceRelativePath(path)) {
    return null;
  }
  return { kind: "file", path };
}
