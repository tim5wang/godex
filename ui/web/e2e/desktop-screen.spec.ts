import { test, expect } from "@playwright/test";
import { spawn, type ChildProcess } from "node:child_process";
import { existsSync, readFileSync, rmSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

/**
 * 方案 C M2: the remote-screen dock panel, driven against a REAL godex process.
 *
 * WHAT THIS PROVES (and what it does not)
 *   1. The panel mints a session on /api/desktop/vnc/session and opens the media
 *      WebSocket on the CENTER's own /api/desktop/vnc — not through
 *      /control/nodes/{id}/proxy, which cannot carry a WS upgrade.
 *   2. A real RFB handshake completes and a framebuffer is painted, i.e. the canvas
 *      holds pixels rather than merely reporting "connected".
 *   3. READ-ONLY, proven SERVER-SIDE: the fixture RFB server records every input
 *      record it receives (key / pointer / client-cut-text). After hammering the
 *      canvas with the events an interactive viewer would send, that log is empty.
 *      This is stronger than asserting noVNC's `viewOnly` flag: it observes what the
 *      target machine actually received.
 *   4. The "not listening" branch is actionable AND platform-correct: the node reports
 *      its own `os`, and the panel names that platform's fix (macOS: System Settings →
 *      Sharing → Screen Sharing; Linux: install x11vnc/krfb). A macOS sentence used to
 *      be shown for every target, which on a KDE/X11 node named a pane that does not
 *      exist there. No session is minted either way.
 *
 * The fixture (`.godex/tmp/vnc-poc/bin/fake_rfb`, RFB 3.8 with security type None)
 * is spawned by this spec and killed afterwards, so the test needs no pre-running
 * server and cannot silently pass against a half-dead one. It is NOT a real macOS
 * Screen Sharing server: the password branch (GODEX_DESKTOP_VNC_PASSWORD) therefore
 * stays UNVERIFIED — see the task card.
 *
 * Run:
 *   GODEX_HOME=$(mktemp -d) GODEX_CONTROL_FORWARD_ALLOW=127.0.0.1:5900 \
 *     GODEX_WEB_TOKEN=m2-token .godex/tmp/vnc-poc/bin/godex serve --addr 127.0.0.1:8799 &
 *   cd ui/web && GODEX_E2E_BASE_URL=http://127.0.0.1:8799 GODEX_E2E_TOKEN=m2-token \
 *     npx playwright test desktop-screen --config playwright.real.config.ts
 */
const BASE = process.env.GODEX_E2E_BASE_URL ?? "http://127.0.0.1:8799";
const TOKEN = process.env.GODEX_E2E_TOKEN ?? "m2-token";

const VNC_TARGET = "127.0.0.1:5900";
// This spec is an ES module (the package is "type": "module"), so __dirname does not
// exist; derive it from the module URL instead.
const HERE = dirname(fileURLToPath(import.meta.url));
const FAKE_RFB_BIN = resolve(HERE, "../../../.godex/tmp/vnc-poc/bin/fake_rfb");
const INPUT_LOG = resolve(HERE, "../../../.godex/tmp/vnc-poc/m2/e2e-rfb-input.log");

test.use({ baseURL: BASE, viewport: { width: 1440, height: 900 } });

let fixture: ChildProcess | null = null;

/**
 * This spec needs a real godex process (GODEX_E2E_BASE_URL) and spawns its own RFB
 * fixture on 127.0.0.1:5900. Neither is available in the canned-fixture e2e run, so
 * skip there instead of failing for an environmental reason.
 */
test.skip(
  !process.env.GODEX_E2E_BASE_URL || !existsSync(FAKE_RFB_BIN),
  "needs a running godex (GODEX_E2E_BASE_URL) and the fake_rfb fixture",
);

test.beforeAll(async () => {
  if (!existsSync(FAKE_RFB_BIN)) {
    throw new Error(
      `missing RFB fixture at ${FAKE_RFB_BIN} — build it with:\n` +
        `  cd .godex/tmp/vnc-poc && go build -o bin/fake_rfb ./fake_rfb`,
    );
  }
  // The fixture truncates its input log on startup, so a stale log from a previous
  // run can never be mistaken for this run's evidence.
  fixture = spawn(FAKE_RFB_BIN, ["-addr", VNC_TARGET, "-input-log", INPUT_LOG], {
    stdio: ["ignore", "pipe", "pipe"],
  });
  fixture.stderr?.on("data", (d) => console.error(`[fake_rfb] ${d}`));
  await waitForPort(VNC_TARGET, 5000);
});

test.afterAll(() => {
  fixture?.kill("SIGTERM");
  fixture = null;
  if (process.env.GODEX_KEEP_RFB_LOG) return;
  try {
    if (existsSync(INPUT_LOG)) rmSync(INPUT_LOG);
  } catch {
    // Best effort: a leftover scratch file must not fail the suite.
  }
});

/** waitForPort resolves once something accepts TCP at host:port. */
async function waitForPort(hostPort: string, timeoutMs: number) {
  const { connect } = await import("node:net");
  const [host, port] = hostPort.split(":");
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    const ok = await new Promise<boolean>((done) => {
      const socket = connect(Number(port), host);
      socket.once("connect", () => {
        socket.destroy();
        done(true);
      });
      socket.once("error", () => {
        socket.destroy();
        done(false);
      });
    });
    if (ok) return;
    if (Date.now() > deadline) throw new Error(`fixture never listened on ${hostPort}`);
    await new Promise((r) => setTimeout(r, 100));
  }
}

/** Every input record the target machine received during this run. */
function receivedInputs(): string[] {
  if (!existsSync(INPUT_LOG)) return [];
  return readFileSync(INPUT_LOG, "utf8")
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
}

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

test("shows the target's screen and never sends input", async ({ page }) => {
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
  const painted = await page.evaluate(() => {
    const canvas = document.querySelector(
      '[data-testid="desktop-view-canvas"] canvas',
    ) as HTMLCanvasElement | null;
    if (!canvas) return { ok: false, reason: "no canvas" };
    const ctx = canvas.getContext("2d");
    if (!ctx) return { ok: false, reason: "no 2d context" };
    const data = ctx.getImageData(0, 0, canvas.width, canvas.height).data;
    let opaque = 0;
    for (let i = 3; i < data.length; i += 4) {
      if (data[i] !== 0) opaque += 1;
    }
    return { ok: opaque > 0, opaque, width: canvas.width, height: canvas.height };
  });
  expect(painted.ok, JSON.stringify(painted)).toBe(true);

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
  await canvas.dispatchEvent("wheel", { deltaY: 120, deltaX: 0 });
  await canvas.dispatchEvent("mousedown", { button: 0, buttons: 1 });
  await canvas.dispatchEvent("mouseup", { button: 0, buttons: 0 });
  await canvas.dispatchEvent("pointerdown", { button: 0, buttons: 1 });
  await canvas.dispatchEvent("pointerup", { button: 0, buttons: 0 });
  await canvas.dispatchEvent("keydown", { key: "a", code: "KeyA", keyCode: 65 });
  await canvas.dispatchEvent("keyup", { key: "a", code: "KeyA", keyCode: 65 });
  await page.keyboard.press("Enter");
  await page.keyboard.type("readonly-probe");
  await page.waitForTimeout(1500);

  // THE assertion: the target received nothing. KeyEvent/PointerEvent/ClientCutText
  // are the only input records an RFB client can send, and the fixture logs each one.
  expect(receivedInputs()).toEqual([]);

  // The session survived the attempts (a broken teardown would show up here).
  await expect(page.locator('[data-testid="desktop-view-status"]')).toHaveText(/Screen connected/);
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
  expect(receivedInputs()).toEqual([]);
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
