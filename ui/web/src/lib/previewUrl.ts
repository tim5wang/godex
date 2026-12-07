/**
 * The one place that knows how a preview-static URL is shaped.
 *
 * Why this file exists: the Web UI is served by `internal/runtime/webui`, which
 * forwards ONLY `/api/*` to the API mux and hands every other path to the SPA
 * (index.html). The preview routes themselves are registered prefix-free
 * (`/preview/static/...`) because they live on the API mux, so the browser must
 * ask for `/api/preview/static/...`. A hand-written `"/preview/static/..."`
 * therefore does not 404 — it silently returns index.html, and an `<img>` shows
 * a broken image instead of a network error. That is the bug this module makes
 * impossible to repeat: every caller goes through `previewStaticUrl`.
 *
 * Two prefix shapes, and they are NOT interchangeable:
 *
 *   local  → `/api` + `/preview/static/...`
 *   relay  → `/api/control/nodes/{id}/proxy` + `/preview/static/...`
 *
 * The relay form is correct without an extra `/api` after it: the center strips
 * the leading `/api`, then the bridge proxy strips `/control/nodes/{id}/proxy`,
 * and the remainder must match the node's own prefix-free httpapi routes. Adding
 * `/api` to the relay form would produce `/proxy/api/preview/static/...`, which
 * the target node does not serve.
 */

/** Absolute and anchor-only `src` values that must never be rewritten. */
const ABSOLUTE_SRC = /^(?:[a-z][a-z0-9+.-]*:|\/\/|#)/i;

/** True for `http(s):`, `data:`, `blob:`, `mailto:`, protocol-relative and `#` sources. */
export function isAbsoluteImageSrc(src: string): boolean {
  return ABSOLUTE_SRC.test(src);
}

/**
 * Prefix for any API route reached from the browser, in both execution modes.
 *
 * - local: `/api`, because the webui only forwards `/api/*` to the API mux.
 * - relay: `/api/control/nodes/{id}/proxy`, which the center forwards to the
 *   target node's own (prefix-free) routes.
 */
export function apiPrefix(relayNode?: string): string {
  return relayNode ? `/api/control/nodes/${encodeURIComponent(relayNode)}/proxy` : "/api";
}

/** Percent-encode a workspace-relative path segment by segment, keeping `/`. */
export function encodePreviewPath(path: string): string {
  return path.split("/").map(encodeURIComponent).join("/");
}

export interface PreviewStaticUrlOptions {
  /** Path relative to the workspace root (or to `root`), decoded, no leading `/`. */
  path: string;
  /** Workspace root forwarded as `?root=`; omitted when empty ("." means server default). */
  root?: string | null;
  /**
   * Web token. Omit it on a deployment without one: the preview route fails open
   * (operator identity) and an empty `?token=` would be noise.
   */
  token?: string | null;
  /** Relay node id: route through the center proxy to that node. */
  relayNode?: string;
  /** Extra query parameters, e.g. a cache-busting `_`. */
  params?: Record<string, string | number | null | undefined>;
  /**
   * `false` keeps `path` in the URL form the caller already has (the Preview
   * dock address bar types an address, which may already be percent-encoded).
   * Defaults to encoding segment by segment.
   */
  encodePath?: boolean;
}

/**
 * Build a token-authenticated URL for the `/preview/static` route, in whichever
 * prefix shape the current execution mode needs (see the module docs).
 */
export function previewStaticUrl(opts: PreviewStaticUrlOptions): string {
  const path = opts.encodePath === false ? opts.path : encodePreviewPath(opts.path);
  const query = new URLSearchParams();
  if (opts.token) {
    query.set("token", opts.token);
  }
  if (opts.root) {
    query.set("root", opts.root);
  }
  for (const [key, value] of Object.entries(opts.params ?? {})) {
    if (value === undefined || value === null || value === "") {
      continue;
    }
    query.set(key, String(value));
  }
  const qs = query.toString();
  // `path === ""` keeps its trailing slash (`/preview/static/`), which is the
  // workspace root preview.
  const suffix = path ? `/${path}` : "/";
  return `${apiPrefix(opts.relayNode)}/preview/static${suffix}${qs ? `?${qs}` : ""}`;
}

/** Build a node-scoped, non-preview API URL (e.g. `/files/upload`) for either mode. */
export function apiUrl(opts: { path: string; relayNode?: string }): string {
  const suffix = opts.path.startsWith("/") ? opts.path : `/${opts.path}`;
  return `${apiPrefix(opts.relayNode)}${suffix}`;
}

export interface PreviewImageResolverOptions {
  /**
   * Directory a relative `src` is resolved against. "." means the workspace
   * root; a leading "/" in `src` always means the workspace root regardless.
   */
  baseDir?: string;
  /** `?root=` value; omit for the server's default workspace. */
  root?: string | null;
  token?: string | null;
  relayNode?: string;
}

/**
 * Create a markdown image `src` resolver that maps workspace-relative paths onto
 * the preview static route. Absolute URLs (`http(s):`, `data:`, `//host`, `#`)
 * pass through untouched.
 *
 * Why a query token: `<img>` cannot send an Authorization header.
 */
export function createPreviewImageResolver(opts: PreviewImageResolverOptions): (src: string) => string {
  const baseDir = opts.baseDir && opts.baseDir !== "" ? opts.baseDir : ".";
  return (src: string) => {
    if (!src || isAbsoluteImageSrc(src)) {
      return src;
    }
    const rel = src.startsWith("/") ? src.slice(1) : baseDir === "." ? src : `${baseDir}/${src}`;
    return previewStaticUrl({ path: rel, root: opts.root, token: opts.token, relayNode: opts.relayNode });
  };
}
