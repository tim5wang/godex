import { useEffect, useMemo, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { App as AntApp, Alert, Button, Drawer, Empty, List, Space, Tag, Tooltip, Typography } from "antd";
import { useI18n } from "../../../i18n";
import { cancelSessionBackgroundTask, listSessionBackgroundTasks, readSessionBackgroundTaskOutput } from "../../../lib/api";
import { formatBytes } from "../../../lib/byteSize";
import type { BackgroundTaskOutput, BackgroundTaskView } from "../../../lib/types";

/** How often a visible panel re-reads the session's running tasks. Short enough
 *  that a task ending is noticed promptly, long enough that an idle panel is not
 *  a load source: each poll only reads the manager's in-memory map. */
const BACKGROUND_POLL_MS = 4000;
/** The "running for / silent for" clock. Local, so the panel keeps counting
 *  between polls instead of freezing on the last server value. */
const BACKGROUND_TICK_MS = 1000;
/** How often the output drawer appends what has arrived since the last read.
 *  Only the drawer polls output, and only while it is open. */
const OUTPUT_POLL_MS = 1500;
/** First read of an opened drawer asks for a tail rather than byte 0: an operator
 *  opening a long task wants its latest lines, not the start of the log. */
const OUTPUT_TAIL_LINES = 200;
/** Bytes per output request. Well under the server's 512 KiB ceiling so a single
 *  tick cannot materialise a whole log, and matches its 32 KiB default read. */
const OUTPUT_READ_BYTES = 32 * 1024;
/** Hard cap on what the drawer keeps in the DOM. A running task that prints for
 *  an hour would otherwise grow the text node without bound; past this the oldest
 *  text is dropped and the viewer says so (the full log stays on disk). */
const OUTPUT_MAX_CHARS = 64 * 1024;

export function formatDuration(totalSeconds: number): string {
  const seconds = Math.max(0, Math.floor(totalSeconds));
  if (seconds < 60) {
    return `${seconds}s`;
  }
  const minutes = Math.floor(seconds / 60);
  const rest = seconds % 60;
  if (minutes < 60) {
    return rest ? `${minutes}m ${rest}s` : `${minutes}m`;
  }
  const hours = Math.floor(minutes / 60);
  const restMinutes = minutes % 60;
  return restMinutes ? `${hours}h ${restMinutes}m` : `${hours}h`;
}

/** secondsSince returns how many seconds ago an RFC3339 timestamp was, or null
 *  when the timestamp is missing/unparseable. */
export function secondsSince(iso: string | undefined, nowMs: number): number | null {
  if (!iso) {
    return null;
  }
  const parsed = Date.parse(iso);
  if (Number.isNaN(parsed)) {
    return null;
  }
  return Math.max(0, Math.floor((nowMs - parsed) / 1000));
}

/** secondsUntil returns how many seconds remain until an RFC3339 timestamp, or
 *  null when the timestamp is missing/unparseable. A deadline already in the past
 *  clamps to 0: the kill is imminent, and a negative countdown would read as a
 *  broken clock rather than "any moment now". */
export function secondsUntil(iso: string | undefined, nowMs: number): number | null {
  if (!iso) {
    return null;
  }
  const parsed = Date.parse(iso);
  if (Number.isNaN(parsed)) {
    return null;
  }
  return Math.max(0, Math.ceil((parsed - nowMs) / 1000));
}

/** mergeOutputChunk appends a delta chunk and keeps the DOM bounded.
 *
 *  The server bounds each read, not the total: a task that prints for an hour
 *  would still grow one text node without limit. Past `cap` the oldest text is
 *  dropped (preferring to cut on a line boundary, so the first visible line is
 *  not a fragment) and the caller is told, because "the log starts mid-line"
 *  otherwise reads as a bug in the viewer. The full log stays on disk — that is
 *  what output_path is for. */
export function mergeOutputChunk(
  previous: string,
  chunk: string,
  cap: number = OUTPUT_MAX_CHARS,
): { text: string; trimmed: boolean } {
  if (!chunk) {
    return { text: previous, trimmed: false };
  }
  const combined = previous + chunk;
  if (combined.length <= cap) {
    return { text: combined, trimmed: false };
  }
  const dropped = combined.slice(combined.length - cap);
  const newline = dropped.indexOf("\n");
  // Only cut at a newline when one is near the start; a log with no newlines at
  // all must still render (trimmed) instead of being emptied.
  const text = newline >= 0 && newline < 4096 ? dropped.slice(newline + 1) : dropped;
  return { text, trimmed: true };
}

/** OutputViewState is the four things the viewer must distinguish. "empty" and
 *  "error" are separate on purpose: a silent task is healthy, and rendering it
 *  as a failure would send the operator hunting for a bug that is not there. */
export type OutputViewState = "loading" | "error" | "empty" | "ready";

export function outputViewState(input: {
  loading: boolean;
  error?: string;
  totalBytes: number;
  text: string;
}): OutputViewState {
  if (input.error) {
    return "error";
  }
  if (input.loading && !input.text) {
    return "loading";
  }
  if (input.totalBytes === 0 && !input.text) {
    return "empty";
  }
  return "ready";
}

/** BackgroundTaskOutputDrawer shows the captured stdout/stderr of one task.
 *
 *  Why a drawer and not an inline expansion: the output is a wall of text the
 *  operator reads while watching it grow, and folding it into a list row would
 *  push every other task off screen.
 *
 *  Polling rules, which are the point of the component:
 *  - only while open (the drawer is unmounted on close, so its effect and its
 *    timer die with it — no interval outlives the viewer);
 *  - only while the task is still running: a terminal task's output is final, so
 *    a finished task costs exactly one request;
 *  - incremental: the first read asks for a tail (open at the latest lines), every
 *    later read asks for the bytes after the last one seen, so a long task never
 *    re-transfers its whole log on each tick;
 *  - bounded in the DOM: mergeOutputChunk drops the oldest text past a cap and
 *    the viewer says so, while output_path keeps the complete log reachable. */
export function BackgroundTaskOutputDrawer({
  sessionId,
  token,
  taskId,
  command,
  onClose,
}: {
  sessionId: string;
  token: string | null;
  taskId: string;
  command: string;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const [text, setText] = useState("");
  const [totalBytes, setTotalBytes] = useState(0);
  const [serverTruncated, setServerTruncated] = useState(false);
  const [clientTrimmed, setClientTrimmed] = useState(false);
  const [outputPath, setOutputPath] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState<string>("running");
  // Undefined while running and for a task the manager reports without an exit
  // status; 0 is a real success and must not render as unknown.
  const [exitCode, setExitCode] = useState<number | undefined>(undefined);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  // reloadSeq is a dependency of the polling effect: "Read again" bumps it, which
  // restarts the loop from a fresh tail read without a second code path.
  const [reloadSeq, setReloadSeq] = useState(0);
  // Tab visibility is a REF here, deliberately, and it is not a dependency of the
  // polling effect: hiding the browser tab must pause the poll, not tear the loop
  // down. As a dependency it reset the accumulated text and re-read the tail from
  // scratch every time the operator switched away and back, which both lost what
  // had already been read and re-transferred it. resumeRef lets the visibility
  // listener restart the paused loop once the tab is visible again.
  const hiddenRef = useRef(typeof document !== "undefined" && document.visibilityState === "hidden");
  const resumeRef = useRef<(() => void) | null>(null);

  useEffect(() => {
    const onChange = () => {
      hiddenRef.current = document.visibilityState === "hidden";
      if (!hiddenRef.current) {
        resumeRef.current?.();
      }
    };
    document.addEventListener("visibilitychange", onChange);
    return () => document.removeEventListener("visibilitychange", onChange);
  }, []);

  useEffect(() => {
    let cancelled = false;
    let timer: number | undefined;
    // The next byte to ask for. Kept in a local rather than in state so a poll
    // never reads a stale offset from the last render.
    let offset = 0;
    let first = true;
    setText("");
    setTotalBytes(0);
    setServerTruncated(false);
    setClientTrimmed(false);
    setOutputPath(undefined);
    setError(null);
    setLoading(true);

    const pull = async () => {
      try {
        const result: BackgroundTaskOutput = await readSessionBackgroundTaskOutput(token || null, sessionId, taskId, {
          // tail_lines wins over offset on the server, so this is the "open at the
          // end of the log" read; the byte cap still bounds it.
          ...(first ? { tail_lines: OUTPUT_TAIL_LINES } : { offset }),
          limit_bytes: OUTPUT_READ_BYTES,
        });
        if (cancelled) {
          return;
        }
        offset = result.offset + result.bytes;
        first = false;
        setLoading(false);
        setError(null);
        setTotalBytes(result.total_bytes ?? 0);
        setServerTruncated(Boolean(result.truncated));
        setOutputPath(result.output_path);
        setStatus(result.status || "running");
        setExitCode(typeof result.exit_code === "number" ? result.exit_code : undefined);
        setText((previous) => {
          const merged = mergeOutputChunk(previous, result.output ?? "");
          if (merged.trimmed) {
            setClientTrimmed(true);
          }
          return merged.text;
        });
        // A terminal task never writes again: stop here instead of polling a
        // frozen log forever.
        if ((result.status || "running") === "running") {
          schedule();
        }
      } catch (err) {
        if (cancelled) {
          return;
        }
        setLoading(false);
        setError(err instanceof Error ? err.message : String(err));
        // A failed read is retried: the task may still be alive and the failure
        // may be transient (a restart, a dropped connection). schedule() already
        // refuses to arm a timer while the tab is hidden.
        schedule();
      }
    };

    const schedule = () => {
      if (cancelled || hiddenRef.current) {
        return;
      }
      if (timer !== undefined) {
        window.clearTimeout(timer);
      }
      timer = window.setTimeout(() => void pull(), OUTPUT_POLL_MS);
    };
    resumeRef.current = () => {
      if (!cancelled) {
        schedule();
      }
    };

    void pull();
    return () => {
      cancelled = true;
      resumeRef.current = null;
      if (timer !== undefined) {
        window.clearTimeout(timer);
      }
    };
  }, [sessionId, taskId, token, reloadSeq]);

  const viewState = outputViewState({ loading, error: error ?? undefined, totalBytes, text });

  return (
    <Drawer
      title={
        <Space wrap size={6}>
          <Typography.Text strong>{t("chat.backgroundTasksOutputTitle", undefined, "Task output")}</Typography.Text>
          <Tag color={status === "running" ? "processing" : status === "completed" ? "success" : "default"}>{status}</Tag>
          {exitCode !== undefined ? (
            <Tag color={exitCode === 0 ? "success" : "error"}>
              {t("chat.backgroundTasksOutputExitCode", { code: exitCode }, `exit ${exitCode}`)}
            </Tag>
          ) : null}
        </Space>
      }
      width={720}
      open
      onClose={onClose}
      destroyOnClose
      extra={
        <Button size="small" onClick={() => setReloadSeq((value) => value + 1)} loading={loading}>
          {t("chat.backgroundTasksOutputReadAgain", undefined, "Read again")}
        </Button>
      }
    >
      <Space direction="vertical" size={12} style={{ width: "100%" }} data-testid="background-task-output">
        <Space wrap size={[6, 4]}>
          <Typography.Text type="secondary" copyable={{ text: taskId }} style={{ fontSize: 12 }}>
            {taskId}
          </Typography.Text>
          {command ? (
            <Typography.Text type="secondary" ellipsis={{ tooltip: command }} style={{ fontSize: 12, maxWidth: 420 }}>
              {command}
            </Typography.Text>
          ) : null}
          <Tag>{t("chat.backgroundTasksOutputTotal", { size: formatBytes(totalBytes) }, `${formatBytes(totalBytes)} total`)}</Tag>
        </Space>

        {/* The two "you are not seeing everything" states are separate: a tail
            read hides the head of the log, while the client cap drops text the
            server did send. Both point at the full log on disk. */}
        {serverTruncated ? (
          <Alert
            type="info"
            showIcon
            message={t(
              "chat.backgroundTasksOutputTruncated",
              { size: formatBytes(OUTPUT_READ_BYTES) },
              `Only the tail (${formatBytes(OUTPUT_READ_BYTES)}) is shown. The full log is at the path below.`,
            )}
          />
        ) : null}
        {clientTrimmed ? (
          <Alert
            type="warning"
            showIcon
            message={t(
              "chat.backgroundTasksOutputTrimmed",
              { size: formatBytes(OUTPUT_MAX_CHARS) },
              `Earlier output was dropped; only the most recent ${formatBytes(OUTPUT_MAX_CHARS)} is kept.`,
            )}
          />
        ) : null}

        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          {status === "running"
            ? t("chat.backgroundTasksOutputFollowing", undefined, "The task is running; following new output incrementally.")
            : t("chat.backgroundTasksOutputStopped", undefined, "The task is no longer running; final output below.")}
        </Typography.Text>

        {viewState === "loading" ? (
          <Typography.Text type="secondary">{t("chat.backgroundTasksOutputLoading", undefined, "Reading output…")}</Typography.Text>
        ) : null}

        {/* An error must never render as a blank viewer: "no output" and "the
            read failed" are different answers and the operator acts differently
            on each. */}
        {viewState === "error" ? (
          <Space direction="vertical" size={4}>
            <Typography.Text type="danger">
              {t("chat.backgroundTasksOutputFailed", { error: error ?? "" }, `Could not read output: ${error ?? ""}`)}
            </Typography.Text>
            <Button size="small" onClick={() => setReloadSeq((value) => value + 1)}>
              {t("chat.backgroundTasksOutputRetry", undefined, "Retry")}
            </Button>
          </Space>
        ) : null}

        {viewState === "empty" ? (
          <Typography.Text type="secondary">{t("chat.backgroundTasksOutputEmpty", undefined, "This task has not written any output yet.")}</Typography.Text>
        ) : null}

        {viewState === "ready" ? (
          <pre
            data-testid="background-task-output-text"
            style={{
              margin: 0,
              maxHeight: "50vh",
              overflow: "auto",
              fontSize: 12,
              lineHeight: 1.5,
              whiteSpace: "pre-wrap",
              wordBreak: "break-word",
              background: "rgba(0,0,0,0.04)",
              padding: 8,
              borderRadius: 4,
            }}
          >
            {text}
          </pre>
        ) : null}

        {outputPath ? (
          <Space size={6} wrap>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {t("chat.backgroundTasksOutputPath", undefined, "Full log")}:
            </Typography.Text>
            <Typography.Text copyable={{ text: outputPath }} style={{ fontSize: 12 }}>
              {outputPath}
            </Typography.Text>
          </Space>
        ) : null}
      </Space>
    </Drawer>
  );
}

/** BackgroundTaskList shows the tasks the `background` tool started in THIS
 *  conversation and that are still running.
 *
 *  It lives under the LongTasks area because that is where an operator already
 *  looks for "what is this session still doing". The two are different
 *  mechanisms (workflow DAG vs. a spawned process), so they are rendered as
 *  separate sections rather than merged into one list.
 *
 *  The endpoint is session-scoped on the server; this component never asks for a
 *  global list, and the payload carries no environment variables. */
export function BackgroundTaskList({ sessionId, token }: { sessionId: string; token: string | null }) {
  const { t } = useI18n();
  const queryClient = useQueryClient();
  const { message } = AntApp.useApp();
  const containerRef = useRef<HTMLDivElement | null>(null);
  // visible/tabHidden are STATE, not refs: refetchInterval only re-reads the
  // option when the query re-renders. With a ref, a panel first observed as
  // hidden would keep returning false forever once it became visible, so the
  // list would never refresh. A dock tab pane stays mounted while hidden
  // (keep-alive), so being mounted is not being visible.
  const [visible, setVisible] = useState(false);
  const [tabHidden, setTabHidden] = useState(() => typeof document !== "undefined" && document.visibilityState === "hidden");
  const [nowMs, setNowMs] = useState(() => Date.now());
  // Which task's output drawer is open. Only the id is kept: the drawer fetches
  // its own output, so the list's poll does not carry logs it is not showing.
  const [outputTaskId, setOutputTaskId] = useState<string | null>(null);

  const tasksQuery = useQuery({
    queryKey: ["background-tasks", token, sessionId],
    enabled: !!sessionId,
    queryFn: () => listSessionBackgroundTasks(token || null, sessionId),
    refetchInterval: visible && !tabHidden ? BACKGROUND_POLL_MS : false,
  });

  const cancelMutation = useMutation({
    mutationFn: (taskId: string) => cancelSessionBackgroundTask(token || null, sessionId, taskId),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["background-tasks", token, sessionId] });
    },
    onError: (err: Error) => {
      void message.error(t("chat.backgroundTasksCancelFailed", { error: err.message }, `Cancel failed: ${err.message}`));
    },
  });

  // Visibility gate. IntersectionObserver reports a display:none pane as not
  // intersecting, which covers both "another inspector tab is selected" and
  // "another dock tab is selected" without either parent having to tell us.
  useEffect(() => {
    const node = containerRef.current;
    if (!node || typeof IntersectionObserver === "undefined") {
      setVisible(true);
      return;
    }
    const observer = new IntersectionObserver((entries) => {
      setVisible(entries.some((entry) => entry.isIntersecting));
    });
    observer.observe(node);
    return () => observer.disconnect();
  }, []);

  // A backgrounded browser tab is not looked at either, so the poll stops there
  // too; the listener is removed with the panel.
  useEffect(() => {
    const onChange = () => setTabHidden(document.visibilityState === "hidden");
    document.addEventListener("visibilitychange", onChange);
    return () => document.removeEventListener("visibilitychange", onChange);
  }, []);

  // One local ticker for the elapsed/silent clocks, paused while the panel is
  // not on screen and always cleared on unmount (no timer outlives the panel).
  useEffect(() => {
    if (!visible || tabHidden) {
      return;
    }
    setNowMs(Date.now());
    const timer = window.setInterval(() => setNowMs(Date.now()), BACKGROUND_TICK_MS);
    return () => window.clearInterval(timer);
  }, [visible, tabHidden]);

  const items = Array.isArray(tasksQuery.data) ? tasksQuery.data : [];
  const rows = useMemo(
    () =>
      items.map((item) => {
        // The server's value is the floor: a poll that arrives late must not make
        // the task look younger than the panel already showed.
        const runningFromServer = item.running_seconds ?? 0;
        const runningFromStart = secondsSince(item.started_at, nowMs) ?? 0;
        const runningSeconds = Math.max(runningFromServer, runningFromStart);
        const silentSeconds = secondsSince(item.last_output_at, nowMs);
        // The grace countdown only exists while a notice is pending: a configured
        // window that has not started must not render as a live deadline. Negative
        // (already past) clamps to 0 rather than showing a broken clock.
        const graceEndsIn = item.idle_warning_pending ? secondsUntil(item.idle_grace_ends_at, nowMs) : null;
        return { item, runningSeconds, silentSeconds, graceRemainingSeconds: graceEndsIn };
      }),
    [items, nowMs],
  );

  if (tasksQuery.isLoading) {
    return (
      <div ref={containerRef}>
        <Typography.Text type="secondary">{t("chat.backgroundTasksLoading", undefined, "Loading background tasks…")}</Typography.Text>
      </div>
    );
  }
  if (tasksQuery.isError) {
    return (
      <div ref={containerRef}>
        <Space direction="vertical" size={4} style={{ width: "100%" }}>
          <Typography.Text type="danger">
            {t("chat.backgroundTasksLoadFailed", undefined, "Could not load background tasks.")}
          </Typography.Text>
          <Button size="small" onClick={() => void tasksQuery.refetch()}>
            {t("chat.backgroundTasksRetry", undefined, "Retry")}
          </Button>
        </Space>
      </div>
    );
  }
  if (rows.length === 0) {
    return (
      <div ref={containerRef}>
        <Empty
          image={Empty.PRESENTED_IMAGE_SIMPLE}
          description={t("chat.backgroundTasksEmpty", undefined, "No background tasks are running in this session.")}
        />
      </div>
    );
  }

  return (
    <div ref={containerRef} data-testid="background-task-list">
      <List
        size="small"
        dataSource={rows}
        rowKey={(row) => row.item.id}
        renderItem={({ item, runningSeconds, silentSeconds, graceRemainingSeconds }) => {
          const canceling = cancelMutation.isPending && cancelMutation.variables === item.id;
          return (
            <List.Item
              actions={[
                <Button key="output" size="small" onClick={() => setOutputTaskId(item.id)}>
                  {t("chat.backgroundTasksViewOutput", undefined, "View output")}
                </Button>,
                <Button
                  key="cancel"
                  size="small"
                  danger
                  loading={canceling}
                  onClick={() => cancelMutation.mutate(item.id)}
                >
                  {canceling
                    ? t("chat.backgroundTasksCanceling", undefined, "Canceling…")
                    : t("chat.backgroundTasksCancel", undefined, "Cancel")}
                </Button>,
              ]}
            >
              <Space direction="vertical" size={4} style={{ width: "100%" }}>
                <Space wrap size={[6, 4]}>
                  <Tag color={item.idle_warning_pending ? "orange" : "processing"}>{item.status}</Tag>
                  <Typography.Text strong ellipsis={{ tooltip: item.command }} style={{ maxWidth: 280 }}>
                    {item.command || item.id}
                  </Typography.Text>
                  <Typography.Text type="secondary" copyable={{ text: item.id }} style={{ fontSize: 12 }}>
                    {item.id}
                  </Typography.Text>
                </Space>
                <Space wrap size={[6, 4]}>
                  <Tag>
                    {t("chat.backgroundTasksRunningFor", { duration: formatDuration(runningSeconds) }, `running ${formatDuration(runningSeconds)}`)}
                  </Tag>
                  {/* Silence is the idle-timeout signal: a task that has been quiet
                      for most of its idle window is what the watchdog is about to
                      reap, and the owner cannot tell that from "still running". */}
                  {silentSeconds === null ? (
                    <Tag>{t("chat.backgroundTasksNoOutput", undefined, "no output yet")}</Tag>
                  ) : (
                    <Tooltip title={item.last_output_at}>
                      <Tag color={silentSeconds >= 30 ? "orange" : "default"}>
                        {t("chat.backgroundTasksSilent", { duration: formatDuration(silentSeconds) }, `silent ${formatDuration(silentSeconds)}`)}
                      </Tag>
                    </Tooltip>
                  )}
                  {item.idle_timeout_seconds > 0 ? (
                    <Tooltip title={t("chat.backgroundTasksIdleTimeoutHint", undefined, "The process is terminated when it stays silent for this long.")}>
                      <Tag color={silentSeconds !== null && silentSeconds >= item.idle_timeout_seconds ? "red" : "default"}>
                        {t(
                          "chat.backgroundTasksIdleTimeout",
                          { duration: formatDuration(item.idle_timeout_seconds) },
                          `idle timeout ${formatDuration(item.idle_timeout_seconds)}`,
                        )}
                      </Tag>
                    </Tooltip>
                  ) : (
                    <Tag>{t("chat.backgroundTasksNoIdleTimeout", undefined, "no idle timeout")}</Tag>
                  )}
                  {item.idle_warning_pending ? (
                    <Tooltip
                      title={t(
                        "chat.backgroundTasksIdleWarningHint",
                        undefined,
                        "The process is silent past its idle window. Fresh output, or an extension from the owner, cancels this.",
                      )}
                    >
                      <Tag color="orange">
                        {graceRemainingSeconds === null
                          ? t("chat.backgroundTasksIdleWarning", undefined, "about to be terminated for silence")
                          : t(
                              "chat.backgroundTasksIdleWarningCountdown",
                              { duration: formatDuration(graceRemainingSeconds) },
                              `killed in ${formatDuration(graceRemainingSeconds)} unless it speaks up`,
                            )}
                      </Tag>
                    </Tooltip>
                  ) : null}
                  {/* Grace configured but the notice is off: the kill still happens,
                      silently. Showing only "about to be terminated" would be a lie
                      by omission, and showing nothing would make it a surprise. */}
                  {!item.idle_warning_pending && (item.idle_grace_seconds ?? 0) > 0 && !item.idle_warning_enabled ? (
                    <Tooltip
                      title={t(
                        "chat.backgroundTasksSilentKillHint",
                        undefined,
                        "A grace window is configured but the pre-termination notice is disabled, so the kill arrives without warning.",
                      )}
                    >
                      <Tag color="gold">
                        {t(
                          "chat.backgroundTasksSilentKill",
                          { duration: formatDuration(item.idle_grace_seconds ?? 0) },
                          `${formatDuration(item.idle_grace_seconds ?? 0)} grace, no notice`,
                        )}
                      </Tag>
                    </Tooltip>
                  ) : null}
                </Space>
                {item.argv && item.argv.length > 0 ? (
                  <Typography.Text type="secondary" ellipsis={{ tooltip: item.argv.join(" ") }} style={{ fontSize: 12, maxWidth: 360 }}>
                    {item.argv.join(" ")}
                  </Typography.Text>
                ) : null}
              </Space>
            </List.Item>
          );
        }}
      />
      {/* The drawer lives with the list rather than with a row because it must
          survive a list poll that re-renders the rows; the id is looked up here
          so a task that dropped out of the list still shows its command in the
          drawer title until the drawer is closed. */}
      {outputTaskId ? (
        <BackgroundTaskOutputDrawer
          sessionId={sessionId}
          token={token}
          taskId={outputTaskId}
          command={items.find((item) => item.id === outputTaskId)?.command ?? ""}
          onClose={() => setOutputTaskId(null)}
        />
      ) : null}
    </div>
  );
}
