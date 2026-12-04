import { useEffect, useMemo, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { App as AntApp, Button, Empty, List, Space, Tag, Tooltip, Typography } from "antd";
import { useI18n } from "../../../i18n";
import { cancelSessionBackgroundTask, listSessionBackgroundTasks } from "../../../lib/api";
import type { BackgroundTaskView } from "../../../lib/types";

/** How often a visible panel re-reads the session's running tasks. Short enough
 *  that a task ending is noticed promptly, long enough that an idle panel is not
 *  a load source: each poll only reads the manager's in-memory map. */
const BACKGROUND_POLL_MS = 4000;
/** The "running for / silent for" clock. Local, so the panel keeps counting
 *  between polls instead of freezing on the last server value. */
const BACKGROUND_TICK_MS = 1000;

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

  const items = tasksQuery.data ?? [];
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
    </div>
  );
}
