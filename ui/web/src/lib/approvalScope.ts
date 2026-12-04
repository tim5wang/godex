import type { PendingPermission } from "./types";

/** Approval scopes the approve endpoint accepts. `pattern` is what a remembered
 *  "this node + this command prefix" grant is recorded as; the UI used to send
 *  only `once` / `session`, which for node_exec all collapsed to `once`. */
export type ApprovalScope = "once" | "session" | "pattern";

export type RememberedApproval =
  | { scope: ApprovalScope; labelKey: string; node: string }
  | null;

/** nodeIDFromRequest returns the node a node_exec call targets, or "" when the
 *  request carries none. The backend refuses to remember a prefix without it, so
 *  the UI must not offer the wider button either. */
export function nodeIDFromRequest(item: PendingPermission): string {
  if ((item.request.tool_name ?? "").trim().toLowerCase() !== "node_exec") {
    return "";
  }
  const id = item.request.input?.["id"];
  return typeof id === "string" ? id.trim() : "";
}

/**
 * rememberedApproval describes the "don't ask me again" button for one pending
 * request:
 *
 *  - node_exec → `pattern`, labelled with the node it is scoped to. The grant the
 *    backend records is "this node + this command prefix", never the session, so
 *    the label must not say "session". A high-risk command still approves one
 *    call at a time (the backend keeps that floor), which the label states.
 *  - every other tool → `session`, exactly as before.
 *
 * Returns null when there is nothing wider to offer (node_exec without a node id).
 */
export function rememberedApproval(item: PendingPermission): RememberedApproval {
  const tool = (item.request.tool_name ?? "").trim().toLowerCase();
  if (tool === "node_exec") {
    const node = nodeIDFromRequest(item);
    if (!node) {
      return null;
    }
    return { scope: "pattern", labelKey: "chat.allowNodeExecPrefix", node };
  }
  return { scope: "session", labelKey: "chat.allowSession", node: "" };
}
