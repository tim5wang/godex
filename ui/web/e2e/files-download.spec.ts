import { test, expect, type Page } from "@playwright/test";
import { mockBackend } from "./fixtures";

/**
 * Real browser, mocked HTTP: this is the only test that proves the DOWNLOAD MENU ITEM
 * actually appears on both Files surfaces and that clicking it saves a file. The unit
 * tests cover the URL/filename/failure logic; the Go tests cover the route.
 *
 * Two harness details, both learned from failing runs:
 *
 * 1. FileTree renders a plain antd <Menu> inside a positioned div (not a Dropdown), and
 *    the app's own nav is a <Menu> too. So items are matched by ROLE but scoped to the
 *    tree container — an unscoped /folder|文件夹/ matched the sidebar's "Files" entry.
 * 2. Headless Chromium still exposes showSaveFilePicker, but it has no native save
 *    dialog: it aborts, and the production code correctly treats an aborted picker as a
 *    user cancellation. That path cannot be exercised headlessly, so the tests below
 *    remove the API to drive the documented object-URL fallback deterministically.
 */

const FILE_LIST = {
  items: [
    { name: "report.csv", path: "report.csv", isDir: false },
    { name: "docs", path: "docs", isDir: true },
  ],
};

/** Menu item inside the file tree's context menu, never the app nav. */
const contextMenuItems = (page: Page) =>
  page.locator(".files-tree").getByRole("menuitem");

const downloadItem = (page: Page) =>
  contextMenuItems(page).filter({ hasText: /Download|下载/ }).first();

async function mockDownload(page: Page) {
  await page.route("**/files/list?*", (route) => route.fulfill({ json: FILE_LIST }));
  await page.route("**/files/download?*", (route) =>
    route.fulfill({
      status: 200,
      headers: {
        "Content-Type": "text/csv",
        // The exact header shape Go's mime.FormatMediaType emits for a Chinese name.
        "Content-Disposition": "attachment; filename*=utf-8''%E6%8A%A5%E5%91%8A%20%E6%95%B0%E6%8D%AE.csv",
      },
      body: "a,b\n1,2\n",
    }),
  );
}

test.beforeEach(async ({ page }) => {
  // Force the object-URL fallback; see the header note about headless pickers.
  await page.addInitScript(() => {
    delete (window as unknown as Record<string, unknown>).showSaveFilePicker;
  });
  await mockBackend(page);
  await mockDownload(page);
});

test("the Files page context menu downloads a file and keeps the server's filename", async ({ page }) => {
  await page.goto("/files");
  const row = page.locator(".ant-tree-title").getByText("report.csv", { exact: true });
  await expect(row).toBeVisible();
  await row.click({ button: "right" });

  const item = downloadItem(page);
  await expect(item).toBeVisible();
  // Enabled for a file: the folder label is different, so this also proves the menu
  // branches on isLeaf rather than always showing one label.
  await expect(item).not.toHaveClass(/ant-menu-item-disabled/);

  const [download] = await Promise.all([page.waitForEvent("download"), item.click()]);
  // The Chinese name from Content-Disposition must survive: not the raw URL segment, and
  // not a mangled string.
  expect(download.suggestedFilename()).toBe("报告 数据.csv");

  const stream = await download.createReadStream();
  const chunks: Buffer[] = [];
  for await (const chunk of stream) chunks.push(chunk as Buffer);
  expect(Buffer.concat(chunks).toString()).toBe("a,b\n1,2\n");
});

test("a folder cannot be downloaded and the menu says so instead of failing later", async ({ page }) => {
  await page.goto("/files");
  const folder = page.locator(".ant-tree-title").getByText("docs", { exact: true });
  await expect(folder).toBeVisible();
  await folder.click({ button: "right" });

  // Match the DOWNLOAD item, not "New folder": both contain the word "folder", which
  // is exactly what the previous selector picked up.
  const item = downloadItem(page);
  await expect(item).toBeVisible();
  await expect(item).toContainText(/folder|文件夹/i);
  // Disabled, not hidden: a hidden entry reads as a missing feature.
  await expect(item).toHaveClass(/ant-menu-item-disabled/);
});

test("the dock's file tree offers the same download entry", async ({ page }) => {
  // The dock and the Files app share FileTree, so this asserts the second entry point
  // really renders the item rather than trusting that "one component" implies both.
  // The dock lives on /chat behind the "Files" tab; the tab click TOGGLES, so read the
  // panel's state first and only click when it is not already open (same rule as
  // acceptance.spec.ts's openDock — clicking an active tab would collapse it).
  await page.goto("/chat");
  await page.waitForSelector(".godex-sider", { timeout: 10_000 });
  const panel = page.locator(".chat-v2-right").first();
  if ((await panel.getAttribute("data-active-tab")) !== "files" || (await panel.getAttribute("data-collapsed")) !== "false") {
    await page.locator('.chat-v2-topbar-tab[aria-label="Files"]').click();
  }
  await expect(panel).toHaveAttribute("data-active-tab", "files");
  await expect(panel).toHaveAttribute("data-collapsed", "false");

  const row = page.locator(".ant-tree-title").getByText("report.csv", { exact: true });
  await expect(row).toBeVisible({ timeout: 10_000 });
  await row.click({ button: "right" });
  await expect(downloadItem(page)).toBeVisible();
  await expect(downloadItem(page)).not.toHaveClass(/ant-menu-item-disabled/);
});

test("a failed download reports the specific reason, not a generic error", async ({ page }) => {
  // The relay's own failure body: this must read as "node offline", not "download failed".
  await page.route("**/files/download?*", (route) =>
    route.fulfill({ status: 503, json: { error: "node offline", kind: "node_offline" } }),
  );
  await page.goto("/files");
  const row = page.locator(".ant-tree-title").getByText("report.csv", { exact: true });
  await row.click({ button: "right" });
  await downloadItem(page).click();

  await expect(page.locator(".ant-message")).toContainText(/offline|离线/i);
});
