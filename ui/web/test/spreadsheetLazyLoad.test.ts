import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

// Guards the lazy-loading contract from the wrong direction.
//
// The bundle check in the task is a BUILD measurement, which only runs when someone runs
// a build. This test catches the same mistake in a unit run: a static import of a heavy
// table module from the Files panel's module graph would fold the tokenizer, the antd
// table and the SheetJS parser into the panel's own chunk — the panel is imported
// eagerly by the chat view, so "lazy" would silently stop being lazy.
//
// Reading source text is deliberate: the property under test is "how is this imported",
// which the type system does not model.

const FILES_DIR = resolve(__dirname, "../src/features/files");

/** Strip block and line comments so prose about an import is not read as an import. */
function stripComments(source: string): string {
  return source.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "");
}

/** Every relative import specifier in a source file, with the raw statement text. */
function staticImports(file: string): string[] {
  const source = readFileSync(resolve(FILES_DIR, file), "utf8");
  const specifiers: string[] = [];
  // import ... from "x" / import "x" — but NOT `await import("x")` or `import("x")`.
  const pattern = /^\s*import\s+(?:[^;]*?\s+from\s+)?["']([^"']+)["']/gm;
  for (const match of source.matchAll(pattern)) {
    specifiers.push(match[1]);
  }
  return specifiers;
}

/** Dynamic (lazy) import targets, i.e. `import("…")`. */
function dynamicImports(file: string): string[] {
  const source = readFileSync(resolve(FILES_DIR, file), "utf8");
  const specifiers: string[] = [];
  for (const match of source.matchAll(/\bimport\(\s*["']([^"']+)["']\s*\)/g)) {
    specifiers.push(match[1]);
  }
  return specifiers;
}

describe("Files panel lazy-loading contract", () => {
  it("imports only the tiny kind switch eagerly for table dispatch", () => {
    const specifiers = staticImports("FilesPanel.tsx");
    expect(specifiers).toContain("./spreadsheetKind");
    // The heavy module must never be statically reachable from the panel.
    expect(specifiers).not.toContain("./spreadsheet");
    expect(specifiers).not.toContain("./SpreadsheetPreview");
    expect(specifiers).not.toContain("./TableGrid");
    expect(specifiers).not.toContain("./DelimitedTableView");
    expect(specifiers).not.toContain("./XlsxTableView");
    expect(specifiers).not.toContain("./delimited");
    expect(specifiers).not.toContain("./xlsxReader");
    expect(specifiers).not.toContain("./tableLoad");
  });

  it("reaches the spreadsheet preview through a dynamic import", () => {
    expect(dynamicImports("FilesPanel.tsx")).toContain("./SpreadsheetPreview");
  });

  it("keeps the kind module free of parsing code", () => {
    // A kind module that grows a parser defeats the point of splitting it out.
    const specifiers = staticImports("spreadsheetKind.ts");
    expect(specifiers).toEqual([]);
  });

  it("loads both renderers dynamically and statically imports neither", () => {
    const specifiers = staticImports("SpreadsheetPreview.tsx");
    expect(specifiers).not.toContain("./DelimitedTableView");
    expect(specifiers).not.toContain("./XlsxTableView");

    const dynamic = dynamicImports("SpreadsheetPreview.tsx");
    expect(dynamic).toContain("./DelimitedTableView");
    expect(dynamic).toContain("./XlsxTableView");
  });

  it("imports the SheetJS mini build, never the full entry", () => {
    // Comments are stripped first: the module's own docs quote `from "xlsx"` to explain
    // why that is wrong, and matching that prose would be a false positive.
    const source = stripComments(readFileSync(resolve(FILES_DIR, "xlsxReader.ts"), "utf8"));
    // `from "xlsx"` resolves to the FULL build (all codepage tables, ~430 KB minified).
    expect(source).toMatch(/xlsx\/dist\/xlsx\.mini\.min\.js/);
    expect(source).not.toMatch(/from\s+["']xlsx["']/);
    expect(source).not.toMatch(/import\(\s*["']xlsx["']\s*\)/);
  });

  it("adds no new runtime dependency besides xlsx", () => {
    const pkg = JSON.parse(readFileSync(resolve(__dirname, "../package.json"), "utf8")) as {
      dependencies: Record<string, string>;
    };
    // The CSV/TSV path must stay dependency-free; a CSV library here would be the
    // "just add papaparse" shortcut this implementation deliberately avoided.
    for (const banned of ["papaparse", "csv-parse", "csv-parser", "d3-dsv", "exceljs"]) {
      expect(pkg.dependencies[banned], banned).toBeUndefined();
    }
    expect(pkg.dependencies.xlsx).toBeTruthy();
  });
});

describe("SpreadsheetPreview dispatch", () => {
  it("shows an unsupported-format notice for legacy .xls instead of raw bytes", async () => {
    const { renderToStaticMarkup } = await import("react-dom/server");
    const { createElement } = await import("react");
    const { SpreadsheetPreview } = await import("../src/features/files/SpreadsheetPreview");
    const t = (key: string) => key;
    const html = renderToStaticMarkup(
      createElement(SpreadsheetPreview, { path: "old.xls", url: "/api/preview/static/old.xls", t }),
    );
    // The notice, not a CodeEditor dump of binary data.
    expect(html).toContain("files.tableFormatUnsupported");
    expect(html).toContain("files-spreadsheet-unsupported");
  });

  it("mounts the CSV view (lazy) for a .csv path", async () => {
    const { renderToStaticMarkup } = await import("react-dom/server");
    const { createElement } = await import("react");
    const { SpreadsheetPreview } = await import("../src/features/files/SpreadsheetPreview");
    const t = (key: string) => key;
    const html = renderToStaticMarkup(
      createElement(SpreadsheetPreview, { path: "data.csv", url: "/api/preview/static/data.csv", t }),
    );
    // The wrapper renders immediately with its format testid; the table itself is
    // resolved by the lazy chunk, so SSR shows the Suspense fallback.
    expect(html).toContain("files-spreadsheet-csv");
  });

  it("mounts the XLSX view (lazy) for an .xlsx path", async () => {
    const { renderToStaticMarkup } = await import("react-dom/server");
    const { createElement } = await import("react");
    const { SpreadsheetPreview } = await import("../src/features/files/SpreadsheetPreview");
    const t = (key: string) => key;
    const html = renderToStaticMarkup(
      createElement(SpreadsheetPreview, { path: "book.xlsx", url: "/api/preview/static/book.xlsx", t }),
    );
    expect(html).toContain("files-spreadsheet-xlsx");
  });
});

describe("Files page lazy-loading contract", () => {
  it("imports only the file-name based dispatch helpers eagerly", () => {
    const specifiers = staticImports("FilesPage.tsx");
    expect(specifiers).toContain("./spreadsheetKind");
    expect(specifiers).not.toContain("./spreadsheet");
    expect(specifiers).not.toContain("./TableGrid");
    expect(specifiers).not.toContain("./DelimitedTableView");
    expect(specifiers).not.toContain("./XlsxTableView");
    expect(specifiers).not.toContain("./delimited");
    expect(specifiers).not.toContain("./xlsxReader");
    expect(specifiers).not.toContain("./tableLoad");
  });

  it("reaches the spreadsheet preview through a dynamic import", () => {
    expect(dynamicImports("FilesPage.tsx")).toContain("./SpreadsheetPreview");
  });

  it("reads table bytes from the static preview route, not the text reader", () => {
    // readFile() would return a decoded string with a 500 KiB threshold; a table needs
    // the raw bytes and its own byte cap.
    const source = readFileSync(resolve(FILES_DIR, "FilesPage.tsx"), "utf8");
    expect(source).toMatch(/previewStaticUrl\(/);
  });
});
