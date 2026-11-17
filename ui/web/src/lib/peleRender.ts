/**
 * Pele-backed Mermaid renderer.
 *
 * Pele renders Mermaid syntax to a themeable SVG with its own layout engine —
 * no mermaid runtime, no d3, no cytoscape. Three call sites share this module:
 * markdown fenced blocks (DiagramBlock) and the two workflow canvases
 * (AgentGraphDiagram, FlowGramCanvas).
 *
 * Keeping the call in a pure function (no React, no DOM lookups) means the whole
 * render path is unit-testable in the node environment.
 *
 * `pele/lazy` is imported dynamically so the diagram code (and its per-type
 * chunks) stay out of the main bundle: a chunk is only fetched when something
 * actually renders a diagram.
 */

/** Options the caller owns; never derived from diagram source. */
export interface PeleRenderOptions {
  /**
   * Unique prefix for SVG IDs. Pele emits gradient/marker IDs for some diagram
   * types; without a distinct prefix two diagrams on one page can collide.
   */
  idPrefix: string;
  /** Label font. Pele measures labels, so this must match what CSS renders. */
  fontFamily?: string;
  /** Available width in px; lets Pele wrap labels and flip LR→TB on narrow screens. */
  maxWidth?: number;
  /**
   * Allow the SVG to shrink to its container. Defaults to true.
   *
   * Set false for canvases inside a horizontally scrollable container: Pele then
   * emits natural-size SVG (no `max-width:100%`), so a wide workflow scrolls
   * instead of shrinking its labels into illegibility — the same behaviour the
   * mermaid-based canvases had.
   */
  responsive?: boolean;
}

export interface PeleRenderResult {
  svg: string;
  width: number;
  height: number;
  /** Pele's diagram type, e.g. "flowchart" — useful for logging/telemetry. */
  type: string;
}

/**
 * Render Mermaid source to an SVG string.
 *
 * Throws PeleError (with `code`, `line`, `column`, `snippet`) on bad input; the
 * caller decides how to show it. Pele escapes diagram text and filters links and
 * styles itself, so the result is safe to insert as markup — see
 * https://pele.run/security.
 */
export async function renderMermaidToSvg(source: string, options: PeleRenderOptions): Promise<PeleRenderResult> {
  const { renderAsync } = await import("pele/lazy");
  const result = await renderAsync(source, {
    idPrefix: options.idPrefix,
    fontFamily: options.fontFamily,
    maxWidth: options.maxWidth,
    responsive: options.responsive,
  });
  return { svg: result.svg, width: result.width, height: result.height, type: result.type };
}

/**
 * Append a status class to a node id using Mermaid's `:::class` shorthand.
 *
 * `classDef` cannot be used for this: it writes fill/stroke into an inline style
 * on the shape (so the colour ignores CSS variables and the theme), and a
 * `classDef` without a style declaration is a hard syntax error in Pele. The
 * `:::` shorthand attaches the class name alone, leaving colours to CSS.
 */
export function statusClassSuffix(statusClass: string): string {
  return `:::${statusClass}`;
}
