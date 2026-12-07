import type { WorkTodo, WorkTodoStatus } from "../../lib/apiWorkContext";

// TodoStatusFilter is the Segmented control's value domain: the four real statuses
// plus "all". It is deliberately a UI-only type — the server knows nothing about it.
export type TodoStatusFilter = WorkTodoStatus | "all";

// Order matters: it is the left-to-right order of the filter control.
export const TODO_STATUS_FILTERS: readonly TodoStatusFilter[] = ["all", "todo", "doing", "done", "blocked"];

function timestamp(value: string): number {
  const parsed = Date.parse(value);
  return Number.isNaN(parsed) ? 0 : parsed;
}

/**
 * sortTodosNewestFirst orders plan items newest-first without mutating the input.
 *
 * The server lists items in creation order (`ORDER BY position, created_at, id` in
 * internal/core/workcontext/todos.go) because new items get `position = MAX+1`. In
 * the dock that reads backwards: the item you just added lands at the bottom. So the
 * display order is reversed here, in the client, and the query is left alone —
 * other consumers still rely on the server's ascending order.
 *
 * `position` is the primary key, descending. Items sharing a position (only possible
 * with hand-written rows or an interrupted insert) fall back to `created_at`
 * descending, and a full tie keeps the incoming order, which `Array#sort` preserves.
 */
export function sortTodosNewestFirst(todos: readonly WorkTodo[]): WorkTodo[] {
  return [...todos].sort((a, b) => {
    if (a.position !== b.position) return b.position - a.position;
    const at = timestamp(a.created_at);
    const bt = timestamp(b.created_at);
    if (at !== bt) return bt - at;
    return 0;
  });
}

/** filterTodosByStatus keeps only the items of the selected status; "all" keeps every item. */
export function filterTodosByStatus(todos: readonly WorkTodo[], filter: TodoStatusFilter): WorkTodo[] {
  if (filter === "all") return [...todos];
  return todos.filter((todo) => todo.status === filter);
}
