import { useState } from "react";
import { Button, Card, Input, Popconfirm, Space, Tag, Tooltip } from "antd";
import { DownOutlined, RightOutlined, ThunderboltOutlined, WarningOutlined } from "@ant-design/icons";
import { AcceptancePanel } from "./AcceptancePanel";
import type { AcceptanceCard } from "./workDesktopView";
import { delegationExecutionActions, latestExecution, type ExecutionGateInput } from "../../lib/taskboardExecution";

/** The execution subset the delegation row reads. `TaskboardExecution` satisfies it. */
export interface DelegationExecutionView extends ExecutionGateInput {
  id: string;
  summary?: string;
  host?: { session_id?: string; turn_id?: string };
}

/**
 * The live card plus the two fields the collapsed row itself shows.
 *
 * `executions` is re-declared (hence the Omit) instead of inheriting the acceptance
 * panel's `{summary?}[]`: the row has to read `id` / `status` / `delivery_id` /
 * `host.turn_id` to decide whether the run can be cancelled or taken over, and the
 * acceptance-only shape cannot express that. Everything the panel reads still
 * satisfies `AcceptanceCard`, so the narrower type is passed straight through.
 */
export type DelegationCardView = Omit<AcceptanceCard, "executions"> & {
  id: string;
  status: string;
  executions?: DelegationExecutionView[];
};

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
 * 「取消执行」/「接管」are the single deliberate exception to that buttonless row, and
 * only as an ENTRY POINT: a run that is stuck is exactly the case where the user has
 * no reason to think of opening the card at all, so the collapsed row shows one
 * compact warning icon that merely EXPANDS the card. The dangerous action itself
 * always stays behind the fold plus a Popconfirm — a destructive 取消 must never be
 * one stray click away in a list, and doing it from a folded row would act on a
 * package the user never read. The icon is sized to the status tag (see
 * `.wd-task-rescue` in workDesktop.css) so the folded row does not grow.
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
   * The live card. Typed as the acceptance subset PLUS the three fields the collapsed
   * row shows (id/status) and reads (executions): the panel only reads the package
   * fields, while the row needs the id for its meta line, the status for the tag that
   * must stay visible while folded, and the executions to decide whether the run needs
   * a human. Structural rather than the full TaskboardCard so this stays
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
  /** Cancel the run named by the id. Only ever offered when the shared gate says so. */
  onCancelExecution?: (executionId: string) => void;
  /** Push a stuck run forward with a message. Same gate, the recover half. */
  onRecoverExecution?: (executionId: string, message: string) => void;
  /** In-flight flags so the two controls report their own request, not a shared one. */
  cancelling?: boolean;
  recovering?: boolean;
  /**
   * Initial fold state, closed by default. Only ever set by tests: the expanded
   * body cannot be reached without a click otherwise, and the runtime has no DOM
   * in the unit-test environment.
   */
  defaultOpen?: boolean;
}) {
  const {
    delegation, card, readOnly, statusColor, executionSession, tr, trLabel,
    onOpenExecution, onExecute, onReview, onCancelExecution, onRecoverExecution,
    cancelling = false, recovering = false, defaultOpen = false,
  } = props;
  const [open, setOpen] = useState(defaultOpen);
  const [recoveryText, setRecoveryText] = useState("");
  // The label describes what the NEXT click does, matching the other boards.
  const toggleLabel = open ? tr("collapse") : tr("expand");
  // Card status is shown as a tag in `extra` so the state is readable while
  // collapsed: a card awaiting review must not look identical to one still running.
  const status = card?.status;

  // ONE rule for both boards (see lib/taskboardExecution): the verdict on the LATEST
  // execution, because earlier attempts are history and cancelling one of those would
  // close the wrong ledger row.
  const latest = latestExecution(card?.executions);
  const actions = delegationExecutionActions(latest, status ?? "");
  const needsRescue = !readOnly && !!latest && (actions.canCancel || actions.canRecover);

  const submitRecover = () => {
    const text = recoveryText.trim();
    if (!text || !latest) return;
    onRecoverExecution?.(latest.id, text);
    setRecoveryText("");
  };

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
      extra={<Space size={4} wrap={false}>
        {status ? <Tag color={statusColor}>{trLabel("cardStatus", status)}</Tag> : null}
        {/* The exception to the buttonless row: an icon that only OPENS the card. It is
            the only hint that a run is stuck, and it is the thing the user reported
            missing ("找不到能操作的地方"). Sized like the tag so the row keeps its
            height; the destructive action stays behind the fold and a confirm. */}
        {!open && needsRescue ? (
          <Tooltip title={tr("rescueHint")}>
            <Button
              size="small"
              type="text"
              className="wd-task-rescue"
              aria-label={tr("rescueAction")}
              icon={<WarningOutlined aria-hidden="true" />}
              onClick={() => setOpen(true)}
            />
          </Tooltip>
        ) : null}
      </Space>}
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
          {/* Destructive, so it never fires straight from the click: the Popconfirm
              spells out that the run is terminated. Same gate as the task board. */}
          {needsRescue && actions.canCancel && latest && onCancelExecution && (
            <Popconfirm
              title={tr("cancelExecutionConfirm")}
              description={tr("cancelExecutionConfirmHint")}
              okText={tr("cancelExecution")}
              cancelText={tr("cancelKeep")}
              okButtonProps={{ danger: true }}
              onConfirm={() => onCancelExecution(latest.id)}
            >
              <Button size="small" danger loading={cancelling}>{tr("cancelExecution")}</Button>
            </Popconfirm>
          )}
        </Space>
        {/* Recover is an INPUT, not a button: there is no turn to signal, so the only
            way to move a stuck run is to say something to it. Blank text cannot be
            submitted (the button is disabled and the handler trims). */}
        {needsRescue && actions.canRecover && latest && onRecoverExecution && (
          <div className="wd-task-recover">
            <Input
              size="small"
              value={recoveryText}
              placeholder={tr("recoverPlaceholder")}
              onChange={(event) => setRecoveryText(event.target.value)}
              onPressEnter={submitRecover}
            />
            <Button
              size="small"
              type="primary"
              ghost
              loading={recovering}
              disabled={!recoveryText.trim()}
              onClick={submitRecover}
            >
              {tr("recover")}
            </Button>
          </div>
        )}
      </> : null}
    </Card>
  );
}
