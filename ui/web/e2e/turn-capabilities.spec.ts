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
  await expect(dialog.getByRole("heading", { name: "Draft API", exact: true })).toBeVisible();
  expect(publishAttempts).toBe(0);
  await dialog.getByRole("button", { name: /Publish draft$/ }).click();
  await expect(page.getByText("Publish this architecture draft?")).toBeVisible();
  await page.locator(".ant-popconfirm").getByRole("button", { name: /Publish draft$/ }).click();
  await expect(dialog.getByText("Architecture revision conflict")).toBeVisible();
  await expect(dialog.getByRole("heading", { name: "Draft API", exact: true })).toBeVisible();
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

test("reviews a desktop draft before confirming creation and linking", async ({ page }) => {
  await mockBackend(page);
  await page.addInitScript(() => localStorage.setItem("godex:web:locale", "en"));
  const sessionId = "playwright-session";
  const time = "2026-11-22T06:00:00Z";
  const action = "create_desktop_draft";
  await page.route(`**/api/sessions/${sessionId}`, (route) => route.fulfill({ json: {
    session_id: sessionId, locator: { channel: "web", key: sessionId }, messages: [], timeline: [],
    updated_at: time, running: false, turns: [{
      id: "desktop-setup", status: "completed", summary: "Prepare a desktop", started_at: time, updated_at: time,
      capabilities: {
        resource: `session://${sessionId}`, policy_version: "desktop-setup/v1", authorization: "unbound_desktop_session",
        call_limit: 1, calls_started: 1, state: "released", selected: [action],
        receipts: [{ action, status: "completed", ref: "draft-123",
          delivery: { kind: "desktop_create_draft", resource_id: sessionId, id: "draft-123" } }],
      },
    }],
  } }));
  await page.route("**/api/v1/work-context-drafts/draft-123", (route) => route.fulfill({ json: {
    id: "draft-123", session_id: sessionId,
    input: { title: "Orders desktop", goal: "Track order delivery", background: "", bind_session: true },
  } }));
  let confirmed = 0;
  await page.route("**/api/v1/work-context-drafts/draft-123/confirm", (route) => {
    expect(route.request().method()).toBe("POST");
    confirmed++;
    return route.fulfill({ json: { context: { id: "orders", title: "Orders desktop" }, link: { session_id: sessionId } } });
  });

  await page.goto(`/chat/web/${sessionId}`);
  await page.getByRole("button", { name: "Status", exact: true }).click();
  await page.getByRole("tab", { name: "Turns", exact: true }).click();
  await page.getByText("Task capabilities", { exact: true }).click();
  await page.getByRole("button", { name: "Review desktop draft", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Desktop draft" });
  await expect(dialog.getByText("Track order delivery", { exact: true })).toBeVisible();
  await expect(dialog.getByText("Confirming creates the desktop and links this conversation.")).toBeVisible();
  expect(confirmed).toBe(0);
  const confirm = dialog.getByRole("button", { name: "Confirm desktop creation", exact: true });
  await confirm.click();
  await expect(dialog.getByText("Desktop created and linked to this conversation.")).toBeVisible();
  await expect(confirm).toHaveCount(0);
  expect(confirmed).toBe(1);
});

test("reviews template changes before publishing", async ({ page }) => {
  await mockBackend(page);
  await page.addInitScript(() => localStorage.setItem("godex:web:locale", "en"));
  const sessionId = "playwright-session";
  const time = "2026-11-22T06:00:00Z";
  const action = "prepare_agent_template_draft";
  await page.route(`**/api/sessions/${sessionId}`, (route) => route.fulfill({ json: {
    session_id: sessionId, locator: { channel: "web", key: sessionId }, messages: [], timeline: [],
    updated_at: time, running: false, turns: [{
      id: "turn-template", status: "completed", summary: "Prepare a reviewer", started_at: time, updated_at: time,
      capabilities: {
        resource: "work_context://orders", policy_version: "desktop-actions/v2", authorization: "desktop_session_role",
        call_limit: 4, calls_started: 1, state: "released", selected: [action],
        receipts: [{ action, status: "completed", ref: "template-draft",
          delivery: { kind: "agent_template_draft", resource_id: "reviewer", id: "template-draft" } }],
      },
    }],
  } }));
  const before = { revision: "v1", template: { id: "reviewer", name: "Reviewer", persona: "General review" } };
  const proposed = { revision: "v2", template: { id: "reviewer", name: "Reviewer", persona: "Review the evidence" } };
  await page.route("**/api/agent-template-drafts/template-draft", (route) => route.fulfill({ json: { id: "template-draft", before, proposed } }));
  let published = 0;
  await page.route("**/api/agent-template-drafts/template-draft/approve", (route) => {
    expect(route.request().method()).toBe("POST");
    published++;
    return route.fulfill({ json: proposed });
  });
  await page.goto(`/chat/web/${sessionId}`);
  await page.getByRole("button", { name: "Status", exact: true }).click();
  await page.getByRole("tab", { name: "Turns", exact: true }).click();
  await page.getByText("Task capabilities", { exact: true }).click();
  await page.getByRole("button", { name: "Review Agent template draft", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Agent template draft" });
  await expect(dialog.getByText(/Current.*General review/)).toBeVisible();
  await expect(dialog.getByText(/Proposed.*Review the evidence/)).toBeVisible();
  expect(published).toBe(0);
  await dialog.getByRole("button", { name: "Publish Agent template", exact: true }).click();
  await expect(dialog.getByText("Template published for future sessions.")).toBeVisible();
  expect(published).toBe(1);
});

test("renders one complete delivery after the turn event and after refresh", async ({ page }) => {
  await mockBackend(page);
  const sessionId = "playwright-session";
  const turnId = "turn-delivery";
  const time = "2026-11-22T06:00:00Z";
  const tail = "This is the closing line.";
  const delivery = { id: turnId + ":delivery", text: "Orders API publishes to Queue. " + tail };
  const completed = {
    type: "turn_completed", session_id: sessionId, turn_id: turnId, timestamp: time,
    payload: { status: "completed", delivery },
  };
  const timeline = [{
    type: "assistant_message_completed", session_id: sessionId, turn_id: turnId, timestamp: time, payload: { text: tail },
  }];
  let saved = false;
  let finishStream!: () => void;
  const streamReady = new Promise<void>((resolve) => { finishStream = resolve; });
  await page.route(`**/api/sessions/${sessionId}`, (route) => route.fulfill({ json: {
    session_id: sessionId, locator: { channel: "web", key: sessionId }, updated_at: time,
    running: !saved, active_turn_id: saved ? undefined : turnId,
    messages: [
      { role: "user", content: [{ type: "text", text: "Explain the orders change." }] },
      { role: "assistant", content: [{ type: "text", text: tail }] },
    ],
    timeline,
    turns: [{
      id: turnId, status: saved ? "completed" : "running", started_at: time, updated_at: time, delivery: saved ? delivery : undefined,
    }],
  } }));
  await page.route(`**/api/sessions/${sessionId}/timeline?*`, (route) => route.fulfill({ json: timeline }));
  await page.route(`**/api/sessions/${sessionId}/events?*`, async (route) => {
    await streamReady;
    saved = true;
    return route.fulfill({ contentType: "text/event-stream", body: `data: ${JSON.stringify(completed)}\n\n` });
  });
  await page.goto(`/chat/web/${sessionId}`);
  await expect(page.getByText(tail, { exact: true })).toBeVisible();
  finishStream();
  await expect(page.getByText(delivery.text, { exact: true })).toHaveCount(1);
  await page.unroute(`**/api/sessions/${sessionId}/events?*`);
  await page.reload();
  await expect(page.getByText(delivery.text, { exact: true })).toHaveCount(1);
});
