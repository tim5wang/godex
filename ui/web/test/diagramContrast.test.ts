import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

// Diagram contrast guard.
//
// The diagrams used to take their strokes from the chrome tokens
// (--godex-border / --godex-muted). Chrome is tuned to sit back — dividers and
// secondary text must not compete with content — so every node outline, edge and
// subgraph box came out ~2.5x weaker than mermaid's default theme, which is what
// made the rendered diagrams look washed out next to mermaid.
//
// The diagram tokens are now their own set. These tests pin the ratios that the
// recolouring was solved against: mermaid's measured defaults. Lowering a value
// below them means the diagrams go back to looking faded, so fail loudly here
// rather than relying on someone eyeballing a screenshot.
//
// This lives in test/ for the same reason as palette.test.ts: it reads a CSS file
// from disk, and src/ is typechecked without @types/node.

const foundationCss = readFileSync(fileURLToPath(new URL("../src/stylesFoundation.css", import.meta.url)), "utf8");

function readToken(name: string, block: "light" | "dark"): string {
  const darkStart = foundationCss.indexOf("@media (prefers-color-scheme: dark)");
  const scoped = block === "light" ? foundationCss.slice(0, darkStart) : foundationCss.slice(darkStart);
  const match = scoped.match(new RegExp(`${name}\\s*:\\s*(#[0-9a-fA-F]{3,8})\\s*;`));
  if (!match) throw new Error(`token ${name} not found in the ${block} block`);
  return match[1];
}

function toRgb(hex: string): [number, number, number] {
  const h = hex.replace("#", "");
  const full = h.length === 3 ? h.split("").map((c) => c + c).join("") : h;
  return [parseInt(full.slice(0, 2), 16), parseInt(full.slice(2, 4), 16), parseInt(full.slice(4, 6), 16)];
}

function luminance(hex: string): number {
  const [r, g, b] = toRgb(hex).map((v) => {
    const s = v / 255;
    return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(a: string, b: string): number {
  const [hi, lo] = luminance(a) > luminance(b) ? [luminance(a), luminance(b)] : [luminance(b), luminance(a)];
  return (hi + 0.05) / (lo + 0.05);
}

// Mermaid's default theme, measured: node border 3.23:1 on its own fill, edges
// 12.63:1 on white, cluster border 2.47:1 on white, node fill 1.17:1 on white.
const MERMAID = {
  nodeBorderOnFill: 3.23,
  edgeOnPanel: 12.63,
  clusterBorderOnPanel: 2.47,
  nodeFillOnPanel: 1.17,
};

const PANEL = { light: "#ffffff", dark: "#161d21" } as const;

describe.each(["light", "dark"] as const)("diagram contrast (%s)", (scheme) => {
  const panel = PANEL[scheme];
  const tokens = {
    surface: readToken("--godex-diagram-surface", scheme),
    cluster: readToken("--godex-diagram-cluster", scheme),
    border: readToken("--godex-diagram-border", scheme),
    clusterBorder: readToken("--godex-diagram-cluster-border", scheme),
    line: readToken("--godex-diagram-line", scheme),
    muted: readToken("--godex-diagram-muted", scheme),
  };

  it("defines every diagram token", () => {
    // A missing token would fall back to nothing and silently render faded.
    for (const [name, value] of Object.entries(tokens)) {
      expect(value, `${name} in ${scheme}`).toMatch(/^#[0-9a-fA-F]{6}$/);
    }
  });

  it("keeps node outlines at least as strong as mermaid", () => {
    expect(contrast(tokens.border, tokens.surface)).toBeGreaterThanOrEqual(MERMAID.nodeBorderOnFill);
  });

  it("keeps edges at least as strong as mermaid", () => {
    expect(contrast(tokens.line, panel)).toBeGreaterThanOrEqual(MERMAID.edgeOnPanel);
  });

  it("keeps subgraph borders visible without out-shouting the nodes", () => {
    // Compare each border against the surface it actually sits on. Measuring the
    // cluster border against the panel and the node border against the node fill
    // compares two different baselines and can invert the hierarchy spuriously.
    const clusterBorder = contrast(tokens.clusterBorder, tokens.cluster);
    const nodeBorder = contrast(tokens.border, tokens.surface);
    expect(clusterBorder).toBeGreaterThanOrEqual(MERMAID.clusterBorderOnPanel);
    // Mermaid draws subgraph borders weaker than node outlines; keeping that
    // hierarchy is what makes the nesting readable.
    expect(clusterBorder).toBeLessThan(nodeBorder);
  });

  it("separates node fills from the panel", () => {
    expect(contrast(tokens.surface, panel)).toBeGreaterThanOrEqual(MERMAID.nodeFillOnPanel);
  });

  it("keeps subgraph labels readable on their tint", () => {
    expect(contrast(tokens.muted, tokens.cluster)).toBeGreaterThanOrEqual(4.5);
  });
});

describe("diagram tokens are not the chrome tokens", () => {
  it("keeps diagram strokes separate from divider/secondary-text colours", () => {
    // The original bug in one assertion: diagrams reusing --godex-border made
    // outlines as faint as a divider. If these ever point at the same value the
    // contrast tests above would still pass in isolation, so guard the intent.
    for (const scheme of ["light", "dark"] as const) {
      const border = readToken("--godex-diagram-border", scheme);
      const line = readToken("--godex-diagram-line", scheme);
      const chromeBorder = readToken("--godex-border", scheme);
      const chromeMuted = readToken("--godex-muted", scheme);
      expect(border, `${scheme}: diagram border must not be the chrome border`).not.toBe(chromeBorder);
      expect(line, `${scheme}: diagram line must not be the muted text colour`).not.toBe(chromeMuted);
    }
  });
});
