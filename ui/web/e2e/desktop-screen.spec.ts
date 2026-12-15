import { test, expect } from "@playwright/test";
import { desktopRfb } from "./fixtures/desktopRfb";

// Run against an isolated Godex with forwarding allowed to the fixture's
// loopback port. Fail before opening the viewer if that port is already taken.
const BASE = process.env.GODEX_E2E_BASE_URL ?? "http://127.0.0.1:8799";
const TOKEN = process.env.GODEX_E2E_TOKEN ?? "m2-token";

const port = Number(process.env.GODEX_E2E_RFB_PORT || 5900);
const VNC_TARGET = `127.0.0.1:${port}`;
const inputs: string[] = [];
const fixture = desktopRfb(inputs);
const receivedInputs = () => [...inputs];

test.use({ baseURL: BASE, viewport: { width: 1440, height: 900 } });
test.skip(!process.env.GODEX_E2E_BASE_URL, "needs a running godex (GODEX_E2E_BASE_URL)");

test.beforeAll(async () => {
  await new Promise<void>((resolve, reject) => {
    fixture.once("error", reject);
    fixture.listen(port, "127.0.0.1", resolve);
  });
});
test.afterAll(() => { fixture.close(); });

test.beforeEach(async ({ page }) => {
  // Collect every WebSocket URL the page opens. Playwright's own event is used rather
  // than resource timing: a WS upgrade does not reliably appear in
  // performance.getEntriesByType("resource"), and this assertion is about WHICH
  // address the viewer used (center vs. node-proxy path).
  openedSockets.length = 0;
  page.on("websocket", (ws) => openedSockets.push(ws.url()));

  // Only the provider gate is stubbed (a fresh store has no provider, which blocks the
  // chat UI). Everything else — including the desktop VNC routes — is the real server.
  await page.route("**/api/providers**", (r) =>
    r.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        providers: [{ id: "e2e", name: "E2E", has_credential: true, token_present: false }],
      }),
    }),
  );
});

/** WebSocket URLs opened by the current test. */
const openedSockets: string[] = [];

/** Seed the stored credential before the SPA boots, then open the chat shell. */
async function openChat(page: import("@playwright/test").Page) {
  await page.goto("/chat");
  await page.evaluate(
    ({ token }) => {
      window.localStorage.clear();
      window.localStorage.setItem("godex:web:token", token);
      window.localStorage.setItem("godex:web:auth-mode", "web-token");
      // Pin the locale so the assertions below can match literal English copy.
      window.localStorage.setItem("godex:web:locale", "en");
    },
    { token: TOKEN },
  );
  await page.goto("/chat");
  await page.waitForSelector(".godex-sider", { timeout: 30_000 });
  await page.waitForTimeout(1500);
}

/** The dock tab that opens this panel. */
function screenTab(page: import("@playwright/test").Page) {
  return page.locator('.chat-v2-topbar-tab[aria-label="Screen"]').first();
}

test("fits one live screen in both layouts and only sends input when enabled", async ({ page }) => {
  await openChat(page);

  // The entry is its own dock tab (NOT nested inside Browser).
  await expect(screenTab(page)).toHaveCount(1);
  await screenTab(page).click();

  const panel = page.locator('[data-testid="desktop-view-panel"]');
  await expect(panel).toBeVisible({ timeout: 20_000 });

  // No password input anywhere, by design: the credential belongs to the node.
  await expect(panel.locator('input[type="password"]')).toHaveCount(0);

  await page.locator('[data-testid="desktop-view-start"]').click();

  // The connection state is shown for the whole session, so "live" is observable.
  await expect(page.locator('[data-testid="desktop-view-status"]')).toHaveText(/Screen connected/, {
    timeout: 45_000,
  });

  // A live connection must have painted pixels: a connected-but-blank surface would
  // prove nothing about the frame path.
  await expect.poll(() => page.evaluate(() => {
    const canvas = document.querySelector(
      '[data-testid="desktop-view-canvas"] canvas',
    ) as HTMLCanvasElement | null;
    return canvas?.getContext("2d")?.getImageData(0, 0, 1, 1).data[0];
  })).toBe(127);

  // The media socket is the CENTER's /api/desktop/vnc (terminated there), which is the
  // only address that can work: the node proxy path has no Hijack for a WS upgrade.
  const vncSockets = openedSockets.filter((url) => url.includes("/api/desktop/vnc"));
  expect(vncSockets.length).toBeGreaterThan(0);
  expect(vncSockets[0]).toContain("session=");
  expect(vncSockets[0]).toContain("node=");
  expect(openedSockets.some((url) => url.includes("/control/nodes/"))).toBe(false);

  // --- read-only, proven on the TARGET side ---
  // Before the burst the fixture must have received no input at all (a viewer only
  // sends SetPixelFormat / SetEncodings / FramebufferUpdateRequest to paint).
  expect(receivedInputs()).toEqual([]);

  const canvas = page.locator('[data-testid="desktop-view-canvas"] canvas');
  const box = await canvas.boundingBox();
  expect(box).not.toBeNull();
  const cx = Math.round(box!.x + box!.width / 2);
  const cy = Math.round(box!.y + box!.height / 2);

  // Exactly the events an interactive viewer would turn into RFB records.
  await page.mouse.move(cx - 20, cy - 20);
  await page.mouse.move(cx, cy, { steps: 5 });
  await page.mouse.down();
  await page.mouse.up();
  await page.mouse.click(cx, cy);
  await page.mouse.wheel(0, 120);
  await canvas.focus();
  await page.keyboard.press("Enter");
  await page.keyboard.type("readonly-probe");
  await page.waitForTimeout(200);

  // THE assertion: the target received nothing. KeyEvent/PointerEvent/ClientCutText
  // are the only input records an RFB client can send, and the fixture logs each one.
  expect(receivedInputs()).toEqual([]);

  const expand = page.getByTestId("desktop-view-expand");
  const control = page.getByTestId("desktop-view-control");
  await expand.click();
  await expect.poll(async () => (await canvas.boundingBox())!.height).toBeGreaterThan(800);
  const large = (await canvas.boundingBox())!;
  expect(large.width / large.height).toBeCloseTo(4 / 3, 2);
  await control.click();
  await expect(canvas).toBeFocused();
  await page.keyboard.type("a");
  await page.mouse.click(large.x + large.width * 0.507, large.y + large.height * 0.51);
  await expect.poll(receivedInputs).toEqual(expect.arrayContaining(["key:1:97", "key:0:97", "pointer:1:32:24"]));

  await expand.click();
  await expect.poll(async () => (await canvas.boundingBox())!.width).toBeCloseTo(box!.width, 0);
  expect(box!.width / box!.height).toBeCloseTo(4 / 3, 2);
  await expect(canvas).toBeFocused();
  await control.click();
  await expect(control).toHaveAttribute("aria-pressed", "false");
  await page.waitForTimeout(100);
  const before = receivedInputs();
  await page.mouse.click(cx, cy);
  await page.keyboard.type("b");
  await page.waitForTimeout(200);
  expect(receivedInputs()).toEqual(before);
  expect(openedSockets.filter((url) => url.includes("/api/desktop/vnc"))).toHaveLength(1);
  await expect(page.getByTestId("desktop-view-status")).toHaveText(/Screen connected/);
});

test("explains a machine that is not sharing its screen, instead of a stack trace", async ({ page }) => {
  await openChat(page);
  await screenTab(page).click();
  await expect(page.locator('[data-testid="desktop-view-panel"]')).toBeVisible({ timeout: 20_000 });

  // Stub ONLY the node status probe as "not listening": the state a user hits when no
  // VNC server is running. The panel must turn it into instructions.
  await page.route("**/api/desktop/vnc/status**", (r) =>
    r.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        target: VNC_TARGET,
        listening: false,
        configured: false,
        // The node reports its OWN OS; the panel must use it to pick the instruction.
        os: "darwin",
        hint: "Screen Sharing is off on the target machine",
      }),
    }),
  );

  await page.locator('[data-testid="desktop-view-start"]').click();

  const notice = page.locator('[data-testid="desktop-view-notice-not-listening"]');
  await expect(notice).toBeVisible({ timeout: 20_000 });
  // The actionable macOS path, not an error code.
  await expect(notice).toContainText("System Settings");
  await expect(notice).toContainText("Screen Sharing");

  // No session was minted for a machine that cannot serve one, and the target was
  // never even opened.
  expect(openedSockets.filter((url) => url.includes("/api/desktop/vnc"))).toHaveLength(0);
});

// The reported defect, end to end: a Linux node was told to open the macOS Sharing
// pane, which does not exist there, and that machine had no VNC server installed at all.
// This asserts the rendered text, so the platform branch is verified where the user sees
// it rather than only in the unit test on the decision function.
test("a Linux target is told to install a VNC server, not to open macOS settings", async ({ page }) => {
  await openChat(page);
  await screenTab(page).click();
  await expect(page.locator('[data-testid="desktop-view-panel"]')).toBeVisible({ timeout: 20_000 });

  await page.route("**/api/desktop/vnc/status**", (r) =>
    r.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        target: VNC_TARGET,
        listening: false,
        configured: false,
        os: "linux",
        hint: "No VNC server is listening on the target machine",
      }),
    }),
  );

  await page.locator('[data-testid="desktop-view-start"]').click();

  const notice = page.locator('[data-testid="desktop-view-notice-not-listening"]');
  await expect(notice).toBeVisible({ timeout: 20_000 });
  await expect(notice).toContainText(/x11vnc|krfb/);
  // THE regression: this pane does not exist on Linux.
  await expect(notice).not.toContainText("System Settings");

  expect(openedSockets.filter((url) => url.includes("/api/desktop/vnc"))).toHaveLength(0);
});

test("requires separate confirmation to allow forwarding and install X11 sharing", async ({ page }) => {
  await openChat(page);
  await screenTab(page).click();
  const rules = ["127.0.0.1:3306"];
  const target = "127.0.0.1:5900";
  let install = false;
  await page.route("**/api/config", async (route) => {
    if (route.request().method() === "PUT") {
      const values = route.request().postDataJSON().values;
      expect(values).toEqual({ "control.forward_allow": [...rules, target] });
      rules.push(target);
    }
    await route.fulfill({ json: { stored_values: { "control.forward_allow": rules }, fields: {} } });
  });
  await page.route("**/api/desktop/vnc/status", (route) =>
    route.fulfill({ json: { target, listening: false, configured: false, os: "linux",
      forward_allowed: rules.includes(target), setup: "install" } }),
  );
  await page.route("**/api/desktop/vnc/start", (route) => {
    install = route.request().postDataJSON().install;
    return route.fulfill({ status: 409, json: { error: "Package unavailable" } });
  });

  await page.getByTestId("desktop-view-start").click();
  await page.getByTestId("desktop-view-allow").click();
  expect(rules).toHaveLength(1);
  const confirm = page.locator(".ant-popconfirm:visible .ant-btn-primary");
  await confirm.click();
  await page.getByTestId("desktop-view-setup").click();
  expect(install).toBe(false);
  await confirm.click();
  await expect(page.getByTestId("desktop-view-panel")).toContainText("Package unavailable");
  expect(install).toBe(true);
  expect(openedSockets.filter((url) => url.includes("/api/desktop/vnc"))).toHaveLength(0);
});
