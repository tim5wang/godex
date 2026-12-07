import type { ReactNode } from "react";
import type { FileStat } from "../../lib/apiProduct";
import type { Locale } from "../../store/locale";

/** How long a stat result is reused. Hovering the same row repeatedly must not
 *  re-request, but the value must not go stale for the whole session either: a file
 *  saved from the editor changes its mtime a second later. */
export const FILE_STAT_CACHE_TTL_MS = 30_000;

/**
 * Human-readable size, e.g. 12595 → "12.3 KB".
 *
 * Returns null for a value that cannot be rendered (missing, negative, NaN) so the
 * caller can drop the line instead of printing "NaN KB".
 */
export function formatFileSize(bytes: number | null | undefined): string | null {
  if (bytes == null || !Number.isFinite(bytes) || bytes < 0) {
    return null;
  }
  if (bytes < 1024) {
    return `${Math.round(bytes)} B`;
  }
  const units = ["KB", "MB", "GB", "TB", "PB"];
  let value = bytes / 1024;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  // Two digits of precision is what makes "12.3 KB" readable; past 100 the
  // fraction is noise (and would push the value wider than the tooltip).
  return `${value >= 100 ? value.toFixed(0) : value.toFixed(1)} ${units[unit]}`;
}

/**
 * Absolute, locally-zoned timestamp for a server-supplied RFC3339 instant.
 *
 * Absolute on purpose: a relative label ("3 minutes ago") is wrong the moment it
 * renders unless something re-renders it on a timer, and a closed tooltip has no
 * such clock. Returns null for a missing or unparseable value so no caller can
 * render "Invalid Date".
 */
export function formatModifiedTime(value: string | null | undefined, locale: Locale = "en"): string | null {
  if (!value) {
    return null;
  }
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) {
    return null;
  }
  try {
    return new Intl.DateTimeFormat(locale === "zh" ? "zh-CN" : "en-US", {
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
      hour12: false,
    }).format(date);
  } catch {
    // A missing ICU locale must not blank the whole tooltip.
    return null;
  }
}

export interface FileStatCache {
  /** Resolves the stat for `path`, reusing a fresh result and sharing an in-flight
   *  request instead of firing a second one. */
  load(path: string): Promise<FileStat>;
  /** Cached value for `path` if one is fresh, WITHOUT starting a request. */
  peek(path: string): FileStat | undefined;
  clear(): void;
}

/**
 * Small TTL cache for one workspace (or one relay node) so a hover is cheap.
 *
 * Failures are NOT cached: a 404 is what a deleted file looks like, and remembering
 * it for 30s would keep the tooltip degraded after the user recreated the file.
 */
export function createFileStatCache(
  load: (path: string) => Promise<FileStat>,
  options: { ttlMs?: number; now?: () => number } = {},
): FileStatCache {
  const ttlMs = options.ttlMs ?? FILE_STAT_CACHE_TTL_MS;
  const now = options.now ?? (() => Date.now());
  const values = new Map<string, { stat: FileStat; at: number }>();
  const inFlight = new Map<string, Promise<FileStat>>();

  const peek = (path: string): FileStat | undefined => {
    const hit = values.get(path);
    if (!hit) return undefined;
    if (now() - hit.at > ttlMs) {
      values.delete(path);
      return undefined;
    }
    return hit.stat;
  };

  return {
    peek,
    load(path) {
      const fresh = peek(path);
      if (fresh) {
        return Promise.resolve(fresh);
      }
      const pending = inFlight.get(path);
      if (pending) {
        return pending;
      }
      const request = load(path)
        .then((stat) => {
          values.set(path, { stat, at: now() });
          inFlight.delete(path);
          return stat;
        })
        .catch((err) => {
          inFlight.delete(path);
          throw err;
        });
      inFlight.set(path, request);
      return request;
    },
    clear() {
      values.clear();
      inFlight.clear();
    },
  };
}

// One cache per (token, workspace root, relay node): the same relative path is a
// different file on a different node, so keying by path alone would show the
// metadata of the wrong workspace after a switch.
const caches = new Map<string, FileStatCache>();

export function fileStatCacheFor(
  key: string,
  load: (path: string) => Promise<FileStat>,
): FileStatCache {
  const existing = caches.get(key);
  if (existing) {
    return existing;
  }
  const created = createFileStatCache(load);
  caches.set(key, created);
  return created;
}

/** Test hook: drops every memoised cache and its data. */
export function resetFileStatCaches(): void {
  for (const cache of caches.values()) {
    cache.clear();
  }
  caches.clear();
}

/**
 * The lazy trigger, kept out of the component so it can be asserted directly.
 *
 * A stat is requested ONLY when the tooltip actually opens. `open === false` must
 * never fire a request (closing is not a reason to load), and a failed request
 * reports null instead of throwing into React, which is what keeps the tooltip
 * degraded to "path only" rather than broken.
 */
export function handleTooltipOpenChange(args: {
  open: boolean;
  path: string;
  cache: FileStatCache;
  onStat: (stat: FileStat | null) => void;
}): void {
  const { open, path, cache, onStat } = args;
  if (!open) {
    return;
  }
  const cached = cache.peek(path);
  if (cached) {
    onStat(cached);
    return;
  }
  void cache
    .load(path)
    .then((stat) => onStat(stat))
    .catch(() => onStat(null));
}

export interface FileTooltipLabels {
  size: string;
  modified: string;
}

export interface FileTooltipContent {
  /** Full workspace-relative path, which is what every tree operation uses. */
  path: string;
  /** Absolute path when the workspace root is known; omitted otherwise. */
  absolutePath: string | null;
  rows: { label: string; value: string }[];
}

export function absoluteWorkspacePath(workspaceRoot: string | null | undefined, path: string): string | null {
  const root = workspaceRoot?.trim();
  if (!root || root === ".") {
    return null;
  }
  return `${root.replace(/\/+$/, "")}/${path}`;
}

/**
 * Tooltip content: the full path (absolute too when known), then size (files only)
 * and last-modified.
 *
 * `stat` is null while the lazy request is in flight and stays null when it failed,
 * so the degraded state is exactly "path only" — the tooltip never breaks, and it
 * never shows a placeholder that could be mistaken for a real value.
 */
export function fileTooltipLines(args: {
  path: string;
  isDir: boolean;
  stat: FileStat | null;
  locale: Locale;
  labels: FileTooltipLabels;
  workspaceRoot?: string | null;
}): FileTooltipContent {
  const { path, isDir, stat, locale, labels, workspaceRoot } = args;
  const rows: { label: string; value: string }[] = [];
  if (stat) {
    // A directory has no meaningful byte size; the em dash says "not applicable"
    // rather than dropping the row, which would read as a rendering bug.
    const size = isDir ? "—" : formatFileSize(stat.size);
    if (size) {
      rows.push({ label: labels.size, value: size });
    }
    const modified = formatModifiedTime(stat.modified, locale);
    if (modified) {
      rows.push({ label: labels.modified, value: modified });
    }
  }
  return { path, absolutePath: absoluteWorkspacePath(workspaceRoot, path), rows };
}

/** Rendered inside the antd Tooltip. Kept as plain markup so a test can assert the
 *  degraded and invalid-date cases with renderToStaticMarkup (no DOM needed). */
export function FileTooltipBody(props: {
  path: string;
  isDir: boolean;
  stat: FileStat | null;
  locale: Locale;
  labels: FileTooltipLabels;
  workspaceRoot?: string | null;
}): ReactNode {
  const content = fileTooltipLines(props);
  return (
    <div style={{ maxWidth: 320, fontSize: 12, lineHeight: 1.6 }} data-testid="file-tooltip">
      <div style={{ wordBreak: "break-all", fontWeight: 500 }} data-testid="file-tooltip-path">
        {content.path}
      </div>
      {content.absolutePath ? (
        <div style={{ wordBreak: "break-all", opacity: 0.65 }} data-testid="file-tooltip-absolute">
          {content.absolutePath}
        </div>
      ) : null}
      {content.rows.map((row) => (
        <div key={row.label} style={{ display: "flex", gap: 8 }}>
          <span style={{ opacity: 0.65, flex: "0 0 auto" }}>{row.label}</span>
          <span style={{ flex: "1 1 auto", textAlign: "right" }}>{row.value}</span>
        </div>
      ))}
    </div>
  );
}
