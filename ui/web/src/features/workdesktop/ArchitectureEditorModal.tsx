import { useMemo, useState } from "react";
import { Alert, Button, Input, Modal, Select, Space, Table, Tag, Tooltip, Typography } from "antd";
import { DeleteOutlined, PlusOutlined, SaveOutlined } from "@ant-design/icons";
import {
  ARCH_KINDS,
  blankRow,
  depthOf,
  edgesToText,
  parseEdges,
  rowsFromArchitecture,
  rowsToNodes,
  validateRows,
  type ArchitectureRow,
} from "./architectureDraft";
import type { WorkArchitecture, WorkArchitectureEdge } from "../../lib/apiWorkContext";

/**
 * ArchitectureEditorModal edits the declared architecture as a TABLE, not on the map.
 *
 * Why a table rather than dragging boxes around: the map's layout is produced by pele from
 * Mermaid source, so a node's position is an OUTPUT, not an input — dragging a box would edit
 * a coordinate nobody stores. What an author actually decides here is structure (who is whose
 * parent) and ownership (which path prefixes a node claims), and both are text-shaped. A table
 * also makes the two things that go wrong in a tree visible at once: two rows sharing an id,
 * and a parent that does not exist.
 *
 * The panel is reachable from the blueprint rather than from the generic editor modal, because
 * every other editor edits ONE record while this one edits a whole document and needs the room.
 */
export function ArchitectureEditorModal(props: {
  architecture: WorkArchitecture | null | undefined;
  saving: boolean;
  onCancel: () => void;
  onSave: (nodes: NonNullable<ReturnType<typeof rowsToNodes>>, edges: WorkArchitectureEdge[], revision: number) => void;
  tr: (key: string, vars?: Record<string, string | number>) => string;
  trLabel: (prefix: string, value: string) => string;
}) {
  const { architecture, saving, onCancel, onSave, tr, trLabel } = props;
  const [rows, setRows] = useState<ArchitectureRow[]>(() => rowsFromArchitecture(architecture));
  const [revision] = useState(architecture?.revision ?? 0);
  const [edgesText, setEdgesText] = useState(() => edgesToText(architecture?.edges));

  const flows = useMemo(() => parseEdges(edgesText, new Set(rows.map((row) => row.id.trim()).filter(Boolean))), [edgesText, rows]);
  const issues = useMemo(() => [...validateRows(rows), ...flows.issues], [rows, flows]);
  // A row-level error map, so the offending cell is marked instead of only listed below.
  const issuesByRow = useMemo(() => {
    const map = new Map<number, string[]>();
    for (const issue of issues) {
      if (issue.row < 0) continue;
      map.set(issue.row, [...(map.get(issue.row) ?? []), issue.message]);
    }
    return map;
  }, [issues]);

  const patchRow = (index: number, patch: Partial<ArchitectureRow>) => {
    setRows((prev) => prev.map((row, i) => (i === index ? { ...row, ...patch } : row)));
  };

  const parentOptions = (selfId: string) =>
    rows
      .filter((row) => row.id.trim() && row.id.trim() !== selfId.trim())
      .map((row) => ({ value: row.id.trim(), label: `${row.name || row.id} (${row.id})` }));

  const nodes = rowsToNodes(rows);
  const canSave = nodes !== null && flows.issues.length === 0 && !saving;

  return (
    <Modal
      zIndex={1300}
        open
      title={tr("architectureEditorTitle")}
      onCancel={onCancel}
      width={960}
      destroyOnHidden
      footer={
        <Space>
          <Button
            type="primary"
            icon={<SaveOutlined aria-hidden="true" />}
            disabled={!canSave}
            loading={saving}
              onClick={() => nodes && onSave(nodes, flows.edges, revision)}
          >
            {tr("save")}
          </Button>
          <Button onClick={onCancel}>{tr("cancel")}</Button>
        </Space>
      }
    >
      <Typography.Paragraph type="secondary" className="wd-arch-intro">
        {tr("architectureEditorHint")}
      </Typography.Paragraph>

      {/* The whole problem list, not one error per attempt: fixing a tree should not be a
          guessing game where each save reveals the next complaint. */}
      {issues.length ? (
        <Alert
          type="warning"
          showIcon
          className="wd-arch-issues"
          title={tr("architectureIssues", { count: issues.length })}
          description={
            <ul className="wd-arch-issue-list">
              {issues.slice(0, 8).map((issue, index) => (
                <li key={index}>
                  {issue.row >= 0 ? `${tr("architectureRow", { index: issue.row + 1 })}: ` : ""}
                  {issue.message}
                </li>
              ))}
              {issues.length > 8 ? <li>…</li> : null}
            </ul>
          }
        />
      ) : null}

      <Table<ArchitectureRow>
        size="small"
        rowKey="key"
        dataSource={rows}
        pagination={false}
        scroll={{ y: 420 }}
        locale={{ emptyText: tr("architectureEmpty") }}
        columns={[
          {
            title: tr("architectureName"),
            width: 180,
            render: (_value, row, index) => (
              <Input
                value={row.name}
                maxLength={60}
                placeholder={tr("architectureNamePlaceholder")}
                status={issuesByRow.has(index) ? "warning" : undefined}
                onChange={(event) => patchRow(index, { name: event.target.value })}
              />
            ),
          },
          {
            title: tr("architectureId"),
            width: 130,
            render: (_value, row, index) => (
              <Tooltip title={tr("architectureIdHint")}>
                <Input
                  value={row.id}
                  maxLength={60}
                  status={issuesByRow.has(index) ? "warning" : undefined}
                  onChange={(event) => patchRow(index, { id: event.target.value })}
                />
              </Tooltip>
            ),
          },
          {
            title: tr("architectureKindLabel"),
            width: 110,
            render: (_value, row, index) => (
              <Select
                size="small"
                value={row.kind}
                style={{ width: "100%" }}
                options={ARCH_KINDS.map((kind) => ({ value: kind, label: trLabel("architectureKind", kind) }))}
                onChange={(value) => patchRow(index, { kind: value })}
              />
            ),
          },
          {
            title: tr("architectureParent"),
            width: 170,
            // Depth is shown next to the parent because it is the limit an author actually
            // trips over: nesting reads fine in a table and only fails on save.
            render: (_value, row, index) => (
              <Space direction="vertical" size={2} style={{ width: "100%" }}>
                <Select
                  size="small"
                  allowClear
                  value={row.parentId || undefined}
                  placeholder={tr("architectureNoParent")}
                  style={{ width: "100%" }}
                  options={parentOptions(row.id)}
                  onChange={(value) => patchRow(index, { parentId: value ?? "" })}
                />
                <Typography.Text type="secondary" className="wd-arch-depth">
                  {tr("architectureDepth", { depth: depthOf(rows, row.id.trim()) })}
                </Typography.Text>
              </Space>
            ),
          },
          {
            title: tr("architecturePaths"),
            render: (_value, row, index) => (
              <Tooltip title={tr("architecturePathsHint")}>
                <Input.TextArea
                  value={row.pathsText}
                  autoSize={{ minRows: 1, maxRows: 3 }}
                  placeholder={tr("architecturePathsPlaceholder")}
                  onChange={(event) => patchRow(index, { pathsText: event.target.value })}
                />
              </Tooltip>
            ),
          },
          {
            title: tr("architectureNote"),
            width: 140,
            render: (_value, row, index) => (
              <Input
                value={row.note}
                maxLength={200}
                onChange={(event) => patchRow(index, { note: event.target.value })}
              />
            ),
          },
          {
            title: "",
            width: 92,
            render: (_value, row, index) => (
              <Space size={2}>
                {/* Adding a CHILD here is the common move once you are looking at a node, so
                    it lives on the row rather than only in the toolbar. */}
                <Tooltip title={tr("architectureAddChild")}>
                  <Button
                    size="small"
                    type="text"
                    aria-label={`${tr("architectureAddChild")}: ${row.name || row.id}`}
                    icon={<PlusOutlined aria-hidden="true" />}
                    onClick={() => setRows((prev) => [...prev, blankRow(row.id.trim())])}
                  />
                </Tooltip>
                <Tooltip title={tr("architectureRemove")}>
                  <Button
                    size="small"
                    type="text"
                    danger
                    aria-label={`${tr("architectureRemove")}: ${row.name || row.id}`}
                    icon={<DeleteOutlined aria-hidden="true" />}
                    onClick={() => setRows((prev) => prev.filter((_, i) => i !== index))}
                  />
                </Tooltip>
              </Space>
            ),
          },
        ]}
      />

      <Space style={{ marginTop: 12 }}>
        <Button icon={<PlusOutlined aria-hidden="true" />} onClick={() => setRows((prev) => [...prev, blankRow("")])}>
          {tr("architectureAddNode")}
        </Button>
        <Tag>{tr("architectureCount", { count: rows.length })}</Tag>
      </Space>

      {/* Flows as text, one per line: an arrow is two ids and a word, and a second table for
          that would be more chrome than content. */}
      <div className="wd-arch-edges">
        <Typography.Text strong>{tr("architectureEdges")}</Typography.Text>
        <Input.TextArea
          aria-label={tr("architectureEdges")}
          data-testid="wd-arch-edges"
          autoSize={{ minRows: 3, maxRows: 10 }}
          placeholder={tr("architectureEdgesPlaceholder")}
          value={edgesText}
          onChange={(event) => setEdgesText(event.target.value)}
        />
      </div>
    </Modal>
  );
}
