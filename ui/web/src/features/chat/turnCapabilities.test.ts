import { expect, it } from "vitest";
import type { Snapshot, TurnCapabilities } from "../../lib/types";
import { applyTurnCapabilities } from "./turnCapabilities";

it("keeps action revocations and newer receipts across out-of-order updates", () => {
  const turnId = "turn-1";
  const timestamp = "2026-11-22T07:00:00Z";
  const current: TurnCapabilities = {
    resource: "work_context://desktop",
    policy_version: "desktop-architecture/v1",
    authorization: "desktop_session_role",
    calls_started: 2,
    call_limit: 4,
    state: "open",
    active: ["read", "preview"],
    receipts: [{ action: "preview", ref: "draft-2", status: "completed" }],
  };
  const snapshot: Snapshot = {
    session_id: "web-1",
    locator: { channel: "web", key: "web-1" },
    messages: [],
    running: true,
    updated_at: timestamp,
    turns: [{ id: turnId, status: "running", started_at: timestamp, updated_at: timestamp, capabilities: current }],
  };
  const revoked = applyTurnCapabilities(snapshot, turnId, {
    ...current,
    calls_started: 1,
    receipts: [],
    revoked_actions: ["preview"],
    active: ["read"],
  });
  const afterStaleEvent = applyTurnCapabilities(revoked, turnId, current);
  expect(afterStaleEvent?.turns?.[0].capabilities).toMatchObject({
    calls_started: 2,
    receipts: current.receipts,
    revoked_actions: ["preview"],
    active: ["read"],
  });
});
