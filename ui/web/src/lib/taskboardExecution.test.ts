import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import {
  canCancelExecution,
  canRecoverExecution,
  delegationExecutionActions,
  isExecutionBound,
  isExecutionRunning,
  latestExecution,
} from "./taskboardExecution";

// These functions decide whether a DESTRUCTIVE button ("取消执行") is offered, and they
// are shared by the task board and the work desktop's delegation card. The cases below
// are the two shapes seen in real data plus the ones that must stay quiet.
describe("execution gates", () => {
  const boundRunning = { status: "running", host: { turn_id: "turn-1" } };
  const coldRunning = { status: "running", host: { session_id: "s1" } };
  const deliveredRunning = { status: "running", delivery_id: "delivery-1", host: { turn_id: "turn-1" } };
  const boundFailed = { status: "failed", host: { turn_id: "turn-1" } };
  const boundCompleted = { status: "completed", host: { turn_id: "turn-1" } };

  it("reads running and bound from the execution itself", () => {
    expect(isExecutionRunning(boundRunning)).toBe(true);
    expect(isExecutionRunning(boundCompleted)).toBe(false);
    expect(isExecutionBound(boundRunning)).toBe(true);
    expect(isExecutionBound(coldRunning)).toBe(false);
    // An execution with no host at all is never bound — nothing to signal.
    expect(isExecutionBound({ status: "running" })).toBe(false);
  });

  it("offers cancel for the formula-card shape: running, bound, no delivery", () => {
    expect(canCancelExecution(boundRunning, "in_progress")).toBe(true);
  });

  it("offers cancel for a bound run whose card is stuck in review", () => {
    // The ledger cancel exists to close this case too ("can close a cold attempt
    // without reopening the session"), so it must not be dropped here.
    expect(canCancelExecution(boundCompleted, "in_review")).toBe(true);
    // …but only while the card is actually in review.
    expect(canCancelExecution(boundCompleted, "in_progress")).toBe(false);
  });

  it("never offers cancel for a delivered run", () => {
    expect(canCancelExecution(deliveredRunning, "in_progress")).toBe(false);
  });

  it("never offers cancel for a finished or failed run", () => {
    expect(canCancelExecution(boundFailed, "in_review")).toBe(false);
    expect(canCancelExecution(boundCompleted, "done")).toBe(false);
  });

  it("offers recover only for the old B-card shape: running and unbound", () => {
    expect(canRecoverExecution(coldRunning)).toBe(true);
    expect(canRecoverExecution(boundRunning)).toBe(false);
    expect(canRecoverExecution({ status: "completed" })).toBe(false);
    // A delivered run is not stuck, whatever its status field says.
    expect(canRecoverExecution({ status: "running", host: {} })).toBe(true);
  });

  it("takes the MOST RECENT execution, never the first or an arbitrary one", () => {
    const first = { id: "exec-1", status: "running", host: { turn_id: "t1" } };
    const last = { id: "exec-2", status: "completed", delivery_id: "d1" };
    expect(latestExecution([first, last])?.id).toBe("exec-2");
    expect(latestExecution([first])?.id).toBe("exec-1");
    expect(latestExecution([])).toBeUndefined();
    expect(latestExecution(undefined)).toBeUndefined();
    // The whole point: the cancel verdict follows the LATEST row, so a card whose first
    // attempt is still marked running does not offer a cancel for that dead attempt.
    expect(delegationExecutionActions(latestExecution([first, last]), "in_review")).toEqual({ canCancel: false, canRecover: false });
  });

  it("offers nothing for a done card, a missing execution or a delivered run", () => {
    expect(delegationExecutionActions(undefined, "in_progress")).toEqual({ canCancel: false, canRecover: false });
    expect(delegationExecutionActions(boundRunning, "done")).toEqual({ canCancel: false, canRecover: false });
    expect(delegationExecutionActions(deliveredRunning, "in_review")).toEqual({ canCancel: false, canRecover: false });
    expect(delegationExecutionActions(coldRunning, "done")).toEqual({ canCancel: false, canRecover: false });
  });

  it("maps both real card shapes onto exactly one control each", () => {
    expect(delegationExecutionActions(boundRunning, "in_progress")).toEqual({ canCancel: true, canRecover: false });
    expect(delegationExecutionActions(coldRunning, "in_progress")).toEqual({ canCancel: false, canRecover: true });
  });
});

// The rule exists once. TaskBoardDialogs' ExecutionRow used to hold its own copy
// (`bound && !delivery_id && (running || …)`), which is exactly how one board ends up
// offering a destructive action the other refuses. This is asserted at the source
// level because the duplication — not the behaviour — is the defect: two agreeing copies
// still pass every behavioural test.
describe("task board reuses the shared gate", () => {
  const source = readFileSync(new URL("../features/taskboard/TaskBoardDialogs.tsx", import.meta.url), "utf8");

  it("imports the shared helpers", () => {
    expect(source).toContain('from "../../lib/taskboardExecution"');
    expect(source).toContain("canCancelExecution(execution, card.status)");
  });

  it("no longer re-implements the bound/cancel rule inside ExecutionRow", () => {
    // Scoped to the row component: the file still has an unrelated card-level
    // "is any execution running?" check further down, and that is not this rule.
    const start = source.indexOf("function ExecutionRow(");
    expect(start).toBeGreaterThan(-1);
    const row = source.slice(start, source.indexOf("\n}\n", start));
    expect(row).toContain("isExecutionRunning(execution)");
    expect(row).toContain("canRecoverExecution(execution)");
    expect(row).not.toContain('execution.status === "running"');
    expect(row).not.toContain("!!execution.host?.turn_id");
    // The recover gate is the shared predicate too, not a re-spelled `running && !bound`.
    expect(row).not.toContain("running && !bound");
  });
});
