import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { getOfficeKind, isRenderableOfficeKind } from "../src/features/files/officeKind";

// Two contracts that a unit run can check but a build check cannot:
//
//  1. LAZY. `docx-preview` + JSZip and `pptx-preview` must never be reachable through a
//     STATIC import from the Files panel or the Files page — both of those modules are in
//     the entry/ChatPage chunk, so one static import would put ~170 KB of document
//     parsing into every session that never opens a document. The measured sizes are in
//     the task card; this test is the in-repo guard against regressing them.
//
//  2. The echarts ALIAS still exists. Stripping echarts is what takes pptx-preview from
//     1353 KB to ~309 KB, and it works only because vite rewrites the specifier. If the
//     alias is removed, the build silently grows by 1044 KB and nothing else fails.
//
// Reading source text is deliberate: the properties under test are "how is this
// imported" and "is this configured", neither of which the type system models.

const FILES_DIR = resolve(__dirname, "../src/features/files");
const WEB_ROOT = resolve(__dirname, "..");

function source(file: string): string {
  return readFileSync(resolve(FILES_DIR, file), "utf8");
}

/** Strip comments so prose about an import is not read as one. */
function stripComments(text: string): string {
  return text.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "");
}

/** Static import specifiers (NOT `import(...)`). */
function staticImports(file: string): string[] {
  const out: string[] = [];
  for (const match of stripComments(source(file)).matchAll(/^\s*import\s+(?:[^;]*?\s+from\s+)?["']([^"']+)["']/gm)) {
    out.push(match[1]);
  }
  return out;
}

/** Dynamic import specifiers. */
function dynamicImports(file: string): string[] {
  const out: string[] = [];
  for (const match of source(file).matchAll(/\bimport\(\s*["']([^"']+)["']\s*\)/g)) {
    out.push(match[1]);
  }
  return out;
}

describe("office format dispatch", () => {
  it("maps .docx/.pptx and their legacy binary siblings", () => {
    expect(getOfficeKind("a/b/report.docx")).toBe("docx");
    expect(getOfficeKind("slides.PPTX")).toBe("pptx");
    expect(getOfficeKind("old.doc")).toBe("doc");
    expect(getOfficeKind("old.ppt")).toBe("ppt");
  });

  it("does not claim unrelated or degenerate paths", () => {
    expect(getOfficeKind("a.md")).toBeNull();
    expect(getOfficeKind("a.xlsx")).toBeNull();
    expect(getOfficeKind("docx")).toBeNull();
    expect(getOfficeKind(".docx")).toBeNull();
    expect(getOfficeKind("")).toBeNull();
    expect(getOfficeKind(undefined)).toBeNull();
  });

  it("treats only .docx/.pptx as renderable", () => {
    // The Render/Source toggle and the default view mode both key off this: offering
    // "Render" for a .doc would land the user on an "unsupported" notice.
    expect(isRenderableOfficeKind("docx")).toBe(true);
    expect(isRenderableOfficeKind("pptx")).toBe(true);
    expect(isRenderableOfficeKind("doc")).toBe(false);
    expect(isRenderableOfficeKind("ppt")).toBe(false);
    expect(isRenderableOfficeKind(null)).toBe(false);
  });
});

describe("office renderers stay lazy", () => {
  it("imports no document library statically from the panel or the page", () => {
    for (const file of ["FilesPanel.tsx", "FilesPage.tsx", "OfficePreview.tsx"]) {
      const specifiers = staticImports(file);
      expect(specifiers, file).not.toContain("docx-preview");
      expect(specifiers, file).not.toContain("pptx-preview");
      expect(specifiers, file).not.toContain("./DocxPreview");
      expect(specifiers, file).not.toContain("./PptxPreview");
    }
  });

  it("reaches both renderers through dynamic imports in the wrapper", () => {
    const specifiers = dynamicImports("OfficePreview.tsx");
    expect(specifiers).toContain("./DocxPreview");
    expect(specifiers).toContain("./PptxPreview");
  });

  it("reaches the wrapper dynamically from both Files surfaces", () => {
    expect(dynamicImports("FilesPanel.tsx")).toContain("./OfficePreview");
    expect(dynamicImports("FilesPage.tsx")).toContain("./OfficePreview");
  });

  it("reads bytes from the static preview route, never through the text reader", () => {
    // `readFile` decodes UTF-8, which corrupts a zip container; the raw route is the only
    // correct source for a .docx/.pptx.
    expect(source("FilesPanel.tsx")).toMatch(/buildPreviewStaticUrl\(/);
    expect(source("FilesPage.tsx")).toMatch(/previewStaticUrl\(/);
    expect(source("officeBytes.ts")).toMatch(/fetchCappedBytes\(/);
  });
});

describe("echarts stays stripped from the pptx bundle", () => {
  const viteConfig = readFileSync(resolve(WEB_ROOT, "vite.config.ts"), "utf8");

  it("aliases the bare echarts specifier onto the local stub", () => {
    expect(viteConfig).toMatch(/find:\s*\/\^echarts\$\//);
    expect(viteConfig).toMatch(/echartsStub\.ts/);
  });

  it("ships a stub whose instance is a no-op", () => {
    const stub = readFileSync(resolve(WEB_ROOT, "src/vendor/echartsStub.ts"), "utf8");
    // pptx-preview calls exactly these three; the neighbours are cheap insurance.
    for (const method of ["init", "setOption", "dispose", "resize", "on", "off"]) {
      expect(stub, method).toContain(method);
    }
    // The stub must never import anything, or it stops being a few hundred bytes.
    expect(stub).not.toMatch(/^\s*import\s/m);
  });
});
