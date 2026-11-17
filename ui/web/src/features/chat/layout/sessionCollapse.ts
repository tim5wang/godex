// Collapse state for the chat sessions rail.
//
// Pure functions so the interaction is unit-testable: the rail itself only
// holds the state and renders. The rules encoded here are the ones that were
// easy to break when the logic lived inline in the component.

/**
 * Fold state for the workspace groups.
 *
 * Two layers on purpose:
 *  - `allCollapsed` is the global default every group follows, so a group that
 *    appears later (a refresh adds a directory) inherits the current state;
 *  - `overrides` records per-group choices made since the last global toggle, so
 *    folding one group by hand is not undone by the next global action.
 */
export interface CollapseState {
  allCollapsed: boolean;
  overrides: Record<string, boolean>;
}

export const INITIAL_COLLAPSE_STATE: CollapseState = { allCollapsed: false, overrides: {} };

/** A search is active. Trimming matters: a whitespace-only query lists everything,
 *  so it must not count as searching. */
export function isSearching(query: string): boolean {
  return query.trim() !== "";
}

/**
 * Whether one group renders folded.
 *
 * While searching every group renders expanded — including groups the user
 * folded by hand. Letting a manual fold win here meant typing a query and seeing
 * nothing, with the matching chat sitting folded inside a collapsed directory.
 */
export function isGroupCollapsed(state: CollapseState, key: string, searching: boolean): boolean {
  if (searching) return false;
  return state.overrides[key] ?? state.allCollapsed;
}

/**
 * Fold/unfold one group.
 *
 * A no-op while searching: every group renders expanded then, so the click could
 * not change anything the user can see. Recording an override anyway would fold
 * that group unexpectedly once the query is cleared. Returning the same state
 * object also keeps React from re-rendering for a change that never happened.
 */
export function toggleGroupCollapsed(state: CollapseState, key: string, searching: boolean): CollapseState {
  if (searching) return state;
  return {
    ...state,
    overrides: { ...state.overrides, [key]: !isGroupCollapsed(state, key, searching) },
  };
}

/**
 * Fold/unfold every group.
 *
 * Per-group choices are dropped so the new global state applies everywhere;
 * keeping them would leave a previously hand-folded group stuck after an
 * "expand all".
 */
export function toggleAllCollapsed(state: CollapseState): CollapseState {
  return { allCollapsed: !state.allCollapsed, overrides: {} };
}
