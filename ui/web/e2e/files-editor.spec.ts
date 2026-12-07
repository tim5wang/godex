import { test, expect } from "@playwright/test";
import { mockBackend } from "./fixtures";

// Mocked HTTP, real React/CodeMirror/Chromium: no running Go backend required.
test.beforeEach(async ({ page }) => {
  await mockBackend(page);
  await page.route("**/api/git/status?*", (route) => route.fulfill({ json: {
    repo: true, branch: "test", files: [{ path: "Makefile", index: " ", worktree: "M" }],
  } }));
  await page.route("**/api/git/diff?*", (route) => route.fulfill({ json: {
    repo: true, diff: "@@ -1 +1 @@\n-old target\n+ui-web:\n",
  } }));
});

test("cold Files page reads a tree file using asynchronous workspace metadata", async ({ page }) => {
  // A delayed meta response makes the first render's empty workspace explicit.
  await page.route("**/api/meta", async (route) => {
    await new Promise((resolve) => setTimeout(resolve, 150));
    await route.fulfill({ json: { workspace_dir: "/tmp/godex-playwright", auth_required: false } });
  });
  await page.goto("/files");
  await page.locator(".ant-tree-title").getByText("SPEC.md", { exact: true }).click();
  // SPEC.md is Markdown, which now opens RENDERED by default (defaultViewMode).
  await expect(page.getByTestId("files-page-markdown-preview")).toContainText("Mock SPEC content for Playwright");
  await expect(page.getByPlaceholder("Workspace path...")).toHaveValue("/tmp/godex-playwright");
});

test("selecting a tree file after a Git change returns to the editor, including the same file", async ({ page }) => {
  await page.goto("/files");
  // Set an explicit workspace to isolate view selection from the cold-load bug.
  await page.getByPlaceholder("Workspace path...").fill("/tmp/explicit-workspace");
  await page.getByRole("button", { name: "Switch", exact: true }).click();
  await expect(page.getByPlaceholder("Workspace path...")).toHaveValue("/tmp/explicit-workspace");
  await page.getByTestId("files-page-sidebar-mode").getByText(/Changes|变更/).click();
  await page.getByTestId("files-git-changes").getByText("Makefile", { exact: true }).click();
  await expect(page.getByTestId("files-git-diff")).toBeVisible();
  await page.getByTestId("files-page-sidebar-mode").getByText(/File tree|文件树/).click();
  await page.locator(".ant-tree-title").getByText("Makefile", { exact: true }).click();
  await expect(page.locator(".cm-content")).toContainText("pnpm --dir ui/web run dev");
  await page.locator(".ant-tree-title").getByText("SPEC.md", { exact: true }).click();
  await expect(page.getByTestId("files-page-markdown-preview")).toContainText("Mock SPEC content for Playwright");
  await expect(page.getByPlaceholder("Workspace path...")).toHaveValue("/tmp/explicit-workspace");
});

test("open files become tabs: switching keeps each buffer, closing a dirty tab confirms", async ({ page }) => {
  // Multi-tab replaces the old "prompt before switching files" model: every open file
  // owns its buffer, so looking at another file can no longer lose edits. The confirm
  // moved to CLOSING a dirty tab, which is the point where edits are actually lost.
  //
  // The shared fixture list only carries SPEC.md/Makefile/ui, so this test supplies its
  // own list: it needs two NON-markdown files (Markdown opens as a preview, not a buffer
  // in the editor) to prove per-tab buffers and the dirty-close confirm.
  await page.route("**/api/files/list?*", (route) =>
    route.fulfill({ json: { items: [
      { name: "Makefile", path: "Makefile", isDir: false },
      { name: "main.go", path: "main.go", isDir: false },
      { name: "Makefile.bak", path: "Makefile.bak", isDir: false },
    ] } }),
  );
  await page.route("**/api/files/read?*", (route) => {
    const path = new URL(route.request().url()).searchParams.get("path") || "";
    const content = path === "main.go" ? "package main\n\nfunc main() {}\n" : "ui-web:\n\tpnpm --dir ui/web run dev\n";
    return route.fulfill({ json: { path, content, size: content.length } });
  });
  await page.goto("/files");
  await page.locator(".ant-tree-title").getByText("Makefile", { exact: true }).click();
  await expect(page.locator(".cm-content")).toContainText("pnpm --dir ui/web run dev");

  // Edit the first tab, then open a second one — NO save/discard prompt appears.
  await page.locator(".cm-content").press("ControlOrMeta+End");
  await page.keyboard.type("EDITED-ONE");
  await expect(page.locator(".cm-content")).toContainText("EDITED-ONE");
  const tabs = page.getByTestId("files-page-tabs");
  await expect(tabs).toBeVisible();

  await page.locator(".ant-tree-title").getByText("main.go", { exact: true }).click();
  // No modal: the edit is parked in the Makefile tab instead of being put at risk.
  await expect(page.getByRole("button", { name: "Cancel", exact: true })).toHaveCount(0);
  await expect(page.getByTestId("files-tab-Makefile")).toBeVisible();
  await expect(page.getByTestId("files-tab-main.go")).toBeVisible();
  await expect(page.locator(".cm-content")).toContainText("package main");

  // Switching back restores the edit verbatim, and the tab still reports dirty.
  await page.getByTestId("files-tab-Makefile").click();
  await expect(page.locator(".cm-content")).toContainText("EDITED-ONE");
  await expect(page.getByTestId("files-tab-Makefile").locator("[aria-label='unsaved']")).toBeVisible();

  // Closing the dirty tab asks first; cancelling keeps it open with its buffer.
  // NB: antd keeps destroyed modal shells in the DOM, so match the VISIBLE one —
  // a bare getByText().first() resolves to an old hidden title and fails.
  await page.getByTestId("files-tab-close-Makefile").click();
  await expect(page.locator(".ant-modal-confirm-title:visible")).toBeVisible();
  await page.getByRole("button", { name: /Cancel|取消/ }).click();
  await expect(page.getByTestId("files-tab-Makefile")).toBeVisible();

  // Confirming drops it, and the remaining tab becomes active.
  // Scope to the VISIBLE confirm box: antd leaves destroyed modal shells in the DOM, so
  // an unscoped button lookup picks a hidden old dialog instead of this one.
  await page.getByTestId("files-tab-close-Makefile").click();
  await page.locator(".ant-modal-confirm:visible .ant-btn-dangerous").click();
  await expect(page.getByTestId("files-tab-Makefile")).toHaveCount(0);
  await expect(page.getByTestId("files-tab-main.go")).toHaveAttribute("data-active", "true");

  // "Close all" now lives in a tab's CONTEXT MENU, not as a strip button: the strip is
  // the scarcest horizontal space here, and a permanent button competed with the names.
  await page.getByTestId("files-tab-main.go").click({ button: "right" });
  await page.getByRole("menuitem", { name: /Close all|全部关闭/ }).click();
  await expect(page.getByTestId("files-page-tabs")).toHaveCount(0);
  await expect(page.getByText(/Select a file from the tree/i)).toBeVisible();
});

test("markdown opens rendered, and source is one click away", async ({ page }) => {
  // The default for a .md file is the rendered preview: opening raw "# Heading" markers
  // and requiring a toggle every time is the wrong default for a document.
  await page.goto("/files");
  await page.locator(".ant-tree-title").getByText("SPEC.md", { exact: true }).click();
  const preview = page.getByTestId("files-page-markdown-preview");
  await expect(preview).toBeVisible();
  // Rendered, not raw: the heading must be an <h1>, and no literal "# " marker remains.
  await expect(preview.locator("h1")).toContainText("GoDex Web UI");
  await expect(preview).not.toContainText("# GoDex Web UI");
  // The CodeMirror source editor is NOT mounted while previewing.
  await expect(page.locator(".cm-content")).toHaveCount(0);

  // Source is one click away.
  await page.getByTestId("files-page-markdown-mode").getByText(/Source|源码/).click();
  await expect(page.locator(".cm-content")).toContainText("# GoDex Web UI");
  await expect(preview).toHaveCount(0);

  // A non-markdown file has no preview/source toggle — it just opens in the editor.
  await page.locator(".ant-tree-title").getByText("Makefile", { exact: true }).click();
  await expect(page.getByTestId("files-page-markdown-mode")).toHaveCount(0);
  await expect(page.locator(".cm-content")).toContainText("pnpm --dir ui/web run dev");
});

test("tree reselection preserves a dirty buffer in its tab", async ({ page }) => {
  await page.goto("/files");
  await page.locator(".ant-tree-title").getByText("SPEC.md", { exact: true }).click();
  // SPEC.md opens as a rendered preview; switch to source to edit it.
  await page.getByTestId("files-page-markdown-mode").getByText(/Source|源码/).click();
  await expect(page.locator(".cm-content")).toContainText("Mock SPEC content");
  await page.locator(".cm-content").press("ControlOrMeta+End");
  await page.keyboard.type("UNSAVED");
  await expect(page.getByText("Unsaved", { exact: true })).toBeVisible();
  // Clicking the already selected node can deselect it in DirectoryTree;
  // the second click selects it again. Neither may reset the buffer.
  await page.locator(".ant-tree-title").getByText("SPEC.md", { exact: true }).click();
  await page.locator(".ant-tree-title").getByText("SPEC.md", { exact: true }).click();
  await expect(page.locator(".cm-content")).toContainText("UNSAVED");
  await expect(page.getByText("Unsaved", { exact: true })).toBeVisible();
  // Opening another file must not disturb it either.
  await page.locator(".ant-tree-title").getByText("Makefile", { exact: true }).click();
  await expect(page.getByTestId("files-tab-SPEC.md").locator("[aria-label='unsaved']")).toBeVisible();
  await page.getByTestId("files-tab-SPEC.md").click();
  await expect(page.locator(".cm-content")).toContainText("UNSAVED");
});

test("chat Files dock shares Makefile highlighting and indentation folding", async ({ page }) => {
  await page.goto("/chat");
  const panel = page.locator(".chat-v2-right").first();
  if (await panel.getAttribute("data-active-tab") !== "files" || await panel.getAttribute("data-collapsed") !== "false") {
    await page.locator('.chat-v2-topbar-tab[aria-label="Files"]').click();
  }
  await page.getByTestId("files-panel-tree").getByText("Makefile", { exact: true }).click();
  await expect(panel.locator(".cm-content")).toContainText("pnpm --dir ui/web run dev");
  await expect(panel.getByTestId("code-editor-language")).toHaveAttribute("data-language", "makefile");
  await panel.getByTestId("code-editor-fold-all").click();
  await expect(panel.locator(".cm-foldPlaceholder")).toHaveCount(1);
  await panel.getByTestId("code-editor-unfold-all").click();
  await expect(panel.locator(".cm-foldPlaceholder")).toHaveCount(0);
});

test("Files restores the selected file and unsaved buffer after leaving the app", async ({ page }) => {
  await page.goto("/files");
  await page.locator(".ant-tree-title").getByText("SPEC.md", { exact: true }).click();
  // SPEC.md opens as a rendered preview; switch to source to edit it.
  await page.getByTestId("files-page-markdown-mode").getByText(/Source|源码/).click();
  await expect(page.locator(".cm-content")).toContainText("Mock SPEC content");
  await page.locator(".cm-content").press("ControlOrMeta+End");
  await page.keyboard.type("NAVIGATION DRAFT");
  await page.getByRole("menuitem", { name: /Notes/ }).click();
  await expect(page).toHaveURL(/\/notes/);
  await page.getByRole("menuitem", { name: /Files/ }).click();
  // The per-tab view mode is restored too, so the draft comes back VISIBLE in source
  // mode instead of being hidden behind a preview toggle.
  await expect(page.locator(".cm-content")).toContainText("NAVIGATION DRAFT");
  await expect(page.getByText("Unsaved", { exact: true })).toBeVisible();
  await expect(page.locator('.ant-tree-node-selected')).toContainText("SPEC.md");
});

test("each workspace restores its own selected file and explicit root across navigation", async ({ page }) => {
  await page.goto("/files");
  await page.locator(".ant-tree-title").getByText("SPEC.md", { exact: true }).click();
  await expect(page.getByTestId("files-page-markdown-preview")).toContainText("Mock SPEC content");
  await page.getByPlaceholder("Workspace path...").fill("/tmp/project-b");
  await page.getByRole("button", { name: "Switch", exact: true }).click();
  // Switching workspace swaps the whole tree/editor: the previous workspace's tab
  // strip must not leak into this one.
  await expect(page.getByTestId("files-page-tabs")).toHaveCount(0);
  await page.locator(".ant-tree-title").getByText("Makefile", { exact: true }).click();
  await expect(page.locator(".cm-content")).toContainText("pnpm --dir ui/web run dev");
  await page.getByRole("menuitem", { name: /Notes/ }).click();
  await page.getByRole("menuitem", { name: /Files/ }).click();
  await expect(page.getByPlaceholder("Workspace path...")).toHaveValue("/tmp/project-b");
  await expect(page.locator(".cm-content")).toContainText("pnpm --dir ui/web run dev");
  await page.getByPlaceholder("Workspace path...").fill("/tmp/godex-playwright");
  await page.getByRole("button", { name: "Switch", exact: true }).click();
  await expect(page.getByTestId("files-page-markdown-preview")).toContainText("Mock SPEC content");
  await expect(page.locator('.ant-tree-node-selected')).toContainText("SPEC.md");
});

test("files tree has no expand caret and still expands on row click", async ({ page }) => {
  // Regression guard for two deliberate UI decisions:
  //  - the expand/collapse caret is gone (FolderOpen/FolderOutlined already show the
  //    open/closed state), which also removed the empty 24px switcher box in front of
  //    every FILE row;
  //  - indentation is 14px per level instead of antd's 24px, so deep trees stay narrow.
  // If the caret ever comes back, `switcherIcon` in FileTree.tsx stopped returning false.
  await page.route("**/api/files/list?*", (route) => {
    const dir = new URL(route.request().url()).searchParams.get("dir");
    return route.fulfill({ json: { items: dir === "."
      ? [{ name: "src", path: "src", isDir: true }, { name: "top.ts", path: "top.ts" }]
      : [{ name: "nested.go", path: "src/nested.go" }],
    } });
  });
  await page.goto("/files");
  const tree = page.locator(".files-tree");
  await tree.locator(".ant-tree-title").getByText("src", { exact: true }).waitFor();

  // No caret glyph anywhere, and the switcher span is not displayed.
  await expect(tree.locator(".ant-tree-switcher-icon")).toHaveCount(0);
  const switcher = tree.locator(".ant-tree-switcher").first();
  await expect(switcher).toBeHidden();

  // A file row starts at the same x as a folder row — no leftover switcher gutter.
  const folderIcon = tree.locator("div.ant-tree-treenode", { hasText: "src" }).locator(".ant-tree-iconEle");
  const fileIcon = tree.locator("div.ant-tree-treenode", { hasText: "top.ts" }).locator(".ant-tree-iconEle");
  const [folderBox, fileBox] = await Promise.all([folderIcon.boundingBox(), fileIcon.boundingBox()]);
  expect(Math.round(folderBox!.x)).toBe(Math.round(fileBox!.x));

  // Clicking the folder row itself still expands it (expandAction defaults to click).
  await tree.locator(".ant-tree-title").getByText("src", { exact: true }).click();
  const nested = tree.locator(".ant-tree-title").getByText("nested.go", { exact: true });
  await expect(nested).toBeVisible();
  await expect(tree.locator(".anticon-folder-open")).toHaveCount(1);

  // One level of indent = 14px (antd's default would be 24px).
  // NB: the indent unit is an EMPTY aria-hidden spacer with zero height, so
  // toBeVisible() reports it hidden — assert its computed width instead of visibility.
  const indentWidth = await tree
    .locator("div.ant-tree-treenode", { hasText: "nested.go" })
    .locator(".ant-tree-indent-unit")
    .first()
    .evaluate((el) => getComputedStyle(el).width);
  expect(indentWidth).toBe("14px");

  // And it actually shifts the child: its icon sits one 14px indent right of the parent's.
  const nestedIcon = tree
    .locator("div.ant-tree-treenode", { hasText: "nested.go" })
    .locator(".ant-tree-iconEle");
  const [parentBox, nestedBox] = await Promise.all([folderIcon.boundingBox(), nestedIcon.boundingBox()]);
  expect(Math.round(nestedBox!.x - parentBox!.x)).toBe(14);
});

test("a long file name stays on the icon's line and truncates instead of wrapping", async ({ page }) => {
  // Regression guard: antd v6 leaves .ant-tree-title at white-space: normal, so a long
  // name with no break opportunity was pushed onto a second line while its icon stayed
  // alone on the first — reported as "the icon and the name are on separate lines".
  const longName = "notes_memory_linking_2026_08_10_beyond_the_panel_width";
  await page.route("**/api/files/list?*", (route) =>
    route.fulfill({ json: { items: [
      { name: "memory", path: "memory", isDir: true },
      { name: longName, path: longName },
      { name: "MEMORY.md", path: "MEMORY.md" },
    ] } }),
  );
  await page.goto("/files");
  const tree = page.locator(".files-tree");
  await tree.locator(".ant-tree-title").getByText("MEMORY.md", { exact: true }).waitFor();
  // Force the narrow sidebar from the report so the long name cannot fit.
  await page.addStyleTag({ content: ".files-tree { width: 190px !important; }" });
  await page.waitForTimeout(200);

  const row = tree.locator("div.ant-tree-treenode", { hasText: longName });
  const measured = await row.evaluate((r) => {
    const icon = r.querySelector(".ant-tree-iconEle") as HTMLElement;
    const title = r.querySelector(".ant-tree-title") as HTMLElement;
    const box = r.getBoundingClientRect();
    const tr = title.getBoundingClientRect();
    const ir = icon.getBoundingClientRect();
    return {
      titleLines: title.getClientRects().length,
      sameTopAsIcon: Math.round(ir.top) === Math.round(tr.top),
      truncated: title.scrollWidth > title.clientWidth + 1,
      textOverflow: getComputedStyle(title).textOverflow,
      rowHeight: Math.round(box.height),
      fitsInRow: tr.right <= box.right + 1,
    };
  });

  expect(measured.titleLines).toBe(1);           // one line, not wrapped
  expect(measured.sameTopAsIcon).toBe(true);      // icon and name share the line
  expect(measured.truncated).toBe(true);          // the overlong name is clipped
  expect(measured.textOverflow).toBe("ellipsis"); // …with an ellipsis
  expect(measured.fitsInRow).toBe(true);          // and does not spill out
  expect(measured.rowHeight).toBe(24);            // row height unchanged

  // A short name that fits must NOT be clipped.
  // NB: an exact text match is required here — `hasText: "memory"` is a substring
  // match and also hits "notes_memory_…" and "MEMORY.md" (strict-mode violation).
  const shortClipped = await tree
    .locator(".ant-tree-title")
    .filter({ hasText: /^memory$/ })
    .evaluate((t) => t.scrollWidth > t.clientWidth + 1);
  expect(shortClipped).toBe(false);
});

test("returning to Files expands the restored file's ancestor folders", async ({ page }) => {
  await page.route("**/api/files/list?*", (route) => {
    const dir = new URL(route.request().url()).searchParams.get("dir");
    return route.fulfill({ json: { items: dir === "."
      ? [{ name: "src", path: "src", isDir: true }]
      : [{ name: "nested.go", path: "src/nested.go", isDir: false }],
    } });
  });
  await page.goto("/files");
  await page.locator(".ant-tree-title").getByText("src", { exact: true }).click();
  await page.locator(".ant-tree-title").getByText("nested.go", { exact: true }).click();
  await expect(page.locator(".cm-content")).toContainText("Mock SPEC content");
  await page.getByRole("menuitem", { name: /Notes/ }).click();
  await page.getByRole("menuitem", { name: /Files/ }).click();
  await expect(page.locator(".cm-content")).toContainText("Mock SPEC content");
  await expect(page.locator('.ant-tree-node-selected')).toContainText("nested.go");
});

test("Files restores Git view, baseline and changes sidebar after navigation", async ({ page }) => {
  await page.goto("/files");
  await page.getByTestId("files-page-sidebar-mode").getByText(/Changes|变更/).click();
  await page.getByTestId("files-git-changes").getByText("Makefile", { exact: true }).click();
  await expect(page.getByTestId("files-git-diff")).toBeVisible();
  await page.getByTestId("files-git-diff-base").selectOption("worktree");
  await page.getByRole("menuitem", { name: /Notes/ }).click();
  await page.getByRole("menuitem", { name: /Files/ }).click();
  await expect(page.getByTestId("files-git-diff")).toBeVisible();
  await expect(page.getByTestId("files-git-diff-base")).toHaveValue("worktree");
  await expect(page.getByTestId("files-git-changes")).toBeVisible();
});

test("chat Files dock restores its file and unsaved buffer after leaving Chat", async ({ page }) => {
  await page.goto("/chat");
  const panel = page.locator(".chat-v2-right").first();
  const openFiles = async () => {
    if (await panel.getAttribute("data-active-tab") !== "files" || await panel.getAttribute("data-collapsed") !== "false") {
      await page.locator('.chat-v2-topbar-tab[aria-label="Files"]').click();
    }
  };
  await openFiles();
  await page.getByTestId("files-panel-tree").getByText("Makefile", { exact: true }).click();
  await expect(panel.locator(".cm-content")).toContainText("pnpm --dir ui/web run dev");
  await panel.locator(".cm-content").press("ControlOrMeta+End");
  await page.keyboard.type("DOCK DRAFT");
  await page.getByRole("menuitem", { name: /Notes/ }).click();
  await page.getByRole("menuitem", { name: /Chat/ }).click();
  await openFiles();
  await expect(panel.getByTestId("files-panel-preview-path")).toContainText("Makefile");
  await expect(panel.locator(".cm-content")).toContainText("DOCK DRAFT");
});

for (const [path, language, content, canFold] of [
  ["go.mod", "gomod", "module example.com/test\n\nrequire (\n\texample.com/lib v1.0.0 // indirect\n)\n", true],
  [".env", "shell", '# settings\nexport PORT=8080\nNAME="test"\n', false],
  ["Makefile", "makefile", '# build\nall:\n\techo "$(TARGET)"\n', true],
  ["custom.unknown", "text", "group\n  first\n  second\n", true],
] as const) {
  test(`${path} has its expected language and structural folding`, async ({ page }) => {
    await page.route("**/api/files/list?*", (route) => route.fulfill({ json: {
      items: [{ name: path, path, isDir: false, size: content.length }],
    } }));
    await page.route("**/api/files/read?*", (route) => route.fulfill({ json: {
      path, content, size: content.length,
    } }));
    await page.goto("/files");
    await page.locator(".ant-tree-title").getByText(path, { exact: true }).click();
    await expect(page.locator(".cm-content")).toContainText(content.trim().replace(/\n/g, ""));
    await expect(page.getByTestId("code-editor-language")).toHaveAttribute("data-language", language);
    if (language !== "text") {
      // Real editor token spans, not just testing a filename-to-language table.
      await expect(page.locator(".cm-content span[class]").first()).toBeVisible();
    }
    await page.getByTestId("code-editor-fold-all").click();
    await expect(page.locator(".cm-foldPlaceholder")).toHaveCount(canFold ? 1 : 0);
    await page.getByTestId("code-editor-unfold-all").click();
    await expect(page.locator(".cm-foldPlaceholder")).toHaveCount(0);
    if (language === "text") {
      // Unknown formats can be assigned a mode without changing edited text.
      await page.locator(".cm-content").press("ControlOrMeta+End");
      await page.keyboard.type("new unsaved text");
      await page.getByRole("combobox", { name: "Editor language" }).click();
      await page.locator(".ant-select-dropdown").getByText("shell", { exact: true }).click();
      await expect(page.getByTestId("code-editor-language")).toHaveAttribute("data-language", "shell");
      await expect(page.locator(".cm-content")).toContainText(content.trim().replace(/\n/g, ""));
      await expect(page.locator(".cm-content")).toContainText("new unsaved text");
    }
  });
}

test("refreshing the tree keeps expanded folders and their children", async ({ page }) => {
  // Regression guard: the reset effect used to blank expandedKeys on EVERY refreshKey
  // bump, so every create/delete/save collapsed the whole tree. New entries therefore
  // looked like they "never appeared", and refreshing could not recover them.
  await page.route("**/api/files/list?*", (route) => {
    const dir = new URL(route.request().url()).searchParams.get("dir") ?? ".";
    const items =
      dir === "." ? [{ name: "src", path: "src", isDir: true }, { name: "top.ts", path: "top.ts" }]
      : dir === "src" ? [{ name: "inner", path: "src/inner", isDir: true }, { name: "a.ts", path: "src/a.ts" }]
      : [{ name: "deep.ts", path: "src/inner/deep.ts" }];
    return route.fulfill({ json: { items } });
  });
  await page.goto("/files");
  const tree = page.locator(".files-tree");
  await tree.locator(".ant-tree-title").getByText("src", { exact: true }).waitFor();

  await tree.locator(".ant-tree-title").getByText("src", { exact: true }).click();
  await tree.locator(".ant-tree-title").getByText("inner", { exact: true }).click();
  await tree.locator(".ant-tree-title").getByText("deep.ts", { exact: true }).waitFor();

  await page.getByRole("button", { name: "Refresh file tree" }).click();

  // Both levels stay open and every child is back after the reload.
  await expect(tree.locator(".ant-tree-title").getByText("deep.ts", { exact: true })).toBeVisible();
  await expect(tree.locator(".anticon-folder-open")).toHaveCount(2);
  await expect(tree.locator(".ant-tree-title")).toHaveCount(5); // src, inner, deep.ts, a.ts, top.ts
});

test("a child directory response that lands before its parent is not lost", async ({ page }) => {
  // Regression guard: loading a dir merges its nodes INTO its parent node, so a child
  // response arriving first had nowhere to go. It was dropped while still being marked
  // "loaded", which left the folder expanded but permanently empty and made a refresh
  // (which reloads concurrently) unable to recover the entries.
  await page.route("**/api/files/list?*", async (route) => {
    const dir = new URL(route.request().url()).searchParams.get("dir") ?? ".";
    const items = dir === "." ? [{ name: "src", path: "src", isDir: true }]
      : [{ name: "NEW.ts", path: "src/NEW.ts" }];
    // Invert the natural order: the root arrives LAST.
    if (dir === ".") await new Promise((r) => setTimeout(r, 400));
    return route.fulfill({ json: { items } });
  });
  await page.goto("/files");
  const tree = page.locator(".files-tree");
  await tree.locator(".ant-tree-title").getByText("src", { exact: true }).waitFor();
  await tree.locator(".ant-tree-title").getByText("src", { exact: true }).click();
  await tree.locator(".ant-tree-title").getByText("NEW.ts", { exact: true }).waitFor();

  await page.getByRole("button", { name: "Refresh file tree" }).click();

  // The folder reopens WITH its child; previously it came back collapsed and empty.
  await expect(tree.locator(".ant-tree-title").getByText("NEW.ts", { exact: true })).toBeVisible();
  await expect(tree.locator(".anticon-folder-open")).toHaveCount(1);
});

test("creating an entry inside an open folder keeps it expanded and shows the entry", async ({ page }) => {
  // The user's exact complaint: after creating a folder/file the parent collapsed and the
  // new entry was nowhere to be seen. Root cause was the tree reset blanking expansion on
  // every refreshKey bump (a create bumps it).
  const created: string[] = [];
  await page.route("**/api/files/mkdir", (route) => {
    const path = route.request().postDataJSON().path as string;
    created.push(path);
    return route.fulfill({ json: { path } });
  });
  await page.route("**/api/files/write", (route) => {
    const path = route.request().postDataJSON().path as string;
    created.push(path);
    return route.fulfill({ json: { path, size: 0 } });
  });
  await page.route("**/api/files/list?*", (route) => {
    const dir = new URL(route.request().url()).searchParams.get("dir") ?? ".";
    const base = dir === "."
      ? [{ name: "src", path: "src", isDir: true }, { name: "top.ts", path: "top.ts" }]
      : [{ name: "a.ts", path: "src/a.ts" }];
    // Only DIRECT children of this dir may be listed here.
    const extra = created
      .filter((p) => {
        const parts = p.split("/");
        return dir === "." ? parts.length === 1 : parts.length === 2 && parts[0] === dir;
      })
      .map((p) => ({ name: p.split("/").pop(), path: p, isDir: !p.includes(".") }));
    return route.fulfill({ json: { items: [...base, ...extra] } });
  });
  await page.goto("/files");
  const tree = page.locator(".files-tree");
  await tree.locator(".ant-tree-title").getByText("src", { exact: true }).waitFor();
  await tree.locator(".ant-tree-title").getByText("src", { exact: true }).click();
  await tree.locator(".ant-tree-title").getByText("a.ts", { exact: true }).waitFor();

  // Create a FOLDER inside the open folder via its context menu.
  await tree.locator(".ant-tree-title").getByText("src", { exact: true }).click({ button: "right" });
  await page.getByRole("menuitem", { name: /New folder|新建文件夹/ }).click();
  await page.getByTestId("files-new-entry-name").fill("brandnew");
  await page.getByRole("button", { name: /Create|创建/ }).click();

  // The folder is still open and the new entry is visible inside it.
  await expect(tree.locator(".ant-tree-title").getByText("brandnew", { exact: true })).toBeVisible();
  await expect(tree.locator(".anticon-folder-open")).toHaveCount(1);
  // And it is listed once, not duplicated across parents.
  await expect(tree.locator(".ant-tree-title").getByText("brandnew", { exact: true })).toHaveCount(1);
});

test("chat Files dock keeps multiple tabs, and close-all lives in the tab context menu", async ({ page }) => {
  // The dock used to hold ONE file: opening another silently replaced it (and used to
  // prompt, then discard). Tabs give each file its own buffer, so switching cannot lose
  // an edit and the confirm moved to CLOSING a dirty tab.
  await page.route("**/api/files/list?*", (route) =>
    route.fulfill({ json: { items: [
      { name: "SPEC.md", path: "SPEC.md", isDir: false },
      { name: "Makefile", path: "Makefile", isDir: false },
      { name: "main.go", path: "main.go", isDir: false },
    ] } }),
  );
  await page.route("**/api/files/read?*", (route) => {
    const path = new URL(route.request().url()).searchParams.get("path") || "";
    const content = path === "Makefile" ? "ui-web:\n\tpnpm --dir ui/web run dev\n"
      : path === "main.go" ? "package main\n\nfunc main() {}\n"
      : "# GoDex Web UI\n\nMock SPEC content for Playwright.\n";
    return route.fulfill({ json: { path, content, size: content.length } });
  });

  await page.goto("/chat");
  const panel = page.locator(".chat-v2-right").first();
  if ((await panel.getAttribute("data-active-tab")) !== "files"
    || (await panel.getAttribute("data-collapsed")) !== "false") {
    await page.locator('.chat-v2-topbar-tab[aria-label="Files"]').click();
  }
  const tree = page.getByTestId("files-panel-tree");
  await tree.getByText("Makefile", { exact: true }).waitFor();

  // Open two files; the first one's edit must survive the switch with NO prompt.
  await tree.getByText("Makefile", { exact: true }).click();
  await panel.locator(".cm-content").click();
  await panel.locator(".cm-content").press("ControlOrMeta+End");
  await page.keyboard.type("DOCK-EDIT-ONE");
  await expect(panel.locator(".cm-content")).toContainText("DOCK-EDIT-ONE");

  await tree.getByText("main.go", { exact: true }).click();
  await expect(panel.locator(".cm-content")).toContainText("package main");
  await expect(panel.locator(".ant-modal-confirm:visible")).toHaveCount(0); // no discard prompt
  await expect(page.getByTestId("files-dock-tab-Makefile")).toBeVisible();
  await expect(page.getByTestId("files-dock-tab-main.go")).toHaveAttribute("data-active", "true");

  // Switching back restores the parked buffer, and the tab still shows the unsaved dot.
  await page.getByTestId("files-dock-tab-Makefile").click();
  await expect(panel.locator(".cm-content")).toContainText("DOCK-EDIT-ONE");
  await expect(page.getByTestId("files-dock-tab-Makefile").locator("[aria-label='unsaved']")).toBeVisible();

  // "Close all" is in the tab CONTEXT MENU (the strip has no room for a button), and it
  // must confirm because one tab is dirty.
  await page.getByTestId("files-dock-tab-main.go").click({ button: "right" });
  await page.getByRole("menuitem", { name: /Close all|全部关闭/ }).click();
  await page.locator(".ant-modal-confirm:visible .ant-btn-dangerous").click();
  await expect(page.getByTestId("files-panel-tabs")).toHaveCount(0);
});

test("chat Files dock keeps render/source/attach on the search row and the search box narrow", async ({ page }) => {
  // Those three controls used to sit in the preview header, where they wrapped onto their
  // own line and squeezed the pane. Search is rare in a dock, so it gives up the width.
  await page.goto("/chat");
  const panel = page.locator(".chat-v2-right").first();
  if ((await panel.getAttribute("data-active-tab")) !== "files"
    || (await panel.getAttribute("data-collapsed")) !== "false") {
    await page.locator('.chat-v2-topbar-tab[aria-label="Files"]').click();
  }
  const tree = page.getByTestId("files-panel-tree");
  await tree.getByText("SPEC.md", { exact: true }).waitFor();
  await tree.getByText("SPEC.md", { exact: true }).click();

  const search = page.getByTestId("files-panel-search");
  const mode = page.getByTestId("files-panel-preview-mode");
  const attach = page.getByTestId("files-panel-attach-selected");
  await expect(mode).toBeVisible();
  await expect(attach).toBeVisible();

  const [sBox, mBox, aBox] = await Promise.all([search.boundingBox(), mode.boundingBox(), attach.boundingBox()]);
  // Same visual row (within 2px) as the search box, i.e. inside the toolbar, not the pane.
  expect(Math.abs(sBox!.y - mBox!.y)).toBeLessThan(2);
  expect(Math.abs(sBox!.y - aBox!.y)).toBeLessThan(2);
  // And the search box gave up the width it used to claim.
  expect(sBox!.width).toBeLessThan(160);

  // Markdown still opens rendered in the dock, and Source is one click away.
  await expect(page.locator(".files-markdown-render")).toBeVisible();
  await mode.getByText(/Source|源码/).click();
  await expect(panel.locator(".cm-content")).toContainText("# GoDex Web UI");
});
