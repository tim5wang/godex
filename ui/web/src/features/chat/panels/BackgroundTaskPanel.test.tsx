import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  BackgroundTaskList,
  formatDuration,
  mergeOutputChunk,
  outputViewState,
  secondsSince,
  secondsUntil,
} from "./BackgroundTaskPanel";
import type { BackgroundTaskView } from "../../../lib/types";

vi.mock("../../../i18n", () => ({ useI18n: () => ({ t: (key: string) => key }) }));

function task(overrides: Partial<BackgroundTaskView> = {}): BackgroundTaskView {
  return {
    id: "bg-1",
    command: "pytest -q tests/audio_eval",
    argv: ["pytest", "-q"],
    status: "running",
    started_at: "2026-01-01T00:00:00Z",
    running_seconds: 120,
    last_output_at: "2026-01-01T00:01:00Z",
    idle_timeout_seconds: 300,
    ...overrides,
  };
}

function render(tasks: BackgroundTaskView[]) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["background-tasks", "tok", "session-1"], tasks);
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <BackgroundTaskList sessionId="session-1" token="tok" />
    </QueryClientProvider>,
  );
}

describe("BackgroundTaskList", () => {
  // The panel answers one question an operator cannot answer from "still
  // running": is it producing output, or is the idle watchdog about to reap it.
  it("shows the command, elapsed time, silence and the idle window", () => {
    const html = render([task({ running_seconds: 30 })]);
    expect(html).toContain("pytest -q tests/audio_eval");
    expect(html).toContain("bg-1");
    expect(html).toContain("chat.backgroundTasksRunningFor");
    expect(html).toContain("chat.backgroundTasksSilent");
    expect(html).toContain("chat.backgroundTasksIdleTimeout");
  });

  it("says there is no output yet instead of inventing a last-output time", () => {
    const html = render([task({ last_output_at: undefined })]);
    expect(html).toContain("chat.backgroundTasksNoOutput");
    expect(html).not.toContain("chat.backgroundTasksSilent");
  });

  it("distinguishes a task with no idle watchdog armed", () => {
    const html = render([task({ idle_timeout_seconds: 0 })]);
    expect(html).toContain("chat.backgroundTasksNoIdleTimeout");
    expect(html).not.toContain("chat.backgroundTasksIdleTimeout");
  });

  it("flags a pending idle termination", () => {
    const html = render([task({ idle_warning_pending: true })]);
    expect(html).toContain("chat.backgroundTasksIdleWarning");
  });

  // Empty state must be a sentence, not blank space: "the panel is broken" and
  // "nothing is running" look identical otherwise.
  it("renders an explicit empty state", () => {
    const html = render([]);
    expect(html).toContain("chat.backgroundTasksEmpty");
  });

  it("offers the cancel action for each running task", () => {
    expect(render([task()])).toContain("chat.backgroundTasksCancel");
  });

  // P8 splits an idle kill into notice -> grace -> terminate. A panel that only
  // says "about to be terminated" leaves the owner unable to tell "2m left, act
  // now" from "already gone", which is the whole reason the grace window exists.
  it("counts down the grace window while a termination notice is pending", () => {
    const html = render([
      task({
        idle_warning_pending: true,
        idle_grace_seconds: 300,
        idle_warning_enabled: true,
        idle_grace_ends_at: new Date(Date.now() + 120_000).toISOString(),
      }),
    ]);
    expect(html).toContain("chat.backgroundTasksIdleWarningCountdown");
    expect(html).not.toContain("chat.backgroundTasksSilentKill");
  });

  // A grace window with the notice disabled still kills, silently. Showing
  // nothing would make that a surprise; showing "about to be terminated" would
  // promise a warning that never arrives.
  it("warns that a grace window without a notice kills silently", () => {
    const html = render([task({ idle_grace_seconds: 300, idle_warning_enabled: false })]);
    expect(html).toContain("chat.backgroundTasksSilentKill");
  });

  it("says nothing about grace when no window is configured", () => {
    const html = render([task({ idle_grace_seconds: 0 })]);
    expect(html).not.toContain("chat.backgroundTasksSilentKill");
    expect(html).not.toContain("chat.backgroundTasksIdleWarningCountdown");
  });
});

describe("background task duration helpers", () => {
  it("formats seconds, minutes and hours", () => {
    expect(formatDuration(9)).toBe("9s");
    expect(formatDuration(90)).toBe("1m 30s");
    expect(formatDuration(120)).toBe("2m");
    expect(formatDuration(3700)).toBe("1h 1m");
    expect(formatDuration(7200)).toBe("2h");
    expect(formatDuration(-5)).toBe("0s");
  });

  it("reports silence from the last output timestamp", () => {
    const now = Date.parse("2026-01-01T00:02:00Z");
    expect(secondsSince("2026-01-01T00:01:00Z", now)).toBe(60);
    expect(secondsSince(undefined, now)).toBeNull();
    expect(secondsSince("not-a-time", now)).toBeNull();
    // A clock skew that puts the write in the future must not show a negative age.
    expect(secondsSince("2026-01-01T00:03:00Z", now)).toBe(0);
  });

  it("counts down to the grace deadline and clamps an elapsed one to zero", () => {
    const now = Date.parse("2026-01-01T00:02:00Z");
    expect(secondsUntil("2026-01-01T00:04:00Z", now)).toBe(120);
    expect(secondsUntil("2026-01-01T00:01:00Z", now)).toBe(0);
    expect(secondsUntil(undefined, now)).toBeNull();
    expect(secondsUntil("not-a-time", now)).toBeNull();
  });
});

describe("background task output viewer helpers", () => {
  // The DOM must stay bounded: the server caps each read, not the total, so an
  // hour-long task would otherwise grow one text node without limit.
  it("appends chunks and keeps the viewer bounded", () => {
    expect(mergeOutputChunk("a\n", "b\n", 100)).toEqual({ text: "a\nb\n", trimmed: false });
    // An empty chunk must not count as a trim, or a poll with no new bytes would
    // raise the "earlier output was dropped" warning spuriously.
    expect(mergeOutputChunk("a\n", "", 100)).toEqual({ text: "a\n", trimmed: false });

    const big = mergeOutputChunk("", `${"x".repeat(50)}\n${"y".repeat(80)}`, 40);
    expect(big.trimmed).toBe(true);
    expect(big.text.length).toBeLessThanOrEqual(40);
    expect(big.text).toContain("y");
    // Cutting at the newline keeps the first visible line from being a fragment.
    expect(big.text.startsWith("y")).toBe(true);
  });

  // A log with no newlines at all must still render rather than be emptied by the
  // line-boundary preference.
  it("keeps a single-line log readable when trimming", () => {
    const merged = mergeOutputChunk("", "z".repeat(200), 50);
    expect(merged.trimmed).toBe(true);
    expect(merged.text).toBe("z".repeat(50));
  });

  // The three states the panel must not confuse: a silent task is healthy, a
  // failed read is not, and neither may render as the other.
  it("distinguishes empty, loading and error states", () => {
    expect(outputViewState({ loading: true, totalBytes: 0, text: "" })).toBe("loading");
    expect(outputViewState({ loading: false, totalBytes: 0, text: "" })).toBe("empty");
    expect(outputViewState({ loading: false, totalBytes: 0, text: "", error: "boom" })).toBe("error");
    expect(outputViewState({ loading: false, totalBytes: 12, text: "hi" })).toBe("ready");
    // An error with a stale body still reports the error: the operator must not
    // read old text as current output.
    expect(outputViewState({ loading: false, totalBytes: 12, text: "hi", error: "boom" })).toBe("error");
  });
});
