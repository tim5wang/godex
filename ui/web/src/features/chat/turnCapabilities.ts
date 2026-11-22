import type { Snapshot, TurnCapabilities } from "../../lib/types";

export function applyTurnCapabilities(snapshot: Snapshot | undefined, turnId: string, capabilities: TurnCapabilities) {
  const turn = snapshot?.turns?.find((record) => record.id === turnId);
  if (!snapshot || !turn) return snapshot;
  const updated = mergeTaskCapabilities(turn.capabilities, capabilities);
  if (turn.capabilities === updated) return snapshot;
  return {
    ...snapshot,
    turns: snapshot.turns?.map((record) => record === turn ? { ...record, capabilities: updated } : record),
  };
}

export function mergeTaskCapabilities(previous: TurnCapabilities | undefined, capabilities: TurnCapabilities) {
  const base = previous && previous.calls_started > capabilities.calls_started ? previous : capabilities;
  const revoked = [...new Set([...(previous?.revoked_actions ?? []), ...(capabilities.revoked_actions ?? [])])];
  const wholeScopeRevoked = previous?.state === "revoked" || capabilities.state === "revoked";
  return wholeScopeRevoked || revoked.length
    ? {
        ...base,
        state: wholeScopeRevoked ? "revoked" : base.state,
        revoked_actions: revoked.length ? revoked : undefined,
        active: wholeScopeRevoked ? [] : base.active?.filter((action) => !revoked.includes(action)),
      }
    : base;
}
