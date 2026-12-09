import { describe, expect, it } from "vitest";
import { translate } from "./index";
import { messages } from "./messages";

// The bug this file exists for: translate() used to return the KEY when no translation was
// found. That made every `t("some.key") || "Default"` in the UI useless — the left operand was
// the truthy string "some.key", so the `||` default never ran and the user saw
// "files.newFolderPrompt" rendered as the dialog title. A missing key must therefore never
// come back as itself.

describe("translate missing keys", () => {
  it("returns an empty string, not the raw key", () => {
    // The exact key from the shipped bug.
    expect(translate("en", "files.newFolderPrompt.doesNotExist")).toBe("");
    expect(translate("zh", "files.newFolderPrompt.doesNotExist")).toBe("");
    expect(translate("en", "no.such.namespace.at.all")).toBe("");
  });

  it("makes the `|| default` idiom work again", () => {
    // This is the shape the components use; it only behaves if the missing lookup is falsy.
    expect(translate("en", "no.such.key") || "Folder name:").toBe("Folder name:");
    expect(translate("zh", "no.such.key") || "文件夹名称：").toBe("文件夹名称：");
  });

  it("accepts an explicit fallback as the third argument", () => {
    expect(translate("en", "no.such.key", undefined, "Fallback text")).toBe("Fallback text");
    // A present key still wins over the fallback.
    expect(translate("en", "files.newFile", undefined, "Fallback text")).toBe("New file");
  });

  it("resolves a real key in both locales", () => {
    expect(translate("en", "files.newFile")).toBe("New file");
    expect(translate("zh", "files.newFile")).toBe("新建文件");
  });

  it("interpolates variables and tolerates a missing one", () => {
    expect(translate("en", "files.gitChangedCount", { count: 3 })).toBe("3 changed");
    expect(translate("en", "files.gitChangedCount", {})).toBe(" changed");
  });
});

describe("new-entry dialog keys", () => {
  // Spelled out rather than derived from the components, so a typo in a component fails here
  // instead of matching a typo on both sides. Every one of these is read by NewEntryModal or
  // by the two Files surfaces around it.
  const KEYS = [
    "files.newFile",
    "files.newFolder",
    "files.create",
    "files.cancel",
    "files.createFilePrompt",
    "files.createDirPrompt",
    "files.createFailed",
    "files.fileCreated",
    "files.folderCreated",
    "files.workspaceRoot",
    "files.newEntryEmpty",
    "files.newEntrySeparator",
    "files.newEntryParentRef",
    "files.newEntryReserved",
    "files.delete",
    "files.renameFile",
    "files.upload",
    "files.new",
  ];

  it.each(["en", "zh"] as const)("resolves every key in %s", (locale) => {
    const missing = KEYS.filter((key) => translate(locale, key) === "");
    expect(missing).toEqual([]);
  });

  it("does not fall back to the raw key anywhere in the message tree", () => {
    // Guards the wider regression: a value in either message file that is literally its own
    // dotted key would still render as a raw key even with the fix above.
    const offenders: string[] = [];
    const walk = (node: unknown, prefix: string) => {
      if (typeof node === "string") {
        if (node === prefix) offenders.push(prefix);
        return;
      }
      if (typeof node !== "object" || node === null) return;
      for (const [key, value] of Object.entries(node as Record<string, unknown>)) {
        walk(value, prefix ? `${prefix}.${key}` : key);
      }
    };
    for (const locale of ["en", "zh"] as const) {
      walk((messages as Record<string, unknown>)[locale], "");
    }
    expect(offenders).toEqual([]);
  });
});

describe("table preview copy keys", () => {
  // Read by TableGrid's toolbar (both the CSV/TSV and the XLSX preview go through it).
  // Spelled out so a typo in the component fails here rather than shipping a raw key.
  const KEYS = [
    "files.tableCopyExcel",
    "files.tableCopyMarkdown",
    "files.tableCopiedExcel",
    "files.tableCopiedMarkdown",
    "files.tableSelectionSize",
    "files.tableNoSelection",
    "files.tableCopyFailed",
  ];

  it.each(["en", "zh"] as const)("resolves every key in %s", (locale) => {
    const missing = KEYS.filter((key) => translate(locale, key) === "");
    expect(missing).toEqual([]);
  });

  it("interpolates the dimensions into both confirmation messages", () => {
    for (const locale of ["en", "zh"] as const) {
      for (const key of ["files.tableCopiedExcel", "files.tableCopiedMarkdown", "files.tableSelectionSize"]) {
        const text = translate(locale, key, { rows: 3, cols: 2 });
        expect(text).toContain("3");
        expect(text).toContain("2");
        // No unsubstituted placeholder may reach the screen.
        expect(text).not.toContain("{");
      }
    }
  });
});
