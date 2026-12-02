import { useEffect, useRef, type ReactNode } from "react";
import { Button, Space, Typography } from "antd";
import { CheckCircleOutlined, FileTextOutlined, ThunderboltOutlined } from "@ant-design/icons";
import { WorkEventEntry } from "./WorkEventEntry";
import { InlineEdit } from "./workDesktopInline";
import { FoldCard } from "./workDesktopFold";
import { useWorkDesktopStore } from "./workDesktopStore";
import { formatTimestamp, joinLines, splitLines } from "./workDesktopView";
import type { CheckpointInput, WorkCheckpoint, WorkEvent } from "../../lib/apiWorkContext";

/**
 * OverviewPanel is the text half of the overview, under the blueprint.
 *
 * It used to be seven open cards — next, background, completed, blockers, recent changes,
 * evidence, changes since last seen — and the complaint was exact: a lot of words, little
 * that could be read at a glance. The split now follows how each part is USED:
 *
 *   read every visit   → one "now" card: the summary, then next / blocked / unconfirmed as
 *                        three labelled rows. Always open, never more than a screenful.
 *   looked up          → background & goal, and what is already done. Folded, with a count
 *                        where there is one, so the fold says what it holds.
 *   only when it exists → changes since last seen. No unread changes, no card.
 *
 * "Recent changes" is gone from here: it repeated the timeline, which has its own place.
 * Nothing became uneditable — every value is still edited in place, exactly as before.
 *
 * A checkpoint is stored as one document under a version, so editing one field still
 * submits the whole checkpoint with only that field changed; that merge lives in the
 * caller's onPatchCheckpoint, the only place that knows the current document.
 */
export function OverviewPanel(props: {
  contextId?: string;
  background: string;
  goal: string;
  checkpoint: WorkCheckpoint;
  focusChanges: WorkEvent[];
  lastSeenAt: string;
  readOnly: boolean;
  markSeenPending: boolean;
  onMarkSeen: () => void;
  onPatchContext: (patch: { background?: string; goal?: string }) => Promise<unknown>;
  onPatchCheckpoint: (patch: Partial<CheckpointInput>) => Promise<unknown>;
  tr: (key: string, vars?: Record<string, string | number>) => string;
  /** Rendered between the "now" card and the folded reference cards. */
  children?: ReactNode;
}) {
  const {
    background, goal, checkpoint, focusChanges, lastSeenAt, readOnly,
    markSeenPending, onMarkSeen, onPatchContext, onPatchCheckpoint, tr,
  } = props;

  const foldProps = { openLabel: tr("foldExpand"), closeLabel: tr("foldCollapse") };

  // Lists use the pencil affordance instead of click-anywhere-to-edit: a list is block
  // content, and nesting <ul> inside the click target's <button> is invalid HTML with
  // confusing screen-reader output. Edited as one item per line, rendered back as a list.
  const listEdit = (labelKey: string, items: string[], apply: (items: string[]) => Partial<CheckpointInput>, ordered = false) => (
    <InlineEdit
      multiline
      editIconLabel={tr(labelKey)}
      ariaLabel={tr(labelKey)}
      value={joinLines(items)}
      disabled={readOnly}
      render={(value) => {
        const lines = splitLines(value);
        if (!lines.length) return <Typography.Text type="secondary">{tr("noItems")}</Typography.Text>;
        if (ordered) return <ol className="wd-inline-list">{lines.map((line, index) => <li key={index}>{line}</li>)}</ol>;
        return <ul className="wd-inline-list">{lines.map((line, index) => <li key={index}>{line}</li>)}</ul>;
      }}
      onSave={(next) => onPatchCheckpoint(apply(splitLines(next)))}
    />
  );

  /** One labelled row of the "now" card. `tone` colours the label only when there is something to act on. */
  const row = (label: string, tone: "" | "danger" | "warn", content: ReactNode) => (
    <div className="wd-now-row" data-tone={tone || undefined}>
      <span className="wd-now-label">{label}</span>
      <div className="wd-now-value">{content}</div>
    </div>
  );

  // The rail's unread badge lands here, so this card must force itself open, scroll into
  // view AND mark itself when asked. The pending request lives in the STORE, not in a
  // component ref: the rail switches to Overview and bumps the nonce in the same click, so
  // this panel is MOUNTED BY the request — a ref initialised from the nonce would read
  // "already handled" and drop the reveal on the most common path.
  const changesFocusNonce = useWorkDesktopStore((state) => state.changesFocusNonce);
  const changesFocusAck = useWorkDesktopStore((state) => state.changesFocusAck);
  const ackChangesFocus = useWorkDesktopStore((state) => state.ackChangesFocus);
  const changesRef = useRef<HTMLDivElement>(null);
  const pendingReveal = changesFocusNonce > changesFocusAck;
  useEffect(() => {
    if (!pendingReveal) return;
    changesRef.current?.scrollIntoView({ block: "center" });
    // Acknowledging here (rather than in the rail) is what makes the request one-shot.
    ackChangesFocus();
  }, [pendingReveal, ackChangesFocus]);

  const seenLabel = lastSeenAt ? formatTimestamp(lastSeenAt) : tr("lastSeenNever");

  return <div className="wd-stack">
    <section className="wd-now" data-testid="wd-now">
      <InlineEdit rich multiline className="wd-now-summary" ariaLabel={tr("checkpointSummary")} placeholder={tr("checkpointSummary")} value={checkpoint.summary} disabled={readOnly} onSave={(next) => onPatchCheckpoint({ summary: next })} />
      <div className="wd-now-rows">
        {row(tr("next"), "", listEdit("checkpointNext", checkpoint.next_actions, (items) => ({ next_actions: items }), true))}
        {row(tr("blockers"), checkpoint.blockers.length ? "danger" : "", listEdit("checkpointBlockers", checkpoint.blockers, (items) => ({ blockers: items })))}
        {row(tr("openQuestions"), checkpoint.open_questions.length ? "warn" : "", listEdit("checkpointOpenQuestions", checkpoint.open_questions, (items) => ({ open_questions: items })))}
      </div>
      <span className="wd-muted wd-now-stamp" title={tr("savedAt")}><span>{tr("revision", { revision: checkpoint.revision })}</span> · {formatTimestamp(checkpoint.created_at) || tr("noItems")}</span>
    </section>

    {/* Unread changes sit right under "now": they are the other thing read on every visit,
        and they disappear once marked seen rather than leaving an empty card behind. */}
    {focusChanges.length > 0 || pendingReveal ? (
      <div ref={changesRef}>
        <FoldCard
          {...foldProps}
          className="wd-focus-card"
          reveal={pendingReveal}
          title={<Space size={6}><ThunderboltOutlined aria-hidden="true" />{tr("changesSinceTitle")}<span className="wd-muted">{seenLabel}</span></Space>}
          extra={!readOnly && focusChanges.length > 0 ? <Button size="small" loading={markSeenPending} onClick={onMarkSeen}>{tr("markSeen")}</Button> : null}
        >
          {focusChanges.length
            ? <div className="wd-stack">{focusChanges.slice(0, 8).map((event) => <div key={event.id}><WorkEventEntry contextId={props.contextId ?? event.context_id} event={event} /></div>)}</div>
            : <Typography.Text type="secondary">{tr("noChanges")}</Typography.Text>}
        </FoldCard>
      </div>
    ) : null}

    {props.children}

    <FoldCard {...foldProps} defaultOpen={false} title={<Space><FileTextOutlined aria-hidden="true" />{tr("background")} · {tr("goal")}</Space>}>
      <InlineEdit rich multiline ariaLabel={tr("background")} placeholder={tr("noItems")} value={background} disabled={readOnly} onSave={(next) => onPatchContext({ background: next })} />
      <Typography.Text strong>{tr("goal")}</Typography.Text>
      <InlineEdit rich multiline ariaLabel={tr("goal")} placeholder={tr("noItems")} value={goal} disabled={readOnly} onSave={(next) => onPatchContext({ goal: next })} />
    </FoldCard>

    <FoldCard {...foldProps} defaultOpen={false} title={<Space><CheckCircleOutlined aria-hidden="true" />{tr("completed")}<span className="wd-muted">{checkpoint.completed.length}</span></Space>}>
      {listEdit("checkpointCompleted", checkpoint.completed, (items) => ({ completed: items }))}
      <Typography.Text strong>{tr("checkpointEvidenceRefs")}</Typography.Text>
      {listEdit("checkpointEvidenceRefs", checkpoint.evidence_refs, (items) => ({ evidence_refs: items }))}
    </FoldCard>
  </div>;
}
