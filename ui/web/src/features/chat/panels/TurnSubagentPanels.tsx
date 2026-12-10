import { useState } from "react";
import type { TurnRecord, FeedItem, LongTaskView, DurableSubagentReview, DurableSubagentJob, PackageRoleEntry, AgentGraphNode } from "../../../lib/types";
import { useMutation } from "@tanstack/react-query";
import { useI18n } from "../../../i18n";
import { Empty, List, Tooltip, Button, Space, Typography, Tag, Card, Progress, Popconfirm, Alert, Descriptions, Collapse, Drawer } from "antd";
import { PlayCircleOutlined, RedoOutlined, CheckOutlined, StopOutlined, EyeOutlined, ApartmentOutlined } from "@ant-design/icons";
import { SubagentCard } from "../../../components/SubagentCard";
import { turnStatusColor, shortTurnId, formatTimelineTime, formatTurnError, previewText, formatCompactNumber } from "../../../lib/timelineUtils";
import { AgentGraphDiagram } from "./AgentGraphDiagram";
import { TurnCapabilitiesDetails } from "./TurnCapabilitiesDetails";
import { SubagentCapabilitiesDetails } from "./SubagentCapabilitiesDetails";
import { statusLabel, useInspectorText, type InspectorText } from "./inspector.i18n";

export function TurnList({
  items,
  sessionId,
  token,
  retrying,
  resuming,
  onRetry,
  onResume,
}: {
  items: TurnRecord[];
  sessionId: string;
  token: string | null;
  retrying: ReturnType<typeof useMutation<unknown, Error, { sessionId: string; turnId: string }>>;
  resuming: ReturnType<typeof useMutation<unknown, Error, { sessionId: string; turnId: string }>>;
  onRetry: (turnId: string) => void;
  onResume: (turnId: string) => void;
}) {
  const { t } = useI18n();
  const it = useInspectorText();
  if (items.length === 0) {
    return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t("chat.noTurns")} />;
  }
  return (
    <List
      size="small"
      dataSource={items.slice().reverse()}
      renderItem={(turn) => (
        <List.Item
          actions={[
            turn.can_resume ? (
              <Tooltip key="resume" title={t("chat.resumeTurn")}>
                <Button
                  size="small"
                  icon={<PlayCircleOutlined />}
                  loading={resuming.isPending && resuming.variables?.turnId === turn.id}
                  onClick={() => onResume(turn.id)}
                />
              </Tooltip>
            ) : null,
            turn.can_retry ? (
              <Tooltip key="retry" title={t("chat.retryTurn")}>
                <Button
                  size="small"
                  icon={<RedoOutlined />}
                  loading={retrying.isPending && retrying.variables?.turnId === turn.id}
                  onClick={() => onRetry(turn.id)}
                />
              </Tooltip>
            ) : null,
          ].filter(Boolean)}
        >
          <List.Item.Meta
            title={
              <Space wrap>
                <Typography.Text strong>{turn.summary || turn.id}</Typography.Text>
                <Tag color={turnStatusColor(turn.status)}>{statusLabel(it, turn.status)}</Tag>
                {turn.retry_of ? <Tag>{t("chat.retryOf", { id: shortTurnId(turn.retry_of) })}</Tag> : null}
              </Space>
            }
            description={
              <Space direction="vertical" size={2}>
                <Typography.Text type="secondary">
                  {turn.source || "web"} · {formatTimelineTime(turn.updated_at)}
                </Typography.Text>
                {turn.error ? <Typography.Text type="danger">{formatTurnError(turn.error)}</Typography.Text> : null}
                {turn.capabilities ? (
                  <TurnCapabilitiesDetails
                    key={`${sessionId}/${turn.id}`}
                    sessionId={sessionId}
                    token={token}
                    turnId={turn.id}
                    turnStatus={turn.status}
                    capabilities={turn.capabilities}
                  />
                ) : null}
              </Space>
            }
          />
        </List.Item>
      )}
    />
  );
}

export function SubagentList({
  items,
  records,
  sessionId,
  token,
  reviewing,
  canceling,
  resuming,
  merging,
  onReview,
  onCancel,
  onResume,
  onMerge,
}: {
  items: FeedItem[];
  records: DurableSubagentJob[];
  sessionId: string;
  token: string | null;
  reviewing: ReturnType<typeof useMutation<unknown, Error, string>>;
  canceling: ReturnType<typeof useMutation<unknown, Error, string>>;
  resuming: ReturnType<typeof useMutation<unknown, Error, string>>;
  merging: ReturnType<typeof useMutation<unknown, Error, string>>;
  onReview: (jobId: string) => void;
  onCancel: (jobId: string) => void;
  onResume: (jobId: string) => void;
  onMerge: (jobId: string) => void;
}) {
  const it = useInspectorText();
  if (items.length === 0) {
    return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={it.noSubagents} />;
  }
  return (
    <Space direction="vertical" size={12} style={{ width: "100%" }}>
      {items.length > 1 ? <SubagentOverview items={items} it={it} /> : null}
      {items.map((item) => {
        const record = records.find((job) => job.job_id === item.jobId);
        return (
          <div key={item.id} className="subagent-inspector-item">
            <SubagentQuickMeta item={item} it={it} />
            <SubagentCard
              item={item}
              // Open only while it matters: a finished job's log is one click away, and a list
              // of expanded logs is what made this section unreadable past two jobs.
              defaultExpanded={["running", "pending", "resuming", "pending_approval", "error", "failed", "interrupted"].includes((item.status || "").toLowerCase())}
              actions={
                <SubagentActions
                  item={item}
                  reviewing={reviewing.isPending && reviewing.variables === item.jobId}
                  canceling={canceling.isPending && canceling.variables === item.jobId}
                  resuming={resuming.isPending && resuming.variables === item.jobId}
                  merging={merging.isPending && merging.variables === item.jobId}
                  onReview={onReview}
                  onCancel={onCancel}
                  onResume={onResume}
                  onMerge={onMerge}
                />
              }
            />
            {record?.task_capabilities ? (
              <SubagentCapabilitiesDetails job={record} sessionId={sessionId} token={token} />
            ) : null}
          </div>
        );
      })}
    </Space>
  );
}

export function LongTaskList({
  items,
  loading,
  running,
  canceling,
  finalizing,
  onRun,
  onCancel,
  onFinalize,
}: {
  items: LongTaskView[];
  loading: boolean;
  running: ReturnType<typeof useMutation<unknown, Error, string>>;
  canceling: ReturnType<typeof useMutation<unknown, Error, { workflowId: string; nodeId: string }>>;
  finalizing: ReturnType<typeof useMutation<unknown, Error, { workflowId: string; nodeId: string }>>;
  onRun: (workflowId: string) => void;
  onCancel: (workflowId: string, nodeId: string) => void;
  onFinalize: (workflowId: string, nodeId: string) => void;
}) {
  const [selectedNode, setSelectedNode] = useState<AgentGraphNode | null>(null);
  const it = useInspectorText();
  if (!loading && items.length === 0) {
    return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={it.noLongTasks} />;
  }
  return (
    <>
    <List
      loading={loading}
      dataSource={items}
      rowKey={(item) => item.workflow_id}
      renderItem={(item) => {
        const stories = item.stories ?? [];
        const done = stories.filter((story) => story.passes).length;
        const percent = item.total > 0 ? Math.round((done / item.total) * 100) : 0;
        const activeStory = stories.find((story) => story.status === "running") ?? stories.find((story) => story.status === "error");
        const finalizable = stories.find(
          (story) => story.status === "completed" && story.verdict === "pass" && story.validation_status === "pending" && story.node_id,
        );
        return (
          <List.Item>
            <Card size="small" style={{ width: "100%" }}>
              <Space direction="vertical" size={8} style={{ width: "100%" }}>
                <Space wrap align="center">
                  {/* What the task is about, not which repo it runs in: the project name was
                      the same word on every card. */}
                  <Tooltip title={item.longtask_id || item.workflow_id}>
                    <Typography.Text strong ellipsis style={{ maxWidth: 300 }}>
                      {item.description || stories.find((story) => story.title)?.title || item.project || item.longtask_id || item.workflow_id}
                    </Typography.Text>
                  </Tooltip>
                  <Tag color={item.status === "completed" ? "green" : item.running ? "processing" : item.failed ? "red" : "default"}>
                    {statusLabel(it, item.status)}
                  </Tag>
                </Space>
                <Progress percent={percent} size="small" showInfo={false} status={item.failed ? "exception" : item.status === "completed" ? "success" : "active"} />
                <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                  {[
                    `${done}/${item.total} ${it.passed}`,
                    item.running ? `${item.running} ${it.runningN}` : "",
                    item.failed ? `${item.failed} ${it.failedN}` : "",
                    item.project || "",
                  ].filter(Boolean).join(" · ")}
                </Typography.Text>
                {item.run?.blocked_by ? <Tag color="red">{it.blockedBy} {item.run.blocked_by}</Tag> : null}
                <div className="longtask-stories">
                  {stories.map((story) => {
                    const state = story.passes ? "done" : story.status === "error" || story.status === "failed" ? "failed" : story.status === "running" ? "running" : "pending";
                    // Sub-statuses only when they say something: "pending" on every line is noise.
                    const extra = [
                      story.validation_status && story.validation_status !== "pending" ? `${it.validation} ${statusLabel(it, story.validation_status)}` : "",
                      story.merge_status && story.merge_status !== "pending" ? `${it.merge} ${statusLabel(it, story.merge_status)}` : "",
                      story.commit_status && story.commit_status !== "pending" ? `${it.commit} ${statusLabel(it, story.commit_status)}` : "",
                      story.repair_attempts ? `${it.repair} ×${story.repair_attempts}` : "",
                    ].filter(Boolean).join(" · ");
                    return (
                      <div key={story.id} className="longtask-story-row" data-state={state}>
                        <span className="longtask-story-mark" aria-hidden="true">{state === "done" ? "✓" : state === "failed" ? "!" : state === "running" ? "●" : "○"}</span>
                        <Tooltip title={story.id}>
                          <Typography.Text ellipsis className="longtask-story-title">{story.title || story.node_id || story.id}</Typography.Text>
                        </Tooltip>
                        {extra ? <Typography.Text type="secondary" className="longtask-story-extra">{extra}</Typography.Text> : null}
                      </div>
                    );
                  })}
                </div>
                {item.graph && (item.graph.nodes ?? []).length > 0 ? (
                  <Collapse
                    size="small"
                    items={[
                      {
                        key: "graph",
                        label: (
                          <Space size={6}>
                            <ApartmentOutlined />
                            <span>{it.graph}</span>
                            <Typography.Text type="secondary">{(item.graph.nodes ?? []).length} {it.nodes}</Typography.Text>
                            {item.graph.failed > 0 ? <Tag color="red">{item.graph.failed} {it.failedN}</Tag> : null}
                          </Space>
                        ),
                        children: <AgentGraphDiagram graph={item.graph} onSelectNode={setSelectedNode} />,
                      },
                    ]}
                  />
                ) : null}
                <Space wrap>
                  <Button
                    size="small"
                    icon={<PlayCircleOutlined />}
                    loading={running.isPending && running.variables === item.workflow_id}
                    onClick={() => onRun(item.workflow_id)}
                  >
                    {it.run}
                  </Button>
                  {finalizable?.node_id ? (
                    <Button
                      size="small"
                      icon={<CheckOutlined />}
                      loading={
                        finalizing.isPending &&
                        finalizing.variables?.workflowId === item.workflow_id &&
                        finalizing.variables?.nodeId === finalizable.node_id
                      }
                      onClick={() => onFinalize(item.workflow_id, finalizable.node_id!)}
                    >
                      {it.finalize}
                    </Button>
                  ) : null}
                  {activeStory?.node_id ? (
                    <Popconfirm title={it.cancelNodeConfirm} onConfirm={() => onCancel(item.workflow_id, activeStory.node_id!)}>
                      <Button
                        size="small"
                        danger
                        icon={<StopOutlined />}
                        loading={
                          canceling.isPending &&
                          canceling.variables?.workflowId === item.workflow_id &&
                          canceling.variables?.nodeId === activeStory.node_id
                        }
                      >
                        {it.cancel}
                      </Button>
                    </Popconfirm>
                  ) : null}
                </Space>
              </Space>
            </Card>
          </List.Item>
        );
      }}
    />
    <Drawer
      title={selectedNode ? selectedNode.title || selectedNode.id : "Node"}
      open={!!selectedNode}
      onClose={() => setSelectedNode(null)}
      width={380}
    >
      {selectedNode ? <AgentGraphNodeDetail node={selectedNode} /> : null}
    </Drawer>
    </>
  );
}

function AgentGraphNodeDetail({ node }: { node: AgentGraphNode }) {
  const items = [
    { key: "id", label: "Node", children: node.id },
    { key: "type", label: "Type", children: node.node_type || "—" },
    { key: "status", label: "Status", children: node.status },
    { key: "verdict", label: "Verdict", children: node.verdict || "—" },
    { key: "agent_type", label: "Agent", children: node.agent_type || "—" },
    { key: "attempt", label: "Attempt", children: node.attempt ?? 1 },
    { key: "job_id", label: "Job", children: node.job_id || "—" },
    { key: "handoff_ref", label: "Handoff", children: node.handoff_ref || "—" },
    { key: "error", label: "Error", children: node.error || "—" },
  ];
  return (
    <Space direction="vertical" size={12} style={{ width: "100%" }}>
      <Descriptions size="small" column={1} bordered items={items} />
      {node.write_scope?.length ? (
        <div>
          <Typography.Text strong>Write scope</Typography.Text>
          <div style={{ marginTop: 6 }}>
            <Space wrap size={4}>
              {node.write_scope.map((path) => (
                <Tag key={path} style={{ fontFamily: "monospace" }}>
                  {path}
                </Tag>
              ))}
            </Space>
          </div>
        </div>
      ) : null}
    </Space>
  );
}

/** One line of counts; zeros are left out so the line says only what is true. */
function SubagentOverview({ items, it }: { items: FeedItem[]; it: InspectorText }) {
  const counts = items.reduce<Record<string, number>>((acc, item) => {
    const status = (item.status || "updated").toLowerCase();
    acc[status] = (acc[status] ?? 0) + 1;
    return acc;
  }, {});
  const active = (counts.running ?? 0) + (counts.pending ?? 0) + (counts.pending_approval ?? 0);
  const failed = (counts.error ?? 0) + (counts.failed ?? 0) + (counts.interrupted ?? 0);
  const completed = counts.completed ?? 0;
  return (
    <Space wrap size={6}>
      <Typography.Text type="secondary">{it.saTotal} {items.length}</Typography.Text>
      {active ? <Tag color="processing">{it.saActive} {active}</Tag> : null}
      {failed ? <Tag color="red">{it.saFailed} {failed}</Tag> : null}
      {completed ? <Tag color="green">{it.saDone} {completed}</Tag> : null}
    </Space>
  );
}

/**
 * What the card below does not already say: who the job is and what it was asked to do.
 *
 * The title, sequence, phase and last activity used to be printed here AND on the card right
 * under it. Now the card owns those; this adds the role, the objective, and one muted line of
 * cost (calls, tools, budget) in place of a row of five tags.
 */
function SubagentQuickMeta({ item, it }: { item: FeedItem; it: InspectorText }) {
  const role = item.roleName || item.roleId || item.agentType || "subagent";
  const cost = [
    item.modelRequestCount ? `${item.modelRequestCount} ${it.calls}` : "",
    item.toolCallCount ? `${item.toolCallCount} ${it.tools}` : "",
    item.contextBudget ? `${it.budget} ${formatCompactNumber(item.contextBudget)}` : "",
    item.parentTurnId ? `${it.parentTurn} ${shortTurnId(item.parentTurnId)}` : "",
  ].filter(Boolean).join(" · ");
  return (
    <div className="subagent-quick-meta">
      <Space direction="vertical" size={2} style={{ width: "100%" }}>
        <Space size={6} style={{ width: "100%", minWidth: 0 }}>
          <Tooltip title={item.capabilitySummary?.length ? item.capabilitySummary.join(", ") : undefined}>
            <Tag color="purple" style={{ marginInlineEnd: 0 }}>{role}</Tag>
          </Tooltip>
          <Typography.Text ellipsis={{ tooltip: item.objective }} style={{ minWidth: 0 }}>
            {item.objective || it.noObjective}
          </Typography.Text>
        </Space>
        {cost ? <Typography.Text type="secondary" style={{ fontSize: 12 }}>{cost}</Typography.Text> : null}
      </Space>
    </div>
  );
}

function SubagentActions({
  item,
  reviewing,
  canceling,
  resuming,
  merging,
  onReview,
  onCancel,
  onResume,
  onMerge,
}: {
  item: FeedItem;
  reviewing: boolean;
  canceling: boolean;
  resuming: boolean;
  merging: boolean;
  onReview: (jobId: string) => void;
  onCancel: (jobId: string) => void;
  onResume: (jobId: string) => void;
  onMerge: (jobId: string) => void;
}) {
  const jobId = item.jobId || "";
  const status = (item.status || "").toLowerCase();
  const canCancel = jobId && status === "running";
  const canResume = jobId && ["canceled", "interrupted", "error", "failed"].includes(status);
  const canReview = jobId && item.writeScope?.length && status !== "running";
  const canMerge = canReview && item.mergeStatus !== "merged";
  return (
    <Space size={4}>
      {canReview ? (
        <Tooltip title="Review subagent changes">
          <Button
            size="small"
            type="text"
            aria-label="Review subagent changes"
            icon={<EyeOutlined />}
            loading={reviewing}
            onClick={() => onReview(jobId)}
          />
        </Tooltip>
      ) : null}
      {canCancel ? (
        <Tooltip title="Cancel subagent">
          <Button
            size="small"
            danger
            type="text"
            aria-label="Cancel subagent"
            icon={<StopOutlined />}
            loading={canceling}
            onClick={() => onCancel(jobId)}
          />
        </Tooltip>
      ) : null}
      {canResume ? (
        <Tooltip title="Resume subagent">
          <Button
            size="small"
            type="text"
            aria-label="Resume subagent"
            icon={<PlayCircleOutlined />}
            loading={resuming}
            onClick={() => onResume(jobId)}
          />
        </Tooltip>
      ) : null}
      {canMerge ? (
        <Popconfirm title="Merge subagent changes?" onConfirm={() => onMerge(jobId)}>
          <Tooltip title="Merge subagent changes">
            <Button size="small" type="text" aria-label="Merge subagent changes" icon={<CheckOutlined />} loading={merging} />
          </Tooltip>
        </Popconfirm>
      ) : null}
    </Space>
  );
}

export function SubagentReviewPanel({ review, loading }: { review: DurableSubagentReview | null; loading: boolean }) {
  if (loading && !review) {
    return <Alert type="info" showIcon message="Loading subagent review..." />;
  }
  if (!review) {
    return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="No review loaded" />;
  }
  return (
    <Space direction="vertical" size={14} style={{ width: "100%" }}>
      <Descriptions
        bordered
        size="small"
        column={1}
        items={[
          { key: "job", label: "Job", children: <Typography.Text copyable>{review.job_id}</Typography.Text> },
          { key: "worktree", label: "Worktree", children: review.worktree_dir ? <Typography.Text copyable>{review.worktree_dir}</Typography.Text> : "-" },
          { key: "scope", label: "Write scope", children: review.write_scope?.length ? review.write_scope.join(", ") : "-" },
          { key: "diff", label: "Diff", children: review.diff_truncated ? <Tag color="gold">truncated</Tag> : <Tag>complete</Tag> },
        ]}
      />
      {review.conflicts?.length ? <Alert type="warning" showIcon message="Merge conflicts" description={review.conflicts.join("\n")} /> : null}
      <Card size="small" title="Changed files">
        {review.changes.length === 0 ? (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="No changes" />
        ) : (
          <List
            size="small"
            dataSource={review.changes}
            renderItem={(change) => (
              <List.Item>
                <Space wrap>
                  <Tag color={fileChangeColor(change.status)}>{change.status}</Tag>
                  <Typography.Text code>{change.path}</Typography.Text>
                  {change.binary ? <Tag>binary</Tag> : null}
                  {typeof change.bytes === "number" ? <Typography.Text type="secondary">{change.bytes} bytes</Typography.Text> : null}
                </Space>
              </List.Item>
            )}
          />
        )}
      </Card>
      <Card size="small" title="Diff">
        {review.diff?.trim() ? (
          <Typography.Paragraph>
            <pre className="subagent-review-diff">{review.diff}</pre>
          </Typography.Paragraph>
        ) : (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="No diff" />
        )}
      </Card>
    </Space>
  );
}

export function AvailableSubagentRoles({ items, loading }: { items: PackageRoleEntry[]; loading: boolean }) {
  return (
    <Card size="small" title="Available roles" loading={loading}>
      {items.length === 0 ? (
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="No package roles" />
      ) : (
        <List
          size="small"
          dataSource={items}
          renderItem={(role) => {
            const title = `${role.package_name}/${role.id}`;
            return (
              <List.Item>
                <Space direction="vertical" size={4} style={{ width: "100%" }}>
                  <Space wrap>
                    <Tooltip title={title}>
                      <Typography.Text strong ellipsis style={{ maxWidth: 220 }}>
                        {role.name || role.id}
                      </Typography.Text>
                    </Tooltip>
                    <Tag color={role.write_enabled ? "gold" : "default"}>{role.write_enabled ? "write" : "read-only"}</Tag>
                    {role.model_hint ? <Tag>{role.model_hint}</Tag> : null}
                  </Space>
                  <Typography.Text type="secondary" ellipsis={{ tooltip: role.description || title }}>
                    {role.description || title}
                  </Typography.Text>
                  <Space wrap size={4}>
                    <Tooltip title={title}>
                      <Tag>{role.package_name}</Tag>
                    </Tooltip>
                    {role.capabilities?.slice(0, 3).map((capability) => (
                      <Tooltip key={capability} title={capability}>
                        <Tag color="blue">{previewText(capability, 28)}</Tag>
                      </Tooltip>
                    ))}
                    {(role.capabilities?.length ?? 0) > 3 ? <Tag>+{(role.capabilities?.length ?? 0) - 3}</Tag> : null}
                  </Space>
                  {role.tools?.length ? (
                    <Typography.Text type="secondary" ellipsis={{ tooltip: role.tools.join(", ") }}>
                      tools: {role.tools.slice(0, 6).join(", ")}
                      {role.tools.length > 6 ? `, +${role.tools.length - 6}` : ""}
                    </Typography.Text>
                  ) : null}
                </Space>
              </List.Item>
            );
          }}
        />
      )}
    </Card>
  );
}

function fileChangeColor(status: string) {
  switch (status) {
    case "added":
      return "green";
    case "deleted":
      return "red";
    case "modified":
      return "blue";
    default:
      return "default";
  }
}
