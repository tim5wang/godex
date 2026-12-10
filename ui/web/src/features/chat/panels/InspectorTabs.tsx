import { useState, type ReactNode } from "react";
import type { PendingPermission, LongTaskView, FeedItem, DurableSubagentJob, TurnRecord, SessionTimelineEntry, TimelinePage, SessionContextInspector, SkillActivation, CompactionRecord } from "../../../lib/types";
import { useMutation } from "@tanstack/react-query";
import { useI18n } from "../../../i18n";
import { Tabs, Button, Badge, Collapse, Segmented, Space } from "antd";
import { CompressOutlined } from "@ant-design/icons";
import type { TimelineFilterState } from "../../../lib/timelineUtils";
import { ApprovalList } from "./ApprovalPanels";
import type { ApprovalScope } from "../../../lib/approvalScope";
import { ContextRecallPanel } from "./ContextPanels";
import { TurnList, SubagentList, LongTaskList } from "./TurnSubagentPanels";
import { TimelineList } from "./TimelinePanels";
import { BackgroundTaskList } from "./BackgroundTaskPanel";
import { CompactionHistoryPanel } from "./CompactionHistory";
import { SubagentTimelinePanel } from "./SubagentTimeline";
import { LlmCapturePanel } from "./LlmCapturePanel";
import { useInspectorText } from "./inspector.i18n";
import { outcomeNeedsUser, type TaskOutcome } from "../taskCenterOutcome";

export function InspectorTabs(props: {
  activeKey: string;
  onActiveKeyChange: (key: string) => void;
  onCollapseInspector: () => void;
  taskCenterPanel: ReactNode;
  /** The same outcomes the to-do list renders, for the tab's count. */
  outcomes: TaskOutcome[];
  pendingPermissions: PendingPermission[];
  longTasks: LongTaskView[];
  longTasksLoading: boolean;
  subagentJobs: FeedItem[];
  subagentRecords: DurableSubagentJob[];
  turnRecords: TurnRecord[];
  timelineItems: SessionTimelineEntry[];
  compactions?: CompactionRecord[];
  compactionsLoading?: boolean;
  timelinePage?: TimelinePage;
  timelinePageLoading: boolean;
  timelineFilters: TimelineFilterState;
  currentTurnId: string;
  canPreviousTimelinePage: boolean;
  timelinePageIndex?: number;
  onTimelineFiltersChange: (filters: TimelineFilterState) => void;
  onNextTimelinePage: () => void;
  onPreviousTimelinePage: () => void;
  contextInspector: SessionContextInspector | null;
  contextLoading: boolean;
  sessionId: string;
  token: string | null;
  activeSkills: SkillActivation[];
  activeSkillsLoading: boolean;
  unloadingSkill: ReturnType<typeof useMutation<SkillActivation, Error, string>>;
  approving: ReturnType<typeof useMutation<unknown, Error, { requestId: string; scope: ApprovalScope }>>;
  denying: ReturnType<typeof useMutation<unknown, Error, { requestId: string }>>;
  reviewingSubagent: ReturnType<typeof useMutation<unknown, Error, string>>;
  cancelingSubagent: ReturnType<typeof useMutation<unknown, Error, string>>;
  resumingSubagent: ReturnType<typeof useMutation<unknown, Error, string>>;
  mergingSubagent: ReturnType<typeof useMutation<unknown, Error, string>>;
  onReviewSubagent: (jobId: string) => void;
  onCancelSubagent: (jobId: string) => void;
  onResumeSubagent: (jobId: string) => void;
  onMergeSubagent: (jobId: string) => void;
  runningLongTask: ReturnType<typeof useMutation<unknown, Error, string>>;
  cancelingLongTask: ReturnType<typeof useMutation<unknown, Error, { workflowId: string; nodeId: string }>>;
  finalizingLongTask: ReturnType<typeof useMutation<unknown, Error, { workflowId: string; nodeId: string }>>;
  onRunLongTask: (workflowId: string) => void;
  onCancelLongTask: (workflowId: string, nodeId: string) => void;
  onFinalizeLongTask: (workflowId: string, nodeId: string) => void;
  retrying: ReturnType<typeof useMutation<unknown, Error, { sessionId: string; turnId: string }>>;
  resuming: ReturnType<typeof useMutation<unknown, Error, { sessionId: string; turnId: string }>>;
  onRetryTurn: (turnId: string) => void;
  onResumeTurn: (turnId: string) => void;
  onUnloadSkill: (skillId: string) => void;
}) {
  const { t } = useI18n();
  const it = useInspectorText();
  // Four lists share the Runs tab, so one endpoint answering with something that is not a
  // list must not take the other three (and the page) down with it.
  const longTasks = Array.isArray(props.longTasks) ? props.longTasks : [];
  const turnRecords = Array.isArray(props.turnRecords) ? props.turnRecords : [];
  const [timelineView, setTimelineView] = useState<"session" | "subagents">("session");
  const todoCount = props.pendingPermissions.length + props.outcomes.filter(outcomeNeedsUser).length;
  const runningSubagents = props.subagentJobs.filter((item) => ["running", "pending", "resuming"].includes((item.status || "").toLowerCase())).length;
  const openLongTasks = longTasks.filter((item) => item.status !== "completed").length;
  // A fold with nothing in it starts shut, so four empty states do not fill the tab; once the
  // user opens or closes one, their choice stands.
  const [runFolds, setRunFolds] = useState<string[] | null>(null);
  const autoRunFolds = [
    ...(props.subagentJobs.length ? ["subagents"] : []),
    ...(longTasks.length ? ["longtasks"] : []),
    "background",
    ...(turnRecords.length ? ["turns"] : []),
  ];
  const count = (value: number) => (value ? <span className="inspector-count">{value}</span> : null);
  const fold = (key: string, label: ReactNode, children: ReactNode) => ({ key, label, children });

  return (
    <div className="panel-scroll">
      <Tabs
        size="small"
        activeKey={props.activeKey}
        onChange={props.onActiveKeyChange}
        tabBarExtraContent={(
          <Button type="text" size="small" icon={<CompressOutlined />} aria-label={t("panel.collapse") || "Collapse"} onClick={props.onCollapseInspector} data-testid="inspector-collapse" />
        )}
        items={[
          {
            // What is waiting on the user, and nothing else. This is the tab the inspector opens on.
            key: "todo",
            label: <Badge count={todoCount} size="small" offset={[6, -2]}><span>{it.todo}</span></Badge>,
            children: (
              <Space direction="vertical" size={12} style={{ width: "100%" }}>
                {props.pendingPermissions.length ? (
                  <ApprovalList items={props.pendingPermissions} approving={props.approving} denying={props.denying} />
                ) : null}
                {props.taskCenterPanel}
              </Space>
            ),
          },
          {
            // Everything the conversation has running or has run, one fold per mechanism. The
            // folds are separate because the mechanisms are (a delegated agent, a story DAG, a
            // spawned process, a model turn), but they answer one question: what is going on.
            key: "runs",
            label: <span>{it.runs}{count(runningSubagents + openLongTasks)}</span>,
            children: (
              <Collapse
                size="small"
                ghost
                className="inspector-folds"
                activeKey={runFolds ?? autoRunFolds}
                onChange={(keys) => setRunFolds(Array.isArray(keys) ? keys : [keys])}
                items={[
                  fold("subagents", <span>{it.subagents}{count(props.subagentJobs.length)}</span>, (
                    <SubagentList
                      items={props.subagentJobs}
                      records={props.subagentRecords}
                      sessionId={props.sessionId}
                      token={props.token}
                      reviewing={props.reviewingSubagent}
                      canceling={props.cancelingSubagent}
                      resuming={props.resumingSubagent}
                      merging={props.mergingSubagent}
                      onReview={props.onReviewSubagent}
                      onCancel={props.onCancelSubagent}
                      onResume={props.onResumeSubagent}
                      onMerge={props.onMergeSubagent}
                    />
                  )),
                  fold("longtasks", <span>{it.longTasks}{count(openLongTasks)}</span>, (
                    <LongTaskList
                      items={longTasks}
                      loading={props.longTasksLoading}
                      running={props.runningLongTask}
                      canceling={props.cancelingLongTask}
                      finalizing={props.finalizingLongTask}
                      onRun={props.onRunLongTask}
                      onCancel={props.onCancelLongTask}
                      onFinalize={props.onFinalizeLongTask}
                    />
                  )),
                  fold("background", it.background, props.sessionId ? <BackgroundTaskList sessionId={props.sessionId} token={props.token} /> : null),
                  fold("turns", <span>{it.turns}{count(turnRecords.length)}</span>, (
                    <TurnList
                      items={turnRecords}
                      sessionId={props.sessionId}
                      token={props.token}
                      retrying={props.retrying}
                      resuming={props.resuming}
                      onRetry={props.onRetryTurn}
                      onResume={props.onResumeTurn}
                    />
                  )),
                ]}
              />
            ),
          },
          {
            key: "context",
            label: it.context,
            children: (
              <Space direction="vertical" size={12} style={{ width: "100%" }}>
                <ContextRecallPanel
                  inspector={props.contextInspector}
                  loading={props.contextLoading}
                  sessionId={props.sessionId}
                  activeSkills={props.activeSkills}
                  activeSkillsLoading={props.activeSkillsLoading}
                  unloadingSkill={props.unloadingSkill}
                  onUnloadSkill={props.onUnloadSkill}
                />
                {/* Both start folded; destroyOnHidden keeps the capture list from polling while shut. */}
                <Collapse
                  size="small"
                  ghost
                  className="inspector-folds"
                  destroyOnHidden
                  items={[
                    fold("compactions", it.compactions, (
                      <CompactionHistoryPanel records={props.compactions} items={props.timelineItems} loading={props.compactionsLoading} />
                    )),
                    fold("capture", it.capture, <LlmCapturePanel token={props.token} sessionId={props.sessionId} />),
                  ]}
                />
              </Space>
            ),
          },
          {
            key: "timeline",
            label: it.timeline,
            children: (
              <Space direction="vertical" size={8} style={{ width: "100%" }}>
                <Segmented
                  size="small"
                  value={timelineView}
                  onChange={(value) => setTimelineView(value as "session" | "subagents")}
                  options={[{ value: "session", label: it.timelineSession }, { value: "subagents", label: it.timelineSubagents }]}
                />
                {timelineView === "subagents" ? <SubagentTimelinePanel items={props.timelineItems} /> : (
                  <TimelineList
                    page={props.timelinePage}
                    fallbackItems={props.timelineItems}
                    loading={props.timelinePageLoading}
                    filters={props.timelineFilters}
                    currentTurnId={props.currentTurnId}
                    canPrevious={props.canPreviousTimelinePage}
                    pageIndex={props.timelinePageIndex}
                    onFiltersChange={props.onTimelineFiltersChange}
                    onNextPage={props.onNextTimelinePage}
                    onPreviousPage={props.onPreviousTimelinePage}
                  />
                )}
              </Space>
            ),
          },
        ]}
      />
    </div>
  );
}
