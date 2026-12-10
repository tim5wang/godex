import { useCallback, useState, type ReactNode } from "react";
import { Button, Empty, Popconfirm, Progress, Space, Tag, Tooltip, Typography } from "antd";
import {
  CheckOutlined,
  CloseOutlined,
  DownOutlined,
  EyeOutlined,
  PlayCircleOutlined,
  StopOutlined,
  UpOutlined,
} from "@ant-design/icons";
import type { TaskOutcome } from "./taskCenterOutcome";
import { outcomeNeedsUser, taskOutcomeColor, taskOutcomeLabel } from "./taskCenterOutcome";
import { useTaskCenterText, type TaskCenterText } from "./taskCenter.i18n";
import { AgentGraphDiagram } from "./panels/AgentGraphDiagram";
import { statusLabel, useInspectorText } from "./panels/inspector.i18n";

interface TaskCenterPanelProps {
  outcomes: TaskOutcome[];
  reviewingJobId?: string;
  mergingJobId?: string;
  resumingJobId?: string;
  cancelingJobId?: string;
  runningWorkflowId?: string;
  cancelingLongTask?: { workflowId?: string; nodeId?: string };
  finalizingLongTask?: { workflowId?: string; nodeId?: string };
  onReviewSubagent: (jobId: string) => void;
  onMergeSubagent: (jobId: string) => void;
  onResumeSubagent: (jobId: string) => void;
  onCancelSubagent: (jobId: string) => void;
  onRunLongTask: (workflowId: string) => void;
  onCancelLongTask: (workflowId: string, nodeId: string) => void;
  onFinalizeLongTask: (workflowId: string, nodeId: string) => void;
  onOpenReviewMergeCenter: (jobId?: string) => void;
}

/**
 * The to-do list of one conversation: every delegated piece of work that is waiting on the
 * user — changes to review, something blocked, something that failed.
 *
 * It used to show three lists ("all outcomes", "active", "review") where the second and third
 * were subsets of the first, so the same row appeared two or three times and nothing said what
 * kind of thing a row was. Work that is merely running or already finished is not a to-do; it
 * lives in the Runs tab, which owns the detailed lists. Approvals are rendered by the caller
 * with their own approve/deny controls, so permission outcomes are left out here.
 */
export function TaskCenterPanel(props: TaskCenterPanelProps) {
  const t = useTaskCenterText();
  const [dismissed, setDismissed] = useState<Set<string>>(() => new Set());
  const dismiss = useCallback((id: string) => setDismissed((prev) => new Set(prev).add(id)), []);
  const items = props.outcomes.filter((outcome) => outcomeNeedsUser(outcome) && !dismissed.has(outcome.id));

  return (
    <section className="task-center-list" data-testid="task-center">
      <div className="task-center-section-title">
        <Typography.Text strong>{t.needsYou}{items.length ? ` · ${items.length}` : ""}</Typography.Text>
        <Space size={4}>
          {dismissed.size > 0 ? (
            <Button type="text" size="small" onClick={() => setDismissed(new Set())}>{`${t.showDismissed} (${dismissed.size})`}</Button>
          ) : null}
          <Button type="text" size="small" icon={<EyeOutlined />} onClick={() => props.onOpenReviewMergeCenter()}>{t.review}</Button>
        </Space>
      </div>
      {items.length ? items.map((outcome) => (
        <OutcomeRow key={outcome.id} outcome={outcome} t={t} onDismiss={dismiss} actions={<OutcomeActions outcome={outcome} t={t} {...props} />} />
      )) : <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t.nothingNeedsYou} />}
    </section>
  );
}

/** What kind of work a row is, in the user's words rather than as an id. */
function outcomeKind(outcome: TaskOutcome, t: TaskCenterText): string {
  if (outcome.longTask) return t.kindLongTask;
  if (outcome.worker) return t.kindSubagent;
  return t.kindTurn;
}

function OutcomeRow({ outcome, compact = false, actions, t, onDismiss }: { outcome: TaskOutcome; compact?: boolean; actions?: ReactNode; t: TaskCenterText; onDismiss?: (id: string) => void }) {
  const isTerminal = outcome.status === "failed";
  const [expanded, setExpanded] = useState(false);
  const hasDetail = Boolean(outcome.longTask || outcome.worker);
  const toggleExpand = () => {
    if (hasDetail) setExpanded((v) => !v);
  };
  return (
    <div className={`task-outcome-row ${compact ? "task-outcome-row-compact" : ""}`} data-status={outcome.status}>
      <div className="task-outcome-main" style={{ cursor: hasDetail ? "pointer" : undefined }} onClick={toggleExpand}>
        <Space size={6} wrap>
          <Tooltip title={outcome.longTask?.longtask_id || outcome.longTask?.workflow_id || outcome.worker?.jobId}>
            <Tag>{outcomeKind(outcome, t)}</Tag>
          </Tooltip>
          <Tag color={taskOutcomeColor(outcome.status)}>{taskOutcomeLabel(outcome.status, t)}</Tag>
          {outcome.recovered ? <Tag color="green">{t.recovered}</Tag> : null}
          {hasDetail ? (
            <Button type="text" size="small" icon={expanded ? <UpOutlined /> : <DownOutlined />} onClick={(e) => { e.stopPropagation(); toggleExpand(); }} />
          ) : null}
        </Space>
        <Tooltip title={outcome.title}>
          <Typography.Text strong ellipsis>
            {outcome.title}
          </Typography.Text>
        </Tooltip>
        {outcome.detail ? (
          <Typography.Text type="secondary" ellipsis={{ tooltip: outcome.detail }}>
            {outcome.recovered && outcome.longTask ? `${t.recovered} — ${outcome.longTask.longtask_id}. ${outcome.detail}` : outcome.detail}
          </Typography.Text>
        ) : null}
        {/* A bar only where there is something to measure: a LongTask's stories. The made-up
            percentages the other kinds used to get (48% for "running") measured nothing. */}
        {outcome.longTask && outcome.longTask.total > 0 ? (
          <Space size={8} align="center" style={{ width: "100%" }}>
            <Progress percent={outcomeProgress(outcome)} size="small" status={progressStatus(outcome.status)} showInfo={false} style={{ flex: 1 }} />
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {outcomeProgressLabel(outcome)}
            </Typography.Text>
          </Space>
        ) : null}
      </div>
      <div className="task-outcome-actions">
        {actions}
        {isTerminal && onDismiss ? (
          <Tooltip title={t.dismissed}>
            <Button size="small" type="text" icon={<CloseOutlined />} onClick={() => onDismiss(outcome.id)} />
          </Tooltip>
        ) : null}
      </div>
      {expanded && hasDetail ? <OutcomeDetail outcome={outcome} t={t} /> : null}
    </div>
  );
}

function OutcomeDetail({ outcome, t }: { outcome: TaskOutcome; t: TaskCenterText }) {
  const longTask = outcome.longTask;
  const worker = outcome.worker;
  if (!longTask && !worker) {
    return null;
  }
  return (
    <div className="task-outcome-detail" style={{ marginTop: 8, padding: "8px 12px", background: "rgba(0,0,0,0.03)", borderRadius: 6 }}>
      <Space direction="vertical" size={10} style={{ width: "100%" }}>
        {longTask ? <LongTaskDetail longTask={longTask} /> : null}
        {worker ? <WorkerDetail worker={outcome.worker!} /> : null}
      </Space>
    </div>
  );
}

/** Labelled lines instead of a bordered table; a line with nothing to say is left out. */
function DetailLines({ rows }: { rows: Array<[string, ReactNode]> }) {
  const shown = rows.filter(([, value]) => value !== undefined && value !== null && value !== "" && value !== 0);
  return (
    <dl className="task-detail-lines">
      {shown.map(([label, value]) => (
        <div key={label}><dt>{label}</dt><dd>{value}</dd></div>
      ))}
    </dl>
  );
}

function LongTaskDetail({ longTask }: { longTask: NonNullable<TaskOutcome["longTask"]> }) {
  const it = useInspectorText();
  const { graph, stories, run } = longTask;
  return (
    <Space direction="vertical" size={8} style={{ width: "100%" }}>
      {graph && graph.nodes.length > 0 ? <AgentGraphDiagram graph={graph} /> : null}
      <DetailLines rows={[
        [it.progress, [`${longTask.completed}/${longTask.total} ${it.passed}`, longTask.running ? `${longTask.running} ${it.runningN}` : "", longTask.failed ? `${longTask.failed} ${it.failedN}` : ""].filter(Boolean).join(" · ")],
        [it.blockedBy, run?.blocked_by],
        [it.iterations, run?.iterations],
      ]} />
      {stories.length > 0 ? (
        <div className="longtask-stories">
          {stories.map((story) => {
            const state = story.passes ? "done" : story.status === "error" || story.status === "failed" ? "failed" : story.status === "running" ? "running" : "pending";
            return (
              <div key={story.id} className="longtask-story-row" data-state={state}>
                <span className="longtask-story-mark" aria-hidden="true">{state === "done" ? "✓" : state === "failed" ? "!" : state === "running" ? "●" : "○"}</span>
                <Tooltip title={story.id}>
                  <Typography.Text ellipsis className="longtask-story-title">{story.title || story.id}</Typography.Text>
                </Tooltip>
                <Typography.Text type="secondary" className="longtask-story-extra">
                  {[statusLabel(it, story.status), story.commit_hash ? story.commit_hash.slice(0, 8) : "", story.repair_attempts ? `${it.repair} ×${story.repair_attempts}` : ""].filter(Boolean).join(" · ")}
                </Typography.Text>
                {story.error ? <Typography.Text type="danger" className="longtask-story-error" ellipsis={{ tooltip: story.error }}>{story.error}</Typography.Text> : null}
              </div>
            );
          })}
        </div>
      ) : null}
    </Space>
  );
}

function WorkerDetail({ worker }: { worker: NonNullable<TaskOutcome["worker"]> }) {
  const it = useInspectorText();
  return (
    <DetailLines rows={[
      [it.objective, worker.objective],
      [it.lastMessage, worker.lastMessage || worker.lastRunnerPhase || worker.phase],
      [it.error, worker.error ? <Typography.Text type="danger">{worker.error}</Typography.Text> : ""],
      [it.writeScope, worker.writeScope?.join(", ")],
    ]} />
  );
}

function OutcomeActions(props: TaskCenterPanelProps & { outcome: TaskOutcome; t: TaskCenterText }) {
  const { outcome, t } = props;
  const jobId = outcome.worker?.jobId || "";
  const workerStatus = (outcome.worker?.status || "").toLowerCase();
  const canCancelWorker = jobId && ["running", "pending", "resuming"].includes(workerStatus);
  const canResumeWorker = jobId && ["canceled", "cancelled", "interrupted", "error", "failed"].includes(workerStatus);
  const canReviewWorker = jobId && outcome.worker?.writeScope?.length && workerStatus !== "running";
  const canMergeWorker = canReviewWorker && outcome.worker?.mergeStatus !== "merged" && outcome.worker?.mergeStatus !== "no_changes";
  const longTask = outcome.longTask;
  const stories = longTask?.stories ?? [];
  const activeStory = stories.find((story) => story.status === "running") ?? stories.find((story) => story.status === "error");
  const finalizable = stories.find((story) => story.status === "completed" && story.verdict === "pass" && story.validation_status === "pending" && story.node_id);

  return (
    <Space size={4} wrap>
      {canReviewWorker ? (
        <Tooltip title={t.reviewSubagent}>
          <Button
            size="small"
            type="text"
            icon={<EyeOutlined />}
            aria-label={t.reviewSubagent}
            loading={props.reviewingJobId === jobId}
            onClick={() => props.onReviewSubagent(jobId)}
          />
        </Tooltip>
      ) : null}
      {canMergeWorker ? (
        <Popconfirm title={t.mergeConfirm} onConfirm={() => props.onMergeSubagent(jobId)}>
          <Tooltip title={t.mergeSubagent}>
            <Button
              size="small"
              type="text"
              icon={<CheckOutlined />}
              aria-label={t.mergeSubagent}
              loading={props.mergingJobId === jobId}
            />
          </Tooltip>
        </Popconfirm>
      ) : null}
      {canResumeWorker ? (
        <Tooltip title={t.resumeSubagent}>
          <Button
            size="small"
            type="text"
            icon={<PlayCircleOutlined />}
            aria-label={t.resumeSubagent}
            loading={props.resumingJobId === jobId}
            onClick={() => props.onResumeSubagent(jobId)}
          />
        </Tooltip>
      ) : null}
      {canCancelWorker ? (
        <Tooltip title={t.cancelSubagent}>
          <Button
            size="small"
            danger
            type="text"
            icon={<StopOutlined />}
            aria-label={t.cancelSubagent}
            loading={props.cancelingJobId === jobId}
            onClick={() => props.onCancelSubagent(jobId)}
          />
        </Tooltip>
      ) : null}
      {longTask && longTask.status !== "completed" ? (
        <Tooltip title={t.runLongTask}>
          <Button
            size="small"
            type="text"
            icon={<PlayCircleOutlined />}
            aria-label={t.runLongTask}
            loading={props.runningWorkflowId === longTask.workflow_id}
            onClick={() => props.onRunLongTask(longTask.workflow_id)}
          />
        </Tooltip>
      ) : null}
      {finalizable?.node_id && longTask ? (
        <Tooltip title={t.finalizeLongTask}>
          <Button
            size="small"
            type="text"
            icon={<CheckOutlined />}
            aria-label={t.finalizeLongTask}
            loading={props.finalizingLongTask?.workflowId === longTask.workflow_id && props.finalizingLongTask?.nodeId === finalizable.node_id}
            onClick={() => props.onFinalizeLongTask(longTask.workflow_id, finalizable.node_id!)}
          />
        </Tooltip>
      ) : null}
      {activeStory?.node_id && longTask ? (
        <Popconfirm title={t.cancelLongTaskConfirm} onConfirm={() => props.onCancelLongTask(longTask.workflow_id, activeStory.node_id!)}>
          <Tooltip title={t.cancelLongTaskNode}>
            <Button
              size="small"
              danger
              type="text"
              icon={<StopOutlined />}
              aria-label={t.cancelLongTaskNode}
              loading={props.cancelingLongTask?.workflowId === longTask.workflow_id && props.cancelingLongTask?.nodeId === activeStory.node_id}
            />
          </Tooltip>
        </Popconfirm>
      ) : null}
    </Space>
  );
}

function outcomeProgress(outcome: TaskOutcome) {
  if (outcome.longTask && outcome.longTask.total > 0) {
    const passed = (outcome.longTask.stories ?? []).filter((story) => story.passes).length;
    if (outcome.status === "merged") {
      return 100;
    }
    return Math.max(8, Math.round((passed / outcome.longTask.total) * 100));
  }
  switch (outcome.status) {
    case "merged":
      return 100;
    case "ready_for_review":
      return 92;
    case "failed":
      return 100;
    case "blocked":
      return 64;
    case "running":
      return 48;
    default:
      return 0;
  }
}

// outcomeProgressLabel turns the raw progress number into a human-readable
// line: "3/5 done · running: story-B" for longtasks, and the worker's last
// message/phase otherwise.
function outcomeProgressLabel(outcome: TaskOutcome) {
  if (outcome.longTask && outcome.longTask.total > 0) {
    const passed = (outcome.longTask.stories ?? []).filter((story) => story.passes).length;
    const running = (outcome.longTask.stories ?? []).find((story) => story.status === "running");
    const failed = (outcome.longTask.stories ?? []).find((story) => story.status === "error" || story.status === "failed");
    const parts = [`${passed}/${outcome.longTask.total} done`];
    if (running?.title && running.title !== failed?.title) {
      parts.push(`running: ${running.title}`);
    }
    if (failed?.title) {
      parts.push(`failed: ${failed.title}`);
    }
    return parts.join(" · ");
  }
  if (outcome.worker) {
    const last = outcome.worker.lastMessage || outcome.worker.lastRunnerPhase || outcome.worker.phase || outcome.worker.summary || "";
    return last ? String(last).slice(0, 80) : outcome.status;
  }
  return outcome.status;
}

function progressStatus(status: TaskOutcome["status"]) {
  switch (status) {
    case "merged":
      return "success";
    case "failed":
      return "exception";
    case "running":
      return "active";
    default:
      return "normal";
  }
}

function shortId(value: string) {
  if (value.length <= 18) return value;
  return `${value.slice(0, 8)}…${value.slice(-6)}`;
}
