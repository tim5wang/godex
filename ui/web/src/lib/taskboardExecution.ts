/**
 * The rules that decide whether a card offers "cancel this run" / "take over this
 * run" — written ONCE, because they gate a destructive button.
 *
 * They used to live inline in `taskboard/TaskBoardDialogs.tsx` (ExecutionRow). The
 * work desktop's delegation card needs exactly the same verdict — it shows the same
 * executions of the same cards — and a second copy would drift: one board offering a
 * cancel that the other refuses, or (worse) offering cancel where the run is not
 * actually bound and there is nothing to signal. So the rule lives here and both
 * call sites read it. `ExecutionRow` calls these helpers verbatim.
 *
 * Nothing here talks to the server; it is pure so both boards can be tested without a
 * DOM and without a mutation.
 */

/** The subset of an execution these rules read. `TaskboardExecution` satisfies it. */
export interface ExecutionGateInput {
  /** Optional because the delegation payload's structural card type keeps it loose;
   *  an absent status can offer nothing (see the guards below). */
  status?: string;
  /** Present once the run produced a delivery; a delivered run is not cancellable. */
  delivery_id?: string;
  /** The hosting session/turn. `turn_id` is what makes the run *bound*: there is a
   *  turn to signal, so cancel can find it instead of leaving an orphan ledger row.
   *  The open record keeps the real host shape assignable (it carries the session id,
   *  channel, key, project dir as well) without redeclaring that shape here. */
  host?: Record<string, unknown> & { turn_id?: string };
}

/** True while the run is in flight. */
export function isExecutionRunning(execution: ExecutionGateInput): boolean {
  return execution.status === "running";
}

/**
 * True when the execution is bound to a live host turn.
 *
 * Bound is the honest test for "is there anything here to signal?": a run whose host
 * carries a `turn_id` can be cancelled even if the session has since gone cold — the
 * backend's cancel closes the ledger row first and only then signals the turn
 * (`internal/services/backend/taskboard_worker_turn.go`: "It can also close a cold
 * attempt without reopening the session").
 */
export function isExecutionBound(execution: ExecutionGateInput): boolean {
  return !!execution.host?.turn_id;
}

/**
 * Whether the card may offer 「取消执行」.
 *
 * Three conditions, all of them load-bearing:
 * - bound: nothing to signal otherwise (that case is 恢复 / 「接管」 instead);
 * - no delivery: a delivered run is finished work, cancelling it is meaningless;
 * - running, or completed while the card sits in review — the latter is the "the run
 *   ended but the card is still held" case the ledger cancel exists to close.
 */
export function canCancelExecution(execution: ExecutionGateInput, cardStatus: string): boolean {
  return isExecutionBound(execution)
    && !execution.delivery_id
    && (isExecutionRunning(execution) || (execution.status === "completed" && cardStatus === "in_review"));
}

/**
 * Whether the card may offer 「接管/恢复」: a running run with NO bound turn. There is
 * no turn to cancel, so the only way forward is appending a message that pushes the
 * run again — hence a text input, not a bare button.
 */
export function canRecoverExecution(execution: ExecutionGateInput): boolean {
  return isExecutionRunning(execution) && !isExecutionBound(execution);
}

/**
 * The MOST RECENT execution: cards accumulate one per dispatch, and the row that
 * speaks for the card is the last one. Reading the first (or "any") one would offer a
 * cancel for a run that already ended — the earlier attempts are history.
 */
export function latestExecution<T>(executions: readonly T[] | undefined): T | undefined {
  return executions && executions.length > 0 ? executions[executions.length - 1] : undefined;
}

/** What a card may offer: the two verdicts, already reduced to booleans. */
export interface ExecutionActions {
  canCancel: boolean;
  canRecover: boolean;
}

const NO_ACTIONS: ExecutionActions = { canCancel: false, canRecover: false };

/**
 * The delegation board's variant of the rule: same cancel/recover verdicts, plus one
 * exclusion of its own — a `done` card has no run left to rescue, so it must not show
 * either control even if its last execution is somehow still marked running. (The
 * task board's execution list is a per-execution audit view and keeps the plain rule;
 * the delegation row is a per-card call to action.)
 */
export function delegationExecutionActions(execution: ExecutionGateInput | undefined, cardStatus: string): ExecutionActions {
  if (!execution || cardStatus === "done") return NO_ACTIONS;
  return {
    canCancel: canCancelExecution(execution, cardStatus),
    canRecover: canRecoverExecution(execution),
  };
}
