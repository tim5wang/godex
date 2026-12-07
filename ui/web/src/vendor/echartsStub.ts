/** Minimal `echarts` stand-in, wired up through a vite alias.
 *
 *  Why it exists: `pptx-preview` imports echarts STATICALLY (`import * as h from
 *  "echarts"`) and declares it as a regular dependency, so nothing tree-shakes it away —
 *  a build with the real echarts is 1353 KB raw / 433 KB gzip for a feature that only
 *  ever draws a chart inside a slide. Excluding it is the whole point of this preview.
 *
 *  Only three echarts calls exist in pptx-preview (verified by grepping
 *  `node_modules/pptx-preview/dist/pptx-preview.es.js`):
 *
 *      const t = h.init(el, null, { renderer: "svg" });
 *      t.setOption(option);
 *      t.dispose();
 *
 *  so `init` returning an object of no-ops is enough. Consequence, by design: a slide
 *  with a chart shows an EMPTY chart area instead of the chart. Nothing else breaks —
 *  text, shapes and images are rendered by pptx-preview's own DOM renderer.
 *
 *  Keep this file free of imports: it must stay a few hundred bytes.
 */

/** The subset of the echarts instance pptx-preview touches, plus the obvious neighbours
 *  so a future pptx-preview version that also calls `resize()`/`on()` still works. */
export interface StubChartInstance {
  setOption: (...args: unknown[]) => void;
  dispose: () => void;
  resize: () => void;
  on: (...args: unknown[]) => void;
  off: (...args: unknown[]) => void;
  clear: () => void;
  getDom: () => HTMLElement | null;
  isDisposed: () => boolean;
}

/** `init(dom, theme, opts)` — the only entry point pptx-preview uses. Returns a no-op
 *  instance that remembers its host element (so `getDom` is honest) and a disposed flag. */
export function init(dom?: HTMLElement | null): StubChartInstance {
  let disposed = false;
  return {
    setOption: () => undefined,
    dispose: () => {
      disposed = true;
    },
    resize: () => undefined,
    on: () => undefined,
    off: () => undefined,
    clear: () => undefined,
    getDom: () => dom ?? null,
    isDisposed: () => disposed,
  };
}

/** Present so a caller that does `import * as echarts` and checks `echarts.version`
 *  does not read `undefined`. Not used by pptx-preview. */
export const version = "0.0.0-godex-stub";

export default { init, version };
