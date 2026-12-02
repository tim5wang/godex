import { useMemo, useState } from "react";
import { Button, Input, Modal, Select, Space, Tag, Tooltip, Typography } from "antd";
import { ApartmentOutlined, CloseOutlined, EditOutlined, FullscreenOutlined, RobotOutlined, SwapOutlined, SyncOutlined } from "@ant-design/icons";
import { BlueprintCanvas } from "./BlueprintCanvas";
import { BP_STATUS_CLASS, BP_STATUS_ORDER, buildBlueprint, type Blueprint, type BpNode, type BpStatus } from "./blueprintModel";
import type { WorkArchitecture, WorkDelegation, WorkProgressStatus, WorkProgressUpdate, WorkSessionLink } from "../../lib/apiWorkContext";

/**
 * BlueprintView is the desktop's progress display: the project's real architecture as a
 * flowchart, with the state of the work painted on its boxes and arrows.
 *
 * Reading order, top to bottom, is deliberately "least text first":
 *   1. one progress line (bar + counts) — how far along, in a glance
 *   2. the map — where the work is
 *   3. the live rows — what is being done or what is stuck, one line each
 *   4. the panel, only for a box that was clicked — everything else about it
 *
 * The agent keeps the state true (work_context blueprint_progress); the owner can correct a
 * box by hand in the panel. Structure is edited elsewhere and reviewed, state is not.
 */

type Tr = (key: string, vars?: Record<string, string | number>) => string;

const MARKABLE: ReadonlyArray<WorkProgressStatus> = ["planned", "active", "blocked", "done"];
const GLYPH: Record<BpStatus, string> = { done: "✓", active: "●", review: "◐", blocked: "!", planned: "○", none: "·" };
/** Who is waiting decides the order: stuck first, then waiting on the owner, then running. */
const LIVE_RANK: Record<BpStatus, number> = { blocked: 0, review: 1, active: 2, planned: 3, done: 4, none: 5 };

export interface BlueprintViewProps {
  architecture?: WorkArchitecture | null;
  delegations: WorkDelegation[];
  sessions: WorkSessionLink[];
  readOnly: boolean;
  /** Marks state on a box. Absent means the viewer cannot change it. */
  onMark?: (updates: WorkProgressUpdate[]) => void;
  /** Sends a request to the desktop's main conversation. Absent when there is none. */
  onAskAgent?: (kind: "draw" | "sync") => void;
  asking?: boolean;
  /** A draft is drawn right below, so "no blueprint yet" would contradict the picture. */
  hasPendingDraft?: boolean;
  onEdit?: () => void;
  onOpenTasks?: () => void;
  onOpenSession?: (sessionId: string) => void;
  tr: Tr;
  trLabel: (prefix: string, value: string) => string;
}

export function BlueprintView(props: BlueprintViewProps) {
  const { architecture, delegations, sessions, readOnly, onAskAgent, asking, onEdit, tr } = props;
  const [direction, setDirection] = useState<"TB" | "LR">("TB");
  const [expanded, setExpanded] = useState(false);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const blueprint = useMemo(
    () => buildBlueprint({ architecture, delegations, sessions, direction }),
    [architecture, delegations, sessions, direction],
  );

  if (blueprint.empty && props.hasPendingDraft) return null;
  if (blueprint.empty) {
    return (
      <div className="wd-bp wd-bp-empty" data-testid="wd-blueprint-empty">
        <Typography.Text strong>{tr("blueprintEmptyTitle")}</Typography.Text>
        <Typography.Text type="secondary">{tr("blueprintEmpty")}</Typography.Text>
        <Space size={8} wrap>
          {onAskAgent ? (
            <Button type="primary" size="small" icon={<RobotOutlined aria-hidden="true" />} loading={asking} disabled={readOnly} data-testid="wd-blueprint-draw" onClick={() => onAskAgent("draw")}>
              {tr("blueprintAskDraw")}
            </Button>
          ) : null}
          {onEdit ? <Button size="small" disabled={readOnly} data-testid="wd-blueprint-edit" onClick={onEdit}>{tr("blueprintEditManual")}</Button> : null}
        </Space>
      </div>
    );
  }

  const tools = (
    <Space size={0}>
      {onAskAgent ? (
        <Tooltip title={tr("blueprintAskSync")}>
          <Button size="small" type="text" icon={<SyncOutlined />} aria-label={tr("blueprintAskSync")} loading={asking} disabled={readOnly} data-testid="wd-blueprint-sync" onClick={() => onAskAgent("sync")} />
        </Tooltip>
      ) : null}
      <Tooltip title={tr("blueprintDirection")}>
        <Button size="small" type="text" icon={<SwapOutlined rotate={direction === "TB" ? 90 : 0} />} aria-label={tr("blueprintDirection")} onClick={() => setDirection((prev) => (prev === "TB" ? "LR" : "TB"))} />
      </Tooltip>
      {onEdit ? (
        <Tooltip title={tr("blueprintEdit")}>
          <Button size="small" type="text" icon={<EditOutlined />} aria-label={tr("blueprintEdit")} disabled={readOnly} data-testid="wd-blueprint-edit" onClick={onEdit} />
        </Tooltip>
      ) : null}
      {!expanded ? (
        <Tooltip title={tr("blueprintExpand")}>
          <Button size="small" type="text" icon={<FullscreenOutlined />} aria-label={tr("blueprintExpand")} data-testid="wd-blueprint-expand" onClick={() => setExpanded(true)} />
        </Tooltip>
      ) : null}
    </Space>
  );

  const body = (maxHeight: number) => (
    <BlueprintBody {...props} blueprint={blueprint} maxHeight={maxHeight} tools={tools} selectedId={selectedId} onSelect={setSelectedId} />
  );

  return (
    <>
      {/* One instance at a time: the dock copy unmounts while the large one is open, so the
          two never disagree about zoom or selection. */}
      {expanded ? null : body(460)}
      <Modal
        open={expanded}
        zIndex={1250}
        width="min(1500px, 96vw)"
        title={tr("blueprintTitle")}
        footer={null}
        destroyOnHidden
        onCancel={() => setExpanded(false)}
      >
        {expanded ? body(Math.max(360, Math.round(window.innerHeight * 0.62))) : null}
      </Modal>
    </>
  );
}

function BlueprintBody(props: BlueprintViewProps & {
  blueprint: Blueprint;
  maxHeight: number;
  tools: React.ReactNode;
  selectedId: string | null;
  onSelect: (id: string | null) => void;
}) {
  const { blueprint, maxHeight, tools, selectedId, onSelect, tr, trLabel } = props;
  const selected = selectedId ? blueprint.nodes.find((node) => node.id === selectedId) : undefined;
  // What is being worked on or stuck, most urgent first. This is the map's caption: the
  // few lines a reader needs when they will not click anything.
  const live = blueprint.nodes
    .filter((node) => !node.group && (node.status === "blocked" || node.status === "review" || node.status === "active"))
    .sort((a, b) => LIVE_RANK[a.status] - LIVE_RANK[b.status])
    .slice(0, 4);

  return (
    <div className="wd-bp" data-testid="wd-blueprint" data-revision={blueprint.revision}>
      <div className="wd-bp-head">
        <ProgressLine blueprint={blueprint} tr={tr} trLabel={trLabel} />
        {tools}
      </div>
      <BlueprintCanvas
        blueprint={blueprint}
        maxHeight={maxHeight}
        selectedId={selectedId}
        onSelect={onSelect}
        labels={{ zoomIn: tr("blueprintZoomIn"), zoomOut: tr("blueprintZoomOut"), fit: tr("blueprintFit"), rendering: tr("blueprintRendering"), failed: tr("blueprintRenderFailed") }}
      />
      {selected ? (
        <NodePanel {...props} node={selected} onClose={() => onSelect(null)} />
      ) : live.length ? (
        <ul className="wd-bp-live" data-testid="wd-blueprint-live">
          {live.map((node) => (
            <li key={node.id}>
              <button type="button" className="wd-bp-row" onClick={() => onSelect(node.id)}>
                <span className={`wd-bp-dot ${BP_STATUS_CLASS[node.status]}`} aria-hidden="true">{GLYPH[node.status]}</span>
                <span className="wd-bp-row-name">{node.name}</span>
                <span className="wd-bp-row-note">{node.note || trLabel("blueprintStatus", node.status)}</span>
              </button>
            </li>
          ))}
        </ul>
      ) : null}
      {blueprint.unclaimed.length ? (
        <button type="button" className="wd-bp-unclaimed" data-testid="wd-blueprint-unclaimed" onClick={props.onOpenTasks}>
          {tr("blueprintUnclaimed", { count: blueprint.unclaimed.length })}
        </button>
      ) : null}
    </div>
  );
}

/** A segmented bar plus the counts that are not zero. Nothing else: this line is the summary. */
function ProgressLine({ blueprint, tr, trLabel }: { blueprint: Blueprint; tr: Tr; trLabel: (prefix: string, value: string) => string }) {
  const { total, counts, percent } = blueprint.summary;
  const shown = BP_STATUS_ORDER.filter((status) => status !== "done" && status !== "none" && counts[status] > 0);
  return (
    <div className="wd-bp-progress" data-testid="wd-blueprint-progress" data-percent={percent}>
      {/* The title rides on the summary line: a heading row of its own would be the fifth
          thing above the picture. */}
      <span className="wd-bp-title"><ApartmentOutlined aria-hidden="true" /> {tr("blueprintTitle")}</span>
      <div className="wd-bp-bar" role="img" aria-label={tr("blueprintDoneCount", { done: counts.done, total })}>
        {BP_STATUS_ORDER.filter((status) => counts[status] > 0).map((status) => (
          <span key={status} className={BP_STATUS_CLASS[status]} style={{ flexGrow: counts[status] }} />
        ))}
      </div>
      <span className="wd-bp-count">{tr("blueprintDoneCount", { done: counts.done, total })}</span>
      {shown.map((status) => (
        <span key={status} className={`wd-bp-chip ${BP_STATUS_CLASS[status]}`}>{GLYPH[status]} {trLabel("blueprintStatus", status)} {counts[status]}</span>
      ))}
    </div>
  );
}

function NodePanel(props: BlueprintViewProps & { node: BpNode; onClose: () => void }) {
  const { node, readOnly, onMark, onOpenTasks, onOpenSession, onClose, tr, trLabel } = props;
  const [note, setNote] = useState(node.note);
  const [noteFor, setNoteFor] = useState(node.id);
  // Reset the draft when another box is picked; a note typed for one must not land on the next.
  if (noteFor !== node.id) {
    setNoteFor(node.id);
    setNote(node.note);
  }
  const canMark = !!onMark && !readOnly;
  const mark = (status: WorkProgressStatus | "", text = note) => onMark?.([{ node: node.id, status, note: status ? text.trim() : "" }]);

  return (
    <div className="wd-bp-panel" data-testid="wd-blueprint-panel" data-node={node.id}>
      <div className="wd-bp-panel-head">
        <span className={`wd-bp-dot ${BP_STATUS_CLASS[node.status]}`} aria-hidden="true">{GLYPH[node.status]}</span>
        <Typography.Text strong className="wd-bp-panel-name">{node.name}</Typography.Text>
        <Tag>{trLabel("architectureKind", node.kind)}</Tag>
        <Select<WorkProgressStatus | "">
          size="small"
          className="wd-bp-status"
          aria-label={tr("blueprintStatusLabel")}
          data-testid="wd-blueprint-status"
          disabled={!canMark}
          value={node.marked ? (node.status as WorkProgressStatus) : ""}
          onChange={(status) => mark(status)}
          options={[
            // "Auto" is the unmarked state, and says what it currently resolves to.
            { value: "", label: tr("blueprintStatusAuto", { status: trLabel("blueprintStatus", node.marked ? "none" : node.status) }) },
            ...MARKABLE.map((status) => ({ value: status, label: trLabel("blueprintStatus", status) })),
          ]}
        />
        <Button size="small" type="text" icon={<CloseOutlined />} aria-label={tr("blueprintBackToAll")} onClick={onClose} />
      </div>
      {node.marked ? (
        <Input
          size="small"
          aria-label={tr("blueprintNote")}
          placeholder={tr("blueprintNote")}
          maxLength={120}
          disabled={!canMark}
          value={note}
          onChange={(event) => setNote(event.target.value)}
          onPressEnter={() => mark(node.status as WorkProgressStatus)}
          onBlur={() => { if (note.trim() !== node.note) mark(node.status as WorkProgressStatus); }}
        />
      ) : null}
      {node.about ? <Typography.Text type="secondary" className="wd-bp-about">{node.about}</Typography.Text> : null}
      {node.tasks.length ? (
        <ul className="wd-bp-list">
          {node.tasks.map((task) => (
            <li key={task.cardId}>
              <button type="button" className="wd-bp-row" onClick={onOpenTasks} title={task.title}>
                <span className={`wd-bp-dot ${BP_STATUS_CLASS[task.state]}`} aria-hidden="true">{GLYPH[task.state]}</span>
                <span className="wd-bp-row-name">{task.title}</span>
                <span className="wd-bp-row-note">{trLabel("cardStatus", task.status)}</span>
              </button>
            </li>
          ))}
        </ul>
      ) : null}
      {node.workers.length ? (
        <ul className="wd-bp-list">
          {node.workers.map((worker) => (
            <li key={worker.sessionId}>
              <button type="button" className="wd-bp-row" onClick={() => onOpenSession?.(worker.sessionId)} title={worker.topic}>
                <span className={`wd-bp-dot ${worker.running ? "gx-running" : "gx-pending"}`} aria-hidden="true">{worker.running ? "●" : "○"}</span>
                <span className="wd-bp-row-name">{worker.topic}</span>
                <span className="wd-bp-row-note">{tr("blueprintLegendWorker")}</span>
              </button>
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  );
}
