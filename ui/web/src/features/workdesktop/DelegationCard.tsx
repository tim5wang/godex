import { useState } from "react";
import { Button, Card, Space, Tag } from "antd";
import { DownOutlined, RightOutlined, ThunderboltOutlined } from "@ant-design/icons";
import { AcceptancePanel } from "./AcceptancePanel";
import type { AcceptanceCard } from "./workDesktopView";

/** The live card plus the two fields the collapsed row itself shows. */
export type DelegationCardView = AcceptanceCard & { id: string; status: string };

/**
 * DelegationCard renders one delegated card in the desktop's 委派 board.
 *
 * Collapsed by default, showing only the title row: a lead-agent card carries a
 * full acceptance package (run summary, per-item evidence, touched paths, open
 * questions), and a list of several expanded cards is unreadable in the dock's
 * width. The title row is the toggle — the same disclosure the knowledge board
 * already uses — so the reading gesture does not differ between boards.
 *
 * Opening is deliberately required before acting on the card: accepting means
 * "the evidence is sufficient", and the evidence is exactly what is folded away.
 * Making 验收 reachable while collapsed would let a reviewer accept a package they
 * never saw, which is the failure AcceptancePanel exists to prevent. The cheap,
 * non-verdicting affordances (open the execution, dispatch a run) stay inside the
 * fold as well: they are the first thing you do after deciding to look, and keeping
 * every row buttonless is what makes the collapsed list scannable.
 *
 * The body NEVER renders `delegation.pack`. That field is the frozen delegation
 * snapshot — a JSON document measured at 36k–50k characters in real data — and
 * passing it as the acceptance fallback is what dumped a wall of JSON into the
 * panel whenever a card had no checklist. When there is nothing structured to show,
 * the panel says so in one line instead.
 */
export function DelegationCard(props: {
  delegation: { id: string; title: string };
  /**
   * The live card. Typed as the acceptance subset PLUS the two fields the collapsed
   * row shows (id/status): the panel only reads the package fields, while the row
   * needs the id for its meta line and the status for the tag that must stay visible
   * while folded. Structural rather than the full TaskboardCard so this stays
   * unit-testable without fabricating a whole card.
   */
  card: DelegationCardView | undefined;
  readOnly: boolean;
  statusColor: string;
  executionSession?: string;
  tr: (key: string, vars?: Record<string, string | number>) => string;
  trLabel: (prefix: string, value: string) => string;
  onOpenExecution?: () => void;
  onExecute?: () => void;
  onReview?: (action: "complete" | "reject") => void;
  /**
   * Initial fold state, closed by default. Only ever set by tests: the expanded
   * body cannot be reached without a click otherwise, and the runtime has no DOM
   * in the unit-test environment.
   */
  defaultOpen?: boolean;
}) {
  const { delegation, card, readOnly, statusColor, executionSession, tr, trLabel, onOpenExecution, onExecute, onReview, defaultOpen = false } = props;
  const [open, setOpen] = useState(defaultOpen);
  // The label describes what the NEXT click does, matching the other boards.
  const toggleLabel = open ? tr("collapse") : tr("expand");
  // Card status is shown as a tag in `extra` so the state is readable while
  // collapsed: a card awaiting review must not look identical to one still running.
  const status = card?.status;

  return (
    <Card
      size="small"
      className="wd-task"
      data-expanded={open ? "true" : "false"}
      title={
        // Whole head is one button so the title is both label and hit target. No
        // aria-label on purpose: it would override the accessible name and hide the
        // title (the content) from screen readers; aria-expanded carries the state.
        <button
          type="button"
          className="wd-task-head"
          aria-expanded={open}
          title={toggleLabel}
          onClick={() => setOpen((prev) => !prev)}
        >
          {open ? <DownOutlined aria-hidden="true" /> : <RightOutlined aria-hidden="true" />}
          <span className="wd-task-title">{delegation.title}</span>
        </button>
      }
      extra={status ? <Tag color={statusColor}>{trLabel("cardStatus", status)}</Tag> : null}
    >
      {open ? <>
        {/* `fallback` is intentionally a short line, never delegation.pack: an
            unparseable snapshot is not readable content, and rendering it is what
            made one card taller than the viewport. */}
        <AcceptancePanel card={card} fallback={tr("noItems")} tr={tr} />
        {card
          ? <div className="wd-muted">{tr("cardState")} · {trLabel("cardStatus", status ?? "")} · {card.id}</div>
          : <div className="wd-muted">{tr("cardMissing")}</div>}
        <Space wrap style={{ marginTop: 12 }}>
          {executionSession && onOpenExecution && <Button size="small" onClick={onOpenExecution}>{tr("openExecution")}</Button>}
          {card && !readOnly && onExecute && <Button size="small" type="primary" icon={<ThunderboltOutlined aria-hidden="true" />} onClick={onExecute}>{tr("execute")}</Button>}
          {card && !readOnly && status === "in_review" && onReview && <>
            <Button size="small" onClick={() => onReview("complete")}>{tr("reviewAccept")}</Button>
            <Button size="small" danger onClick={() => onReview("reject")}>{tr("reviewReject")}</Button>
          </>}
        </Space>
      </> : null}
    </Card>
  );
}
