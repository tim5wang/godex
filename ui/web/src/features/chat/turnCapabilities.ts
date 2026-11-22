import type { Snapshot, TurnCapabilities } from "../../lib/types";

export function applyTurnCapabilities(snapshot: Snapshot | undefined, turnId: string, capabilities: TurnCapabilities) {
  const turn = snapshot?.turns?.find((record) => record.id === turnId);
  if (!snapshot || !turn) return snapshot;
  const previous = turn.capabilities;
  if (previous && (
    previous.calls_started > capabilities.calls_started ||
    (previous.state === "revoked" && capabilities.state !== "revoked")
  )) return snapshot;
  return {
    ...snapshot,
    turns: snapshot.turns?.map((record) => record === turn ? { ...record, capabilities } : record),
  };
}
