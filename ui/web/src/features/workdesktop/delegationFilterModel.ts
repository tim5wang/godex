import type { WorkDelegation } from "../../lib/apiWorkContext";
import type { TaskboardStatus } from "../../lib/typesProduct";

/**
 * DelegationStatusFilter is the Segmented control's value domain: the five real
 * card statuses plus "all". It mirrors TodoStatusFilter — UI-only, the server
 * knows nothing about it.
 */
export type DelegationStatusFilter = TaskboardStatus | "all";

/**
 * Order matters: it is the left-to-right order of the filter control, and it
 * follows the card lifecycle (backlog -> done), with "all" first.
 *
 * The domain is exactly `cardStatusColor` in WorkDesktopSections.tsx: a status
 * the board cannot colour must not be offered as a filter either.
 */
export const DELEGATION_STATUS_FILTERS: readonly DelegationStatusFilter[] = ["all", "backlog", "todo", "in_progress", "in_review", "done"];

/**
 * filterDelegationsByStatus keeps only the delegations whose LIVE card carries
 * the selected status; "all" keeps every delegation.
 *
 * A delegation with no live card (`card` absent — an unlinked delegation, or a
 * `source_missing` one whose card was deleted) has NO status, so it cannot match
 * a specific filter and is hidden by one. That is deliberate rather than an
 * oversight: inventing a status would be the "fabricated progress" this board
 * exists to avoid, and such a row stays one click away under "全部". The board
 * names the filter in its empty state for exactly this reason, so a hidden row
 * never reads as a lost one.
 *
 * Pure and non-mutating: it never reorders and never touches the input array.
 */
export function filterDelegationsByStatus(delegations: readonly WorkDelegation[], filter: DelegationStatusFilter): WorkDelegation[] {
  if (filter === "all") return [...delegations];
  return delegations.filter((delegation) => delegation.card?.status === filter);
}
