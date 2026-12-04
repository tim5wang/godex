import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { ApprovalBanner, ApprovalList } from "./ApprovalPanels";
import type { PendingPermission } from "../../../lib/types";

vi.mock("../../../i18n", () => ({
  useI18n: () => ({
    t: (key: string, vars?: Record<string, string | number>) =>
      vars && Object.keys(vars).length > 0
        ? `${key}(${Object.entries(vars).map(([k, v]) => `${k}=${v}`).join(",")})`
        : key,
  }),
}));

function pending(overrides: Partial<PendingPermission["request"]> = {}): PendingPermission {
  return {
    id: "perm-1",
    created_at: "2026-01-01T00:00:00Z",
    request: { tool_name: "node_exec", action: "exec", command: "go test ./...", input: { id: "node-a", command: "go test ./..." }, ...overrides },
  };
}

const approving = {
  isPending: false,
  mutate: () => undefined,
} as unknown as Parameters<typeof ApprovalList>[0]["approving"];
const denying = {
  isPending: false,
  mutate: () => undefined,
} as unknown as Parameters<typeof ApprovalList>[0]["denying"];

describe("ApprovalPanels node_exec wording", () => {
  // The card's requirement: the wider button must not claim a session-wide
  // grant. node_exec remembers "this node + this command prefix", so the label
  // names the node and the "Allow session" wording is gone.
  it("labels the wider node_exec button with the node, not the session", () => {
    const html = renderToStaticMarkup(<ApprovalList items={[pending()]} approving={approving} denying={denying} />);
    expect(html).not.toContain("chat.allowSession");
    expect(html).toContain("chat.allowNodeExecPrefix(node=node-a)");
    expect(html).toContain("chat.allowNodeExecPrefixHint");
    expect(html).toContain("chat.allowOnce");
    expect(html).toContain("chat.deny");
  });

  it("keeps the session wording for every other tool", () => {
    const bash = pending({ tool_name: "bash", command: "uptime", input: { command: "uptime" } });
    const html = renderToStaticMarkup(<ApprovalList items={[bash]} approving={approving} denying={denying} />);
    expect(html).toContain("chat.allowSession");
    expect(html).not.toContain("chat.allowNodeExecPrefix");
  });

  // Without a node id the backend falls back to a single-use grant, so offering
  // a "remember this" button would promise something it will not do.
  it("offers no wider grant for a node_exec request with no node id", () => {
    const html = renderToStaticMarkup(<ApprovalList items={[pending({ input: { command: "go test ./..." } })]} approving={approving} denying={denying} />);
    expect(html).not.toContain("chat.allowSession");
    expect(html).not.toContain("chat.allowNodeExecPrefix");
    expect(html).toContain("chat.allowOnce");
  });

  it("uses the same wording in the banner", () => {
    const html = renderToStaticMarkup(<ApprovalBanner items={[pending()]} approving={approving} denying={denying} />);
    expect(html).not.toContain("chat.allowSession");
    expect(html).toContain("chat.allowNodeExecPrefix(node=node-a)");
  });
});
