import { expect, test } from "@playwright/test";
import type { DurableSubagentJob } from "../src/lib/typesAgent";
import { mockBackend } from "./fixtures";

test("revokes a durable job action from its inspector", async ({ page }) => {
  await mockBackend(page);
  await page.addInitScript(() => localStorage.setItem("godex:web:locale", "en"));
  const sessionId = "playwright-session";
  const jobId = "job-review";
  const timestamp = "2026-11-22T07:00:00Z";
  let job: DurableSubagentJob = {
    job_id: jobId,
    status: "running",
    display_title: "Review project evidence",
    created_at: timestamp,
    updated_at: timestamp,
    task_capabilities: {
      resource: `job://${jobId}`,
      policy_version: "job-workspace-read/v1",
      authorization: "job_tool_policy",
      call_limit: 4,
      calls_started: 1,
      state: "open",
      allowed: ["read_file"],
      active: ["read_file"],
      last_approval_wait: { tool: "bash", action: "exec", request_id: "approval-job-456" },
      receipts: [{ action: "read_file", status: "completed" }],
    },
  };
  const base = `**/api/sessions/${sessionId}/subagents`;
  await page.route(base, (route) => route.fulfill({ json: [job] }));
  let revocations = 0;
  await page.route(`${base}/${jobId}/capabilities/read_file/revoke`, (route) => {
    expect(route.request().method()).toBe("POST");
    revocations++;
    job = { ...job, task_capabilities: { ...job.task_capabilities!, active: [], revoked_actions: ["read_file"] } };
    return route.fulfill({ json: job });
  });

  await page.goto(`/chat/web/${sessionId}`);
  await page.getByRole("button", { name: "Status", exact: true }).click();
  await page.getByRole("tab", { name: /^(Runs|运行)/ }).click();
  const section = page.locator(".subagent-inspector-item details.turn-capabilities");
  await section.getByText("Task capabilities", { exact: true }).click();
  await expect(section.locator("summary")).toContainText("1 / 4 calls used");
  await section.getByRole("button", { name: "Revoke Read file", exact: true }).click();
  await expect(page.getByText("Revoke Read file for this job?", { exact: true })).toBeVisible();
  await page.locator(".ant-popconfirm").getByRole("button", { name: "Revoke action", exact: true }).click();
  await expect(section.getByText("Revoked actions", { exact: true })).toBeVisible();
  await expect(section.getByRole("button", { name: "Revoke Read file", exact: true })).toHaveCount(0);
  await expect(section.getByText("Completed", { exact: true })).toBeVisible();
  await expect(section.getByText("bash · exec · approval-job-456", { exact: true })).toBeVisible();
  await expect(section.locator("summary")).toContainText("1 / 4 calls used");
  expect(revocations).toBe(1);
});
