import { expect, test } from "@playwright/test";
import type { TurnCapabilities } from "../src/lib/typesAgent";
import { mockBackend } from "./fixtures";

test("turn inspector shows live capability receipts and revokes the selected turn", async ({ page }) => {
  await mockBackend(page);
  await page.addInitScript(() => localStorage.setItem("godex:web:locale", "en"));
  const sessionId = "playwright-session";
  const turnId = "turn-capabilities";
  const timestamp = "2026-11-22T06:00:00Z";
  let capabilities: TurnCapabilities = {
    resource: "work_context://architecture",
    policy_version: "desktop-architecture/v1",
    authorization: "desktop_session_role",
    call_limit: 4,
    calls_started: 1,
    allowed: ["desktop_architecture_read", "desktop_architecture_preview"],
    selected: ["desktop_architecture_preview"],
    active: ["desktop_architecture_preview"],
    state: "open",
    receipts: [{
      action: "desktop_architecture_preview", status: "completed", ref: "preview-123",
      delivery: { kind: "architecture_preview", resource_id: "architecture", id: "preview-123" },
    }],
  };
  await page.route(`**/api/sessions/${sessionId}`, (route) => route.fulfill({ json: {
    session_id: sessionId,
    locator: { channel: "web", key: sessionId },
    messages: [],
    timeline: [],
    updated_at: timestamp,
    active_turn_id: turnId,
    running: true,
    turns: [
      { id: "old-turn", status: "completed", summary: "Earlier turn", started_at: timestamp, updated_at: timestamp },
      { id: turnId, status: "running", summary: "Prepare a draft", started_at: timestamp, updated_at: timestamp, capabilities },
    ],
  } }));
  let revoked = 0;
  await page.route(`**/api/sessions/${sessionId}/turns/${turnId}/capabilities/revoke*`, (route) => {
    expect(route.request().method()).toBe("POST");
    const action = new URL(route.request().url()).searchParams.get("action");
    if (action !== null) {
      expect(action).toBe("desktop_architecture_preview");
      capabilities = { ...capabilities, revoked_actions: [action], active: ["desktop_architecture_read"] };
      return route.fulfill({ json: capabilities });
    }
    revoked++;
    capabilities = { ...capabilities, state: "revoked", active: [] };
    return route.fulfill({ json: capabilities });
  });
  let draftReads = 0;
  let draftStatus = "draft";
  let publishAttempts = 0;
  await page.route("**/api/v1/work-contexts/architecture/architecture/previews/preview-123", (route) => {
    expect(route.request().method()).toBe("GET");
    draftReads++;
    if (draftReads > 1) return route.fulfill({ status: 403, json: { error: "Preview access denied" } });
    return route.fulfill({ json: {
      architecture: { nodes: [{ id: "api", name: "Draft API", kind: "service", paths: ["api/"] }] },
      preview_id: "preview-123", base_revision: 4, expires_at: new Date(Date.now() + 60_000).toISOString(),
      preview_status: draftStatus,
    } });
  });
  await page.route("**/api/v1/work-contexts/architecture/architecture/commit", (route) => {
    expect(route.request().method()).toBe("POST");
    expect(route.request().postDataJSON()).toEqual({ preview_id: "preview-123", idempotency_key: "web-commit-preview-123" });
    if (++publishAttempts === 1) {
      return route.fulfill({ status: 409, json: { error: "Architecture revision conflict" } });
    }
    draftStatus = "committed";
    return route.fulfill({ json: { preview_id: "preview-123", architecture: { revision: 5, nodes: [] } } });
  });
  await page.route("**/api/v1/work-contexts/architecture/architecture/withdraw", (route) => {
    expect(route.request().method()).toBe("POST");
    expect(route.request().postDataJSON()).toEqual({ preview_id: "preview-123", idempotency_key: "web-withdraw-preview-123" });
    draftStatus = "withdrawn";
    return route.fulfill({ json: { preview_id: "preview-123", architecture: { revision: 6, nodes: [] } } });
  });
  let releaseStream!: () => void;
  const streamReady = new Promise<void>((resolve) => { releaseStream = resolve; });
  await page.route(`**/api/sessions/${sessionId}/events?*`, async (route) => {
    await streamReady;
    const event = (type: string, payload: unknown) => `data: ${JSON.stringify({
      type, payload, session_id: sessionId, turn_id: turnId, timestamp,
    })}\n\n`;
    await route.fulfill({
      contentType: "text/event-stream",
      body: event("assistant_text_delta", { role: "assistant", text: "Draft is still streaming." }) +
        event("turn_capabilities_changed", capabilities),
    });
  });

  await page.goto(`/chat/web/${sessionId}`);
  await page.getByRole("button", { name: "Status", exact: true }).click();
  await page.getByRole("tab", { name: "Turns", exact: true }).click();
  const section = page.locator("details.turn-capabilities");
  await expect(section).toHaveCount(1);
  await expect(section.locator("summary")).toContainText("1 / 4 calls used · Available");
  await section.getByText("Task capabilities", { exact: true }).click();
  await expect(section.getByText("Preview architecture draft").first()).toBeVisible();
  await expect(section.getByText("preview-123", { exact: true })).toBeVisible();
  const openDraft = section.getByRole("button", { name: "Open architecture draft" });
  await openDraft.click();
  const dialog = page.getByRole("dialog", { name: "Architecture draft" });
  await expect(dialog.getByText("Base revision", { exact: true })).toBeVisible();
  await expect(dialog.getByText("4", { exact: true })).toBeVisible();
  await expect(dialog.getByText("Draft API", { exact: true })).toBeVisible();
  expect(publishAttempts).toBe(0);
  await dialog.getByRole("button", { name: /Publish draft$/ }).click();
  await expect(page.getByText("Publish this architecture draft?")).toBeVisible();
  await page.locator(".ant-popconfirm").getByRole("button", { name: /Publish draft$/ }).click();
  await expect(dialog.getByText("Architecture revision conflict")).toBeVisible();
  await expect(dialog.getByText("Draft API", { exact: true })).toBeVisible();
  await dialog.getByRole("button", { name: /Publish draft$/ }).click();
  await page.locator(".ant-popconfirm").getByRole("button", { name: /Publish draft$/ }).click();
  await expect(dialog.getByText("Published", { exact: true })).toBeVisible();
  await dialog.getByRole("button", { name: /Withdraw publication$/ }).click();
  await page.locator(".ant-popconfirm").getByRole("button", { name: /Withdraw publication$/ }).click();
  await expect(dialog.getByText("Withdrawn", { exact: true })).toBeVisible();
  await dialog.getByRole("button", { name: "Close" }).click();
  await expect(dialog).toHaveCount(0);

  capabilities = {
    ...capabilities, calls_started: 2, active: [],
    last_approval_wait: { tool: "tool_exchange", action: "mutate", request_id: "approval-123" },
  };
  releaseStream();
  await expect(section.locator("summary")).toContainText("2 / 4 calls used");
  await expect(section.getByText("Last approval pause", { exact: true })).toBeVisible();
  await expect(section.getByText("tool_exchange · mutate · approval-123", { exact: true })).toBeVisible();

  await section.getByRole("button", { name: "Revoke Preview architecture draft", exact: true }).click();
  await expect(page.getByText("Revoke Preview architecture draft for this turn?")).toBeVisible();
  await page.locator(".ant-popconfirm").getByRole("button", { name: "Revoke action", exact: true }).click();
  await expect(section.getByText("Revoked actions", { exact: true })).toBeVisible();
  await expect(section.locator("summary")).toContainText("2 / 4 calls used · Available");
  await expect(section.getByRole("button", { name: "Revoke Preview architecture draft", exact: true })).toHaveCount(0);
  await expect(section.getByRole("button", { name: "Revoke Read architecture", exact: true })).toBeVisible();

  await section.getByRole("button", { name: "Revoke capabilities", exact: true }).click();
  await expect(page.getByText("Revoke this turn’s capabilities?")).toBeVisible();
  await page.locator(".ant-popconfirm").getByRole("button", { name: "Revoke capabilities", exact: true }).click();
  await expect(section.locator("summary")).toContainText("2 / 4 calls used · Revoked");
  await expect(section.getByText("preview-123", { exact: true })).toBeVisible();
  await openDraft.click();
  await expect(dialog.getByText(/Preview access denied/)).toBeVisible();
  await expect(dialog.getByText("Draft API", { exact: true })).toHaveCount(0);
  await dialog.getByRole("button", { name: "Close" }).click();
  expect(draftReads).toBe(2);
  await expect(section.getByRole("button", { name: "Revoke capabilities", exact: true })).toHaveCount(0);
  expect(revoked).toBe(1);
  // The status update changes only turn metadata. An assistant delta stays in the feed.
  await expect(page.getByText("Draft is still streaming.", { exact: true })).toHaveCount(1);
});
