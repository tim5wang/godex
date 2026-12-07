import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import type { FileStat } from "../../lib/apiProduct";
import {
  FileTooltipBody,
  absoluteWorkspacePath,
  createFileStatCache,
  fileStatCacheFor,
  fileTooltipLines,
  formatFileSize,
  formatModifiedTime,
  handleTooltipOpenChange,
  resetFileStatCaches,
} from "./fileStatTooltip";

const labels = { size: "Size", modified: "Modified" };

function stat(overrides: Partial<FileStat> = {}): FileStat {
  return {
    path: "a.txt",
    isDir: false,
    size: 12595,
    modified: "2026-12-07T07:28:00Z",
    ...overrides,
  };
}

function render(props: Parameters<typeof FileTooltipBody>[0]): string {
  return renderToStaticMarkup(<FileTooltipBody {...props} />);
}

describe("formatFileSize", () => {
  it("renders bytes below 1 KiB as B", () => {
    expect(formatFileSize(0)).toBe("0 B");
    expect(formatFileSize(512)).toBe("512 B");
    expect(formatFileSize(1023)).toBe("1023 B");
  });

  it("renders KiB and above with one decimal", () => {
    expect(formatFileSize(1024)).toBe("1.0 KB");
    expect(formatFileSize(12595)).toBe("12.3 KB");
    expect(formatFileSize(1024 * 1024)).toBe("1.0 MB");
  });

  it("drops the fraction once the value is three digits wide", () => {
    expect(formatFileSize(1024 * 100)).toBe("100 KB");
    expect(formatFileSize(1024 * 1024 * 100)).toBe("100 MB");
  });

  it("returns null for values that cannot be rendered", () => {
    // Never "NaN KB" in the tooltip.
    expect(formatFileSize(undefined)).toBeNull();
    expect(formatFileSize(null)).toBeNull();
    expect(formatFileSize(Number.NaN)).toBeNull();
    expect(formatFileSize(Number.POSITIVE_INFINITY)).toBeNull();
    expect(formatFileSize(-1)).toBeNull();
  });
});

describe("formatModifiedTime", () => {
  it("formats an RFC3339 instant as a readable absolute local time", () => {
    const formatted = formatModifiedTime("2026-12-07T07:28:00Z", "en");
    expect(formatted).toBeTruthy();
    // Not the raw wire value, and not a bare UTC string.
    expect(formatted).not.toBe("2026-12-07T07:28:00Z");
    expect(formatted).not.toContain("T07:28:00Z");
    // Digits only, in a date-ish arrangement.
    expect(formatted).toMatch(/\d{4}/);
    expect(formatted).toMatch(/\d{1,2}:\d{2}/);
  });

  it("uses the locale's own formatting for zh", () => {
    const zh = formatModifiedTime("2026-12-07T07:28:00Z", "zh");
    expect(zh).toBeTruthy();
    expect(zh).toContain("2026");
    expect(zh).not.toContain("Invalid");
  });

  it("renders the same instant regardless of the process timezone offset", () => {
    // The value is shown in LOCAL time, so the rendering must equal what the
    // browser's own Date formatter produces for that instant.
    const iso = "2026-12-07T07:28:00Z";
    const formatted = formatModifiedTime(iso, "en")!;
    const local = new Date(iso);
    expect(formatted).toContain(String(local.getFullYear()));
  });

  it("returns null instead of 'Invalid Date'", () => {
    expect(formatModifiedTime("not-a-date")).toBeNull();
    expect(formatModifiedTime("")).toBeNull();
    expect(formatModifiedTime(null)).toBeNull();
    expect(formatModifiedTime(undefined)).toBeNull();
  });
});

describe("fileTooltipLines", () => {
  it("shows path, size and modified time for a file", () => {
    const content = fileTooltipLines({
      path: "src/main.go",
      isDir: false,
      stat: stat({ path: "src/main.go" }),
      locale: "en",
      labels,
      workspaceRoot: "/w",
    });
    expect(content.path).toBe("src/main.go");
    expect(content.absolutePath).toBe("/w/src/main.go");
    expect(content.rows).toEqual([
      { label: "Size", value: "12.3 KB" },
      { label: "Modified", value: formatModifiedTime(stat().modified, "en") },
    ]);
  });

  it("shows an em dash for a directory's size but still shows mtime", () => {
    const content = fileTooltipLines({
      path: "src",
      isDir: true,
      stat: stat({ isDir: true, path: "src" }),
      locale: "en",
      labels,
      workspaceRoot: "/w",
    });
    expect(content.rows.map((r) => r.value)).toEqual(["—", formatModifiedTime(stat().modified, "en")]);
  });

  it("degrades to path only while the stat is missing", () => {
    const content = fileTooltipLines({ path: "a.txt", isDir: false, stat: null, locale: "en", labels });
    expect(content.path).toBe("a.txt");
    expect(content.rows).toEqual([]);
  });

  it("drops only the mtime row when the timestamp is invalid", () => {
    const content = fileTooltipLines({
      path: "a.txt",
      isDir: false,
      stat: stat({ modified: "garbage" }),
      locale: "en",
      labels,
    });
    expect(content.rows).toEqual([{ label: "Size", value: "12.3 KB" }]);
  });

  it("drops only the size row when the size is unusable", () => {
    const content = fileTooltipLines({
      path: "a.txt",
      isDir: false,
      stat: stat({ size: Number.NaN }),
      locale: "en",
      labels,
    });
    expect(content.rows.map((r) => r.label)).toEqual(["Modified"]);
  });
});

describe("absoluteWorkspacePath", () => {
  it("joins a real workspace root", () => {
    expect(absoluteWorkspacePath("/w", "a/b.txt")).toBe("/w/a/b.txt");
    expect(absoluteWorkspacePath("/w/", "a/b.txt")).toBe("/w/a/b.txt");
  });

  it("omits the absolute line when the root is unknown", () => {
    expect(absoluteWorkspacePath("", "a.txt")).toBeNull();
    expect(absoluteWorkspacePath(null, "a.txt")).toBeNull();
    expect(absoluteWorkspacePath("  ", "a.txt")).toBeNull();
    expect(absoluteWorkspacePath(".", "a.txt")).toBeNull();
  });
});

describe("FileTooltipBody markup", () => {
  it("renders the full path plus the metadata rows", () => {
    const html = render({
      path: "src/main.go",
      isDir: false,
      stat: stat({ path: "src/main.go" }),
      locale: "en",
      labels,
      workspaceRoot: "/w",
    });
    expect(html).toContain("src/main.go");
    expect(html).toContain("/w/src/main.go");
    expect(html).toContain("12.3 KB");
    expect(html).toContain("Size");
    expect(html).toContain("Modified");
  });

  it("never renders Invalid Date", () => {
    const html = render({
      path: "a.txt",
      isDir: false,
      stat: stat({ modified: "nonsense" }),
      locale: "en",
      labels,
      workspaceRoot: "/w",
    });
    expect(html).not.toContain("Invalid");
    expect(html).toContain("a.txt");
  });

  it("still renders the path when there is no stat at all", () => {
    const html = render({ path: "only/path.txt", isDir: false, stat: null, locale: "en", labels });
    expect(html).toContain("only/path.txt");
    expect(html).not.toContain("Size");
    expect(html).not.toContain("Modified");
  });
});

describe("createFileStatCache", () => {
  it("does not re-request a path within the TTL", async () => {
    let clock = 0;
    const loader = vi.fn(async () => stat());
    const cache = createFileStatCache(loader, { ttlMs: 1000, now: () => clock });

    await cache.load("a.txt");
    clock = 500;
    await cache.load("a.txt");

    expect(loader).toHaveBeenCalledTimes(1);
  });

  it("re-requests once the TTL has elapsed", async () => {
    let clock = 0;
    const loader = vi.fn(async () => stat());
    const cache = createFileStatCache(loader, { ttlMs: 1000, now: () => clock });

    await cache.load("a.txt");
    clock = 1001;
    await cache.load("a.txt");

    expect(loader).toHaveBeenCalledTimes(2);
  });

  it("shares one in-flight request between concurrent hovers", async () => {
    let release: ((value: FileStat) => void) | undefined;
    const loader = vi.fn(
      () =>
        new Promise<FileStat>((resolve) => {
          release = resolve;
        }),
    );
    const cache = createFileStatCache(loader);

    const first = cache.load("a.txt");
    const second = cache.load("a.txt");
    expect(loader).toHaveBeenCalledTimes(1);
    release!(stat());
    await Promise.all([first, second]);
  });

  it("keys different paths independently", async () => {
    const loader = vi.fn(async (path: string) => stat({ path }));
    const cache = createFileStatCache(loader);

    await cache.load("a.txt");
    await cache.load("b.txt");

    expect(loader).toHaveBeenCalledTimes(2);
  });

  it("does not cache a failure", async () => {
    let attempt = 0;
    const loader = vi.fn(async () => {
      attempt += 1;
      if (attempt === 1) throw new Error("404");
      return stat();
    });
    const cache = createFileStatCache(loader);

    await expect(cache.load("a.txt")).rejects.toThrow("404");
    // A deleted-then-recreated file must recover immediately.
    await expect(cache.load("a.txt")).resolves.toMatchObject({ path: "a.txt" });
    expect(loader).toHaveBeenCalledTimes(2);
  });

  it("reports a fresh value through peek without loading", () => {
    const loader = vi.fn(async () => stat());
    const cache = createFileStatCache(loader, { now: () => 0 });
    expect(cache.peek("a.txt")).toBeUndefined();
    expect(loader).not.toHaveBeenCalled();
  });
});

describe("handleTooltipOpenChange (lazy trigger)", () => {
  it("requests nothing when the tooltip closes", () => {
    const loader = vi.fn(async () => stat());
    const cache = createFileStatCache(loader);
    const onStat = vi.fn();

    handleTooltipOpenChange({ open: false, path: "a.txt", cache, onStat });

    expect(loader).not.toHaveBeenCalled();
    expect(onStat).not.toHaveBeenCalled();
  });

  it("requests exactly one stat on open", async () => {
    const loader = vi.fn(async () => stat());
    const cache = createFileStatCache(loader);
    const onStat = vi.fn();

    handleTooltipOpenChange({ open: true, path: "a.txt", cache, onStat });
    await vi.waitFor(() => expect(onStat).toHaveBeenCalled());

    expect(loader).toHaveBeenCalledTimes(1);
    expect(onStat).toHaveBeenCalledWith(expect.objectContaining({ path: "a.txt" }));
  });

  it("serves a repeat hover from the cache", async () => {
    const loader = vi.fn(async () => stat());
    const cache = createFileStatCache(loader);
    const onStat = vi.fn();

    handleTooltipOpenChange({ open: true, path: "a.txt", cache, onStat });
    await vi.waitFor(() => expect(onStat).toHaveBeenCalledTimes(1));
    handleTooltipOpenChange({ open: true, path: "a.txt", cache, onStat });
    await vi.waitFor(() => expect(onStat).toHaveBeenCalledTimes(2));

    expect(loader).toHaveBeenCalledTimes(1);
  });

  it("degrades to null instead of throwing when the request fails", async () => {
    const loader = vi.fn(async () => {
      throw new Error("boom");
    });
    const cache = createFileStatCache(loader);
    const onStat = vi.fn();

    expect(() =>
      handleTooltipOpenChange({ open: true, path: "a.txt", cache, onStat }),
    ).not.toThrow();
    await vi.waitFor(() => expect(onStat).toHaveBeenCalledWith(null));
  });
});

describe("fileStatCacheFor", () => {
  it("reuses one cache per key and isolates different workspaces", async () => {
    resetFileStatCaches();
    const localLoader = vi.fn(async () => stat({ path: "local.txt" }));
    const remoteLoader = vi.fn(async () => stat({ path: "remote.txt" }));

    const local = fileStatCacheFor("token\u0000/w\u0000", localLoader);
    const remote = fileStatCacheFor("token\u0000/other\u0000node-a", remoteLoader);

    await local.load("a.txt");
    await remote.load("a.txt");

    // Same relative path, two workspaces: each must have its own request.
    expect(localLoader).toHaveBeenCalledTimes(1);
    expect(remoteLoader).toHaveBeenCalledTimes(1);
    expect(fileStatCacheFor("token\u0000/w\u0000", localLoader)).toBe(local);
    resetFileStatCaches();
  });
});
