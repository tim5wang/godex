import { expect, test } from "@playwright/test";
import { mockBackend } from "./fixtures";

test("opens global memory separately from the personal memory board", async ({ page }) => {
  await mockBackend(page);
  let globalRequests = 0;
  await page.route("**/api/memory/legacy?*", (route) => {
    globalRequests++;
    return route.fulfill({
      json: [{ id: "global-note", title: "Instance runbook", summary: "Setup notes", content: "Setup details", type: "project" }],
    });
  });

  await page.goto("/memory");
  const globalButton = page.getByRole("button", { name: /(全局记忆|Global memory)$/ });
  await expect(globalButton).toBeVisible();
  await expect(page.getByText(/^(个人长期记忆|Personal memory)$/).first()).toBeVisible();
  await expect(page.getByText("Instance runbook")).toHaveCount(0);
  expect(globalRequests).toBe(0);

  await globalButton.click();
  await expect(page).toHaveURL(/\/memory\?scope=global$/);
  await expect(page.getByRole("dialog", { name: /^(全局记忆（1 条）|Global memory \(1\))$/ })).toBeVisible();
  await expect(page.getByText("Instance runbook")).toBeVisible();

  await page.reload();
  await expect(page.getByText("Instance runbook")).toBeVisible();
});
