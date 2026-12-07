import { describe, expect, it } from "vitest";
import { filterTodosByStatus, sortTodosNewestFirst } from "./todoBoardModel";
import type { WorkTodo, WorkTodoStatus } from "../../lib/apiWorkContext";

function todo(id: string, position: number, createdAt: string, status: WorkTodoStatus = "todo"): WorkTodo {
  return {
    id,
    context_id: "ctx",
    text: id,
    status,
    owner: "",
    due_at: "",
    source: "agent",
    position,
    version: 1,
    created_at: createdAt,
    updated_at: createdAt,
  };
}

describe("todo board ordering", () => {
  it("puts the newest position first and does not mutate the input", () => {
    const todos = [todo("a", 1, "2026-01-01T10:00:00Z"), todo("b", 3, "2026-01-01T12:00:00Z"), todo("c", 2, "2026-01-01T11:00:00Z")];
    const ordered = sortTodosNewestFirst(todos);
    expect(ordered.map((item) => item.id)).toEqual(["b", "c", "a"]);
    expect(todos.map((item) => item.id)).toEqual(["a", "b", "c"]);
  });

  it("falls back to created_at descending when positions tie", () => {
    const todos = [todo("old", 7, "2026-02-01T09:00:00Z"), todo("new", 7, "2026-02-01T09:30:00Z"), todo("mid", 7, "2026-02-01T09:15:00Z")];
    expect(sortTodosNewestFirst(todos).map((item) => item.id)).toEqual(["new", "mid", "old"]);
  });

  it("keeps the incoming order when position and created_at both tie", () => {
    const todos = [todo("first", 2, "2026-03-01T00:00:00Z"), todo("second", 2, "2026-03-01T00:00:00Z"), todo("third", 2, "2026-03-01T00:00:00Z")];
    expect(sortTodosNewestFirst(todos).map((item) => item.id)).toEqual(["first", "second", "third"]);
  });

  it("sorts a single item and an empty list without surprises", () => {
    expect(sortTodosNewestFirst([])).toEqual([]);
    expect(sortTodosNewestFirst([todo("only", 4, "2026-01-01T00:00:00Z")]).map((item) => item.id)).toEqual(["only"]);
  });
});

describe("todo board status filter", () => {
  const todos = [todo("t", 1, "2026-01-01T00:00:00Z", "todo"), todo("d", 2, "2026-01-01T01:00:00Z", "doing"), todo("x", 3, "2026-01-01T02:00:00Z", "done"), todo("b", 4, "2026-01-01T03:00:00Z", "blocked")];

  it("returns everything for the all filter, in order", () => {
    expect(filterTodosByStatus(todos, "all").map((item) => item.id)).toEqual(["t", "d", "x", "b"]);
  });

  it("returns only the matching status", () => {
    expect(filterTodosByStatus(todos, "done").map((item) => item.id)).toEqual(["x"]);
    expect(filterTodosByStatus(todos, "blocked").map((item) => item.id)).toEqual(["b"]);
  });

  it("returns an empty list when nothing matches, so the UI can tell it apart from an empty board", () => {
    expect(filterTodosByStatus([todo("t", 1, "2026-01-01T00:00:00Z", "todo")], "done")).toEqual([]);
  });
});
