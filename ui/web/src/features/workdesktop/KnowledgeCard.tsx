import { useState } from "react";
import dayjs, { type Dayjs } from "dayjs";
import { Alert, Button, Card, Checkbox, DatePicker, Form, Input, Modal, Space, Tag, Typography } from "antd";
import { DownOutlined, RightOutlined, ThunderboltOutlined } from "@ant-design/icons";
import { MarkdownContent } from "../../components/MarkdownContent";
import { formatTimestamp } from "./workDesktopView";
import type { WorkFact } from "../../lib/apiWorkContext";
import type { WorkFactEdit } from "../../lib/apiWorkMemoryCuration";

/**
 * KnowledgeCard renders one work fact.
 *
 * Collapsed by default, showing only the title: a stream accumulates many facts
 * and a wall of full-length entries is unscannable, so the board reads as a list
 * of headline rows and the user opens the one they care about. The whole title
 * row is the toggle (a large hit target, and the disclosure is announced through
 * aria-expanded) rather than a small link at the bottom of the body.
 *
 * Only the title row stays visible when collapsed — the content, scope/source
 * details and the review actions are all part of what opening reveals. The status
 * tag stays in the card's `extra` so the review state is readable while collapsed
 * (a candidate that needs a decision must not look identical to a confirmed one).
 */
export function KnowledgeCard(props: {
  fact: WorkFact;
  contextTitle?: string;
  statusColor: string;
  readOnly: boolean;
  tr: (key: string, vars?: Record<string, string | number>) => string;
  trLabel: (prefix: string, value: string) => string;
  onAccept: (fact: WorkFact, evidence?: { observed_at: string; source: string }) => void;
  onDismiss: (fact: WorkFact) => void;
  onPromote: (fact: WorkFact) => void;
  onArchive?: (fact: WorkFact) => void;
  history?: Array<{ actor: string; at: string; reason: string; before?: WorkFact; after: WorkFact }>;
  onEdit?: (fact: WorkFact, input: WorkFactEdit) => Promise<WorkFact>;
}) {
  const { fact, contextTitle, statusColor, readOnly, tr, trLabel, onAccept, onDismiss, onPromote, onArchive, onEdit, history = [] } = props;
  const [reviewOpen, setReviewOpen] = useState(false);
  const [reviewForm] = Form.useForm<{ observed: Dayjs; source: string }>();
  const [open, setOpen] = useState(false);
  const [editVersion, setEditVersion] = useState<number | null>(null);
  const [saving, setSaving] = useState(false);
  const [editForm] = Form.useForm<{ title: string; content: string; frozen: boolean; reason: string; confirm: boolean }>();

  const saveEdit = async () => {
    if (!onEdit || editVersion === null) return;
    try {
      const values = await editForm.validateFields();
      setSaving(true);
      await onEdit(fact, { ...values, if_version: editVersion });
      setEditVersion(null);
    } catch {
      // Form and mutation feedback are displayed by their owners.
    } finally {
      setSaving(false);
    }
  };

  // Label describes what the NEXT click does, which is the disclosure convention.
  const toggleLabel = open ? tr("collapse") : tr("expand");

  return (
    <Card
      size="small"
      className="wd-knowledge"
      data-expanded={open ? "true" : "false"}
      title={
        // The whole head is one button, so the title is both the label and the
        // click target. It carries no aria-label on purpose: that would override
        // the accessible name and hide the title (the actual content) from screen
        // readers; aria-expanded conveys the state and `title` the hover hint.
        <button
          type="button"
          className="wd-knowledge-head"
          aria-expanded={open}
          title={toggleLabel}
          onClick={() => setOpen((prev) => !prev)}
        >
          {open ? <DownOutlined aria-hidden="true" /> : <RightOutlined aria-hidden="true" />}
          <Tag>{trLabel("factKind", fact.kind)}</Tag>
          {/* pre-wrap: an entry title can carry its own line break, and the card
              head's default `white-space: normal` collapses it into one run-on line. */}
          <span className="wd-knowledge-title whitespace-pre-wrap break-words">{fact.title}</span>
        </button>
      }
      extra={<Space size={2}>{fact.frozen && <Tag color="geekblue">{tr("factFrozen")}</Tag>}<Tag color={statusColor}>{trLabel("factStatus", fact.status)}</Tag></Space>}
    >
      {open ? <>
        {/* forceMarkdown, not the usual "does it look like markdown?" heuristic: a
            knowledge entry is authored text where headings and lists are intended,
            whereas that heuristic exists to keep incidental tool output un-mangled. */}
        <MarkdownContent content={fact.content} forceMarkdown />

        {!!(fact.recall?.matched_terms?.length || fact.recall?.matched_entities?.length) && <div className="wd-muted">
          {tr("factRecallMatch")} · {[...new Set([...(fact.recall?.matched_terms ?? []), ...(fact.recall?.matched_entities ?? [])])].join(" · ")}
        </div>}
        <div className="wd-muted">{tr("factScopeLabel")} · {fact.scope || tr("noItems")}</div>
        <div className="wd-muted">{tr("factObserved")} · {formatTimestamp(fact.observed_at) || tr("noItems")}</div>
        {fact.valid_until && <div className="wd-muted">{tr("factValidUntil")} · {formatTimestamp(fact.valid_until)}</div>}
        {fact.verified_at && <div className="wd-muted">{tr("verifiedAt")} · {formatTimestamp(fact.verified_at)}</div>}
        {fact.source && <div className="wd-muted">{tr("factSource")} · <Typography.Text code className="wd-wrap">{fact.source}</Typography.Text></div>}
        {fact.source_transcript && <div className="wd-muted">
          <Typography.Text code className="wd-wrap">{fact.source_session_id || "-"} / {fact.source_turn_id || "-"} / {fact.source_transcript}</Typography.Text>
        </div>}
        {/* Evidence keeps its own line breaks: excerpts are quoted from logs/reports
            where the original layout is the evidence. */}
        {fact.source_excerpt && <Typography.Paragraph type="secondary" className="whitespace-pre-wrap break-words">“{fact.source_excerpt}”</Typography.Paragraph>}
        {fact.supersedes_id && <div className="wd-muted">{tr("factSupersedes")} · {fact.supersedes_id}</div>}

        <Space wrap style={{ marginTop: 12 }}>
          {contextTitle && <Tag>{contextTitle}</Tag>}
          {["candidate", "observed"].includes(fact.status) && !readOnly && !fact.frozen && <>
            <Button size="small" type="primary" onClick={() => { if (!fact.observed_at || !fact.source || fact.source.startsWith("dream://")) { reviewForm.setFieldsValue({ source: fact.source.startsWith("dream://") ? "" : fact.source, observed: fact.observed_at ? dayjs(fact.observed_at) : undefined }); setReviewOpen(true); } else onAccept(fact); }}>{tr("accept")}</Button>
            <Button size="small" danger onClick={() => onDismiss(fact)}>{tr("dismiss")}</Button>
          </>}
          {!fact.memory_candidate_id && fact.status === "confirmed" && !readOnly && <Button size="small" icon={<ThunderboltOutlined aria-hidden="true" />} onClick={() => onPromote(fact)}>{tr("promoteMemory")}</Button>}
          {fact.memory_candidate_id && <Tag color="purple">{tr("memoryCandidate")}</Tag>}
          {onArchive && !readOnly && !fact.frozen && !["archived", "superseded", "rejected"].includes(fact.status) && <Button size="small" onClick={() => onArchive(fact)}>{tr("archiveFact")}</Button>}
          {onEdit && !readOnly && <Button size="small" onClick={() => {
            editForm.setFieldsValue({ title: fact.title, content: fact.content, frozen: true, reason: "", confirm: false });
            setEditVersion(fact.version);
          }}>{tr("factEdit")}</Button>}
          {onEdit && !readOnly && !["archived", "superseded", "rejected"].includes(fact.status) && <Button size="small" onClick={() => {
            void onEdit(fact, { if_version: fact.version, use: false, reason: tr("factStopUsing") }).catch(() => {});
          }}>{tr("factStopUsing")}</Button>}
          {onEdit && !readOnly && history.some((entry) => entry.actor && entry.before && entry.after.version === fact.version) && <Button size="small" onClick={() => {
            void onEdit(fact, { if_version: fact.version, undo: true, reason: tr("factUndo") }).catch(() => {});
          }}>{tr("factUndo")}</Button>}
        </Space>
        {history.length > 0 && <details style={{ marginTop: 12 }}>
          <summary>{tr("factHistory")}</summary>
          {history.map((entry) => <details key={entry.after.version}>
            <summary>v{entry.after.version} · {entry.actor || tr("factAgent")} · {formatTimestamp(entry.at)} · {entry.reason}</summary>
            {entry.before && <Typography.Paragraph type="secondary" className="whitespace-pre-wrap">{tr("factBefore")} · {entry.before.content}</Typography.Paragraph>}
            <Typography.Paragraph className="whitespace-pre-wrap">{tr("factAfter")} · {entry.after.content}</Typography.Paragraph>
          </details>)}
        </details>}
      </> : null}
      <Modal open={editVersion !== null} title={tr("factEdit")} okText={tr("save")} confirmLoading={saving} onCancel={() => setEditVersion(null)} onOk={() => void saveEdit()}>
        <Alert type="info" title={tr("factEditHint")} />
        <Form form={editForm} layout="vertical" style={{ marginTop: 12 }}>
          <Form.Item name="title" label={tr("factEditTitle")} rules={[{ required: true, whitespace: true, max: 200 }]}><Input /></Form.Item>
          <Form.Item name="content" label={tr("factEditContent")} rules={[{ required: true, whitespace: true, max: 8000 }]}><Input.TextArea rows={6} /></Form.Item>
          <Form.Item name="reason" label={tr("factEditReason")} rules={[{ required: true, whitespace: true, max: 1200 }]}><Input /></Form.Item>
          {!["archived", "superseded", "rejected"].includes(fact.status) && <Form.Item name="confirm" valuePropName="checked"><Checkbox>{tr("factConfirmEdit")}</Checkbox></Form.Item>}
          <Form.Item name="frozen" valuePropName="checked"><Checkbox>{tr("factFreeze")}</Checkbox></Form.Item>
        </Form>
      </Modal>
      <Modal open={reviewOpen} title={tr("reviewEvidence")} onCancel={() => setReviewOpen(false)} onOk={() => { void reviewForm.validateFields().then((values) => { onAccept(fact, { observed_at: values.observed.toISOString(), source: values.source }); setReviewOpen(false); }); }}>
        <Alert type="info" title={tr("reviewEvidenceHint")} />
        <Form form={reviewForm} layout="vertical" style={{ marginTop: 12 }}>
          <Form.Item name="observed" label={tr("factObserved")} rules={[{ required: true }]}><DatePicker showTime /></Form.Item>
          <Form.Item name="source" label={tr("factSource")} rules={[{ required: true }]}><Input /></Form.Item>
        </Form>
      </Modal>
    </Card>
  );
}
