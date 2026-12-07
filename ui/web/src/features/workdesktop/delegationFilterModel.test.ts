import { describe, expect, it } from "vitest";
import { DELEGATION_STATUS_FILTERS, filterDelegationsByStatus } from "./delegationFilterModel";
import type { WorkDelegation } from "../../lib/apiWorkContext";
import type { TaskboardStatus } from "../../lib/typesProduct";

function delegation(id: string, status?: TaskboardStatus): WorkDelegation {
  return {
    id,
    request_id: `req-${id}`,
    card_id: status ? `card-${id}` : "",
    project_id: "proj",
    title: id,
    pack: "{}",
    state: "pending",
    created_at: "2026-01-01T00:00:00Z",
    // A delegation without a status stands for the two cases the API really produces:
    // an unlinked delegation and a `source_missing` one whose card was deleted.
    card: status ? ({ id: `card-${id}`, status } as never) : null,
  };
}

describe("delegation status filter", () => {
  it("offers every status the board can colour, plus all", () => {
    // `cardStatusColor` in WorkDesktopSections.tsx is the domain; a status missing here
    // would be an unfilterable row, and an extra one an empty option.
    expect([...DELEGATION_STATUS_FILTERS]).toEqual(["all", "backlog", "todo", "in_progress", "in_review", "done"]);
    expect(DELEGATION_STATUS_FILTERS[0]).toBe("all");
  });

  it("keeps the input order and never mutates it", () => {
    const items = [delegation("a", "done"), delegation("b", "todo"), delegation("c", "done")];
    expect(filterDelegationsByStatus(items, "done").map((item) => item.id)).toEqual(["a", "c"]);
    expect(filterDelegationsByStatus(items, "all").map((item) => item.id)).toEqual(["a", "b", "c"]);
    expect(items.map((item) => item.id)).toEqual(["a", "b", "c"]);
  });

  it("returns a copy for \"all\" so the caller cannot mutate the query cache", () => {
    const items = [delegation("a", "todo")];
    const all = filterDelegationsByStatus(items, "all");
    expect(all).not.toBe(items);
    all.pop();
    expect(items).toHaveLength(1);
  });

  it("matches each status exactly", () => {
    const expected: Array<[TaskboardStatus, string]> = [
      ["backlog", "a"],
      ["todo", "b"],
      ["in_progress", "c"],
      ["in_review", "d"],
      ["done", "e"],
    ];
    const items = expected.map(([status, id]) => delegation(id, status));
    for (const [status, id] of expected) {
      expect(filterDelegationsByStatus(items, status).map((item) => item.id)).toEqual([id]);
    }
  });

  it("hides a status-less delegation from any specific filter but keeps it under all", () => {
    const items = [delegation("live", "in_review"), delegation("unlinked"), delegation("missing")];
    // No status is invented for a card that does not exist: fabricating one is the
    // "fake progress" this board is built to avoid.
    for (const status of ["backlog", "todo", "in_progress", "in_review", "done"] as TaskboardStatus[]) {
      expect(filterDelegationsByStatus(items, status).map((item) => item.id)).not.toContain("unlinked");
      expect(filterDelegationsByStatus(items, status).map((item) => item.id)).not.toContain("missing");
    }
    expect(filterDelegationsByStatus(items, "in_review").map((item) => item.id)).toEqual(["live"]);
    expect(filterDelegationsByStatus(items, "all")).toHaveLength(3);
  });

  it("handles empty input and a filter that matches nothing", () => {
    expect(filterDelegationsByStatus([], "all")).toEqual([]);
    expect(filterDelegationsByStatus([], "done")).toEqual([]);
    expect(filterDelegationsByStatus([delegation("a", "todo")], "done")).toEqual([]);
  });
});
