import { test, expect, type Page } from "@playwright/test";
import { mockBackend } from "./fixtures";

const NOTES = [
  {
    id: "note-1",
    title: "Alpha note",
    summary: "first summary",
    tags: ["alpha", "release"],
    content: "Alpha content body",
    path: "notes/alpha.md",
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-02T03:04:05Z",
  },
  {
    id: "note-2",
    title: "Beta note",
    summary: "second summary",
    tags: ["beta"],
    content: "Beta content body",
    path: "notes/beta.md",
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-03T03:04:05Z",
  },
  // A very long title, tag and summary: these must be truncated, not overflow the
  // 375px viewport.
  {
    id: "note-long",
    title: "A deliberately extremely long note title that would otherwise overflow a narrow phone viewport",
    summary: "a long summary that also has to be ellipsised instead of stretching the layout horizontally",
    tags: ["an-extremely-long-tag-value-that-must-not-overflow"],
    content: "Long content body",
    path: "notes/long.md",
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-04T03:04:05Z",
  },
  // Enough rows that reaching the detail card by scrolling is clearly not viable.
  ...Array.from({ length: 24 }, (_, index) => ({
    id: `filler-${index}`,
    title: `Filler note ${index}`,
    summary: "filler",
    tags: ["filler"],
    content: `Filler content ${index}`,
    path: `notes/filler-${index}.md`,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  })),
];

async function mockNotes(page: Page) {
  await mockBackend(page);
  // Registered after mockBackend so this handler wins (Playwright matches the
  // most recently added route first).
  await page.route("**/api/notes**", (route) => {
    const url = new URL(route.request().url());
    if (route.request().method() === "POST") {
      return route.fulfill({ json: NOTES[0] });
    }
    const query = (url.searchParams.get("q") ?? "").toLowerCase();
    const tag = url.searchParams.get("tag");
    const matched = NOTES.filter(
      (note) =>
        (!query || note.title.toLowerCase().includes(query) || note.content.toLowerCase().includes(query)) &&
        (!tag || note.tags.includes(tag)),
    );
    return route.fulfill({ json: matched });
  });
}

// The reported bug: on a phone the notes layout collapsed to one column, so the
// detail card sat below a long list and was unreachable. Narrow screens now show
// one pane at a time.
test("375px: selecting a note opens the detail pane without scrolling past the list", async ({ page }) => {
  await mockNotes(page);
  await page.setViewportSize({ width: 375, height: 812 });
  await page.goto("/notes");

  const list = page.locator(".notes-pane-list");
  const detail = page.locator(".notes-pane-detail");
  await expect(list).toBeVisible();
  await expect(detail).toBeHidden();

  await page.locator(".notes-list-item").first().click();
  await expect(detail).toBeVisible();
  await expect(list).toBeHidden();
  await expect(detail).toContainText("Alpha note");
  // No scrolling was needed to make the detail reachable.
  expect(await page.evaluate(() => window.scrollY)).toBe(0);

  // Switch to another note while staying in the detail pane.
  await page.getByRole("button", { name: "Back to note list" }).click();
  await expect(list).toBeVisible();
  await page.locator(".notes-list-item").nth(1).click();
  await expect(detail).toBeVisible();
  await expect(detail).toContainText("Beta note");

  // The back affordance returns to the list again.
  await page.getByRole("button", { name: "Back to note list" }).click();
  await expect(list).toBeVisible();
  await expect(detail).toBeHidden();
});

test("375px: search, tag filter, summary toggle and actions stay reachable without overflow", async ({ page }) => {
  await mockNotes(page);
  await page.setViewportSize({ width: 375, height: 812 });
  await page.goto("/notes");

  await expect(page.getByPlaceholder("Search notes")).toBeVisible();
  await expect(page.getByRole("button", { name: "Refresh" })).toBeVisible();
  await expect(page.getByLabel("Show summary")).toBeVisible();
  // Tag filter is reachable on a phone.
  await expect(page.locator(".notes-toolbar-row .ant-select")).toBeVisible();

  // Long title/tag/summary must be truncated, not stretch the page sideways.
  // (CSS ellipsis keeps the full string in the DOM text, so the row stays findable.)
  await page.getByLabel("Show summary").click();
  const longRow = page.locator(".notes-list-item").filter({ hasText: "extremely long note title" });
  await expect(longRow).toHaveCount(1);
  await expect(longRow).toBeVisible();

  // Nothing in the list pane may push the page wider than the viewport.
  const overflow = await page.evaluate(() => ({
    documentWidth: document.documentElement.scrollWidth,
    viewportWidth: window.innerWidth,
  }));
  expect(overflow.documentWidth).toBeLessThanOrEqual(overflow.viewportWidth);

  await page.locator(".notes-list-item").first().click();
  await expect(page.getByRole("button", { name: "Save note" })).toBeVisible();
  await expect(page.getByRole("button", { name: "New note" }).first()).toBeVisible();
  await expect(page.getByRole("button", { name: "Delete" })).toBeVisible();
  const detailOverflow = await page.evaluate(() => ({
    documentWidth: document.documentElement.scrollWidth,
    viewportWidth: window.innerWidth,
  }));
  expect(detailOverflow.documentWidth).toBeLessThanOrEqual(detailOverflow.viewportWidth);

  // New note also opens the detail pane (a fresh note is only editable there).
  await page.getByRole("button", { name: "New note" }).first().click();
  await expect(page.locator(".notes-pane-detail")).toBeVisible();
  await expect(page.locator(".notes-pane-list")).toBeHidden();
});

test("390px: detail pane is immediately visible after selection", async ({ page }) => {
  await mockNotes(page);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/notes");

  await page.locator(".notes-list-item").first().click();
  await expect(page.locator(".notes-pane-detail")).toBeVisible();
  await expect(page.locator(".notes-pane-list")).toBeHidden();
  await expect(page.locator(".notes-pane-detail")).toContainText("Alpha content body");
});

test("1440px: the two-column layout is unchanged", async ({ page }) => {
  await mockNotes(page);
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/notes");

  const list = page.locator(".notes-pane-list");
  const detail = page.locator(".notes-pane-detail");
  await expect(list).toBeVisible();
  await expect(detail).toBeVisible();

  // No back button on desktop: both panes are side by side.
  await expect(page.getByRole("button", { name: "Back to note list" })).toHaveCount(0);

  const listBox = await list.boundingBox();
  const detailBox = await detail.boundingBox();
  expect(listBox).not.toBeNull();
  expect(detailBox).not.toBeNull();
  if (listBox && detailBox) {
    // Left list is 260-360px wide, detail starts to its right.
    expect(listBox.width).toBeGreaterThanOrEqual(260);
    expect(listBox.width).toBeLessThanOrEqual(360);
    expect(detailBox.x).toBeGreaterThan(listBox.x + listBox.width - 1);
  }
});
