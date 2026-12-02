import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Button, Spin, Tooltip } from "antd";
import { CompressOutlined, MinusOutlined, PlusOutlined } from "@ant-design/icons";
import { renderMermaidToSvg } from "../../lib/peleRender";
import { BP_STATUS_CLASS, neighbourhood, nextDiagramId, type Blueprint } from "./blueprintModel";
import "./blueprint.css";

/**
 * BlueprintCanvas draws one Blueprint and owns its viewport.
 *
 * It opens FITTED: the whole flow is on screen before anything is clicked, and the box is
 * exactly as tall as the fitted picture. A map that opens at 100% inside a fixed-height box
 * shows either a corner of the diagram or mostly blank space, and both defeat the point of
 * a picture that is supposed to be read at a glance.
 *
 * Zoom/pan is hand-rolled because pele has none: scale plus tx/ty, wheel zooms around the
 * cursor, drag pans with pointer capture. Selection is decided on pointerup from the node
 * captured at pointerdown — with capture set, down and up land on different elements and the
 * browser delivers no click at all.
 */

const MIN_SCALE = 0.2;
const MAX_SCALE = 3;
const ZOOM_STEP = 1.2;
const PAD = 12;

interface Transform { scale: number; tx: number; ty: number }

const clampScale = (value: number) => Math.min(MAX_SCALE, Math.max(MIN_SCALE, value));

export function BlueprintCanvas(props: {
  blueprint: Blueprint;
  /** Tallest the box may grow; a taller picture pans inside it. */
  maxHeight: number;
  selectedId?: string | null;
  onSelect?: (id: string | null) => void;
  labels: { zoomIn: string; zoomOut: string; fit: string; rendering: string; failed: string };
}) {
  const { blueprint, maxHeight, selectedId = null, onSelect, labels } = props;
  const viewportRef = useRef<HTMLDivElement | null>(null);
  const canvasRef = useRef<HTMLDivElement | null>(null);
  const [svg, setSvg] = useState<{ markup: string; width: number; height: number } | null>(null);
  const [failed, setFailed] = useState(false);
  // One object per render result: a fresh `{__html}` each render makes React assign innerHTML
  // again, which silently wipes the state classes painted onto frames and arrows below.
  const html = useMemo(() => ({ __html: svg?.markup ?? "" }), [svg]);
  const [transform, setTransform] = useState<Transform>({ scale: 1, tx: PAD, ty: PAD });
  const [width, setWidth] = useState(0);

  useEffect(() => {
    if (!blueprint.source) return undefined;
    let cancelled = false;
    renderMermaidToSvg(blueprint.source, { idPrefix: nextDiagramId(), responsive: false })
      .then((rendered) => {
        if (cancelled) return;
        setSvg({ markup: rendered.svg, width: rendered.width, height: rendered.height });
        setFailed(false);
      })
      // A failed re-render keeps the last good picture; only a first failure shows an error.
      .catch(() => { if (!cancelled) setFailed(true); });
    return () => { cancelled = true; };
  }, [blueprint.source]);

  useEffect(() => {
    const viewport = viewportRef.current;
    if (!viewport || typeof ResizeObserver === "undefined") return undefined;
    const observer = new ResizeObserver(() => setWidth(viewport.clientWidth));
    observer.observe(viewport);
    setWidth(viewport.clientWidth);
    return () => observer.disconnect();
  }, []);

  // Fit the whole picture, never above 100%: enlarging a small diagram to fill the dock only
  // makes three boxes look like a poster. Width decides; height joins in for a tall diagram,
  // but only down to half size — below that the labels stop being readable, and a picture
  // that has to be panned is better than one that cannot be read.
  const fitScale = svg && width > PAD * 2
    ? clampScale(Math.min(1, (width - PAD * 2) / svg.width, Math.max(0.5, (maxHeight - PAD * 2) / svg.height)))
    : 1;
  const fit = useCallback(() => {
    if (!svg || !width) return;
    setTransform({ scale: fitScale, tx: Math.max(PAD, (width - svg.width * fitScale) / 2), ty: PAD });
  }, [svg, width, fitScale]);
  // Refit when the structure or the box changes, not when a state colour does — a status
  // mark must not throw away the zoom someone is reading at.
  const shapeKey = `${blueprint.nodes.length}:${blueprint.edges.length}:${svg?.width ?? 0}:${width}`;
  // eslint-disable-next-line react-hooks/exhaustive-deps -- `fit` is derived from shapeKey's parts
  useEffect(() => { fit(); }, [shapeKey]);

  const zoomBy = (factor: number) => {
    const viewport = viewportRef.current;
    const originX = (viewport?.clientWidth ?? 0) / 2;
    const originY = (viewport?.clientHeight ?? 0) / 2;
    setTransform((prev) => {
      const scale = clampScale(prev.scale * factor);
      const ratio = scale / prev.scale;
      return { scale, tx: originX - (originX - prev.tx) * ratio, ty: originY - (originY - prev.ty) * ratio };
    });
  };

  // Bound manually: React's onWheel is passive, so preventDefault there does nothing. Only a
  // pinch or ctrl/cmd+wheel zooms — a plain scroll must keep scrolling the dock, or the map
  // becomes a trap in the middle of the page.
  useEffect(() => {
    const viewport = viewportRef.current;
    if (!viewport) return undefined;
    const onWheel = (event: WheelEvent) => {
      if (!event.ctrlKey && !event.metaKey) return;
      event.preventDefault();
      const rect = viewport.getBoundingClientRect();
      const factor = event.deltaY < 0 ? ZOOM_STEP : 1 / ZOOM_STEP;
      setTransform((prev) => {
        const scale = clampScale(prev.scale * factor);
        const ratio = scale / prev.scale;
        const originX = event.clientX - rect.left;
        const originY = event.clientY - rect.top;
        return { scale, tx: originX - (originX - prev.tx) * ratio, ty: originY - (originY - prev.ty) * ratio };
      });
    };
    viewport.addEventListener("wheel", onWheel, { passive: false });
    return () => viewport.removeEventListener("wheel", onWheel);
  }, []);

  const dragRef = useRef<{ x: number; y: number; tx: number; ty: number; id: number; node: string | null; panned: boolean } | null>(null);
  const [dragging, setDragging] = useState(false);
  const onPointerDown = (event: React.PointerEvent<HTMLDivElement>) => {
    if (event.button !== 0 || (event.target as Element | null)?.closest?.(".wd-bp-zoom")) return;
    const pressed = (event.target as Element | null)?.closest?.("g.pele-node, g.pele-cluster");
    dragRef.current = { x: event.clientX, y: event.clientY, tx: transform.tx, ty: transform.ty, id: event.pointerId, node: pressed?.getAttribute("data-id") ?? null, panned: false };
    setDragging(true);
    event.currentTarget.setPointerCapture(event.pointerId);
  };
  const onPointerMove = (event: React.PointerEvent<HTMLDivElement>) => {
    const drag = dragRef.current;
    if (!drag || drag.id !== event.pointerId) return;
    const dx = event.clientX - drag.x;
    const dy = event.clientY - drag.y;
    // 3px tolerance: a click is never pixel-perfect.
    if (Math.abs(dx) > 3 || Math.abs(dy) > 3) drag.panned = true;
    if (drag.panned) setTransform((prev) => ({ ...prev, tx: drag.tx + dx, ty: drag.ty + dy }));
  };
  const endDrag = (event: React.PointerEvent<HTMLDivElement>) => {
    const drag = dragRef.current;
    if (!drag || drag.id !== event.pointerId) return;
    dragRef.current = null;
    setDragging(false);
    if (event.currentTarget.hasPointerCapture(event.pointerId)) event.currentTarget.releasePointerCapture(event.pointerId);
    if (drag.panned || !onSelect) return;
    const node = blueprint.nodes.find((item) => item.mid === drag.node);
    // Clicking empty canvas clears the selection, which is the obvious way back to the whole.
    onSelect(node ? (node.id === selectedId ? null : node.id) : null);
  };

  // Paint what Mermaid syntax cannot carry: frame and arrow states, and the dimming of
  // everything outside the selected box's neighbourhood.
  useLayoutEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas || !svg) return;
    const keep = selectedId ? neighbourhood(blueprint, selectedId) : null;
    const states = Object.values(BP_STATUS_CLASS);
    const paint = (element: Element, status: string, dimmed: boolean, selected = false) => {
      element.classList.remove(...states);
      element.classList.add(status);
      element.classList.toggle("bp-dimmed", dimmed);
      element.classList.toggle("bp-selected", selected);
    };
    for (const node of blueprint.nodes) {
      const element = canvas.querySelector(`g.pele-${node.group ? "cluster" : "node"}[data-id="${node.mid}"]`);
      if (element) paint(element, BP_STATUS_CLASS[node.status], !!keep && !keep.has(node.id), node.id === selectedId);
    }
    for (const edge of blueprint.edges) {
      const dimmed = !!keep && !(keep.has(edge.from) && keep.has(edge.to));
      canvas.querySelectorAll(`g.pele-edge[data-id="${edge.domId}"], g.pele-edge-label[data-id="${edge.domId}"]`)
        .forEach((element) => paint(element, BP_STATUS_CLASS[edge.status], dimmed));
    }
  }, [blueprint, selectedId, svg]);

  // Nothing declared, nothing to draw — and no spinner waiting for a render that never starts.
  if (blueprint.empty) return null;
  const height = svg ? Math.min(maxHeight, Math.ceil(svg.height * fitScale) + PAD * 2) : 120;
  return (
    <div
      ref={viewportRef}
      className={`wd-bp-viewport${dragging ? " wd-bp-dragging" : ""}`}
      style={{ height }}
      data-testid="wd-blueprint-viewport"
      data-scale={transform.scale.toFixed(2)}
      data-selected={selectedId ?? "none"}
      onPointerDown={onPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={endDrag}
      onPointerCancel={endDrag}
    >
      {svg ? (
        <div
          ref={canvasRef}
          className="wd-bp-canvas"
          style={{ transform: `translate(${transform.tx}px, ${transform.ty}px) scale(${transform.scale})` }}
          // Safe by construction: pele escapes diagram text and filters links/styles, and
          // every label passes through safeLabel() in the model.
          dangerouslySetInnerHTML={html}
        />
      ) : (
        <div className="wd-bp-loading">{failed ? labels.failed : <><Spin size="small" /> {labels.rendering}</>}</div>
      )}
      <div className="wd-bp-zoom">
        <Tooltip title={labels.zoomOut}><Button size="small" type="text" icon={<MinusOutlined />} aria-label={labels.zoomOut} onClick={() => zoomBy(1 / ZOOM_STEP)} /></Tooltip>
        <Tooltip title={labels.zoomIn}><Button size="small" type="text" icon={<PlusOutlined />} aria-label={labels.zoomIn} onClick={() => zoomBy(ZOOM_STEP)} /></Tooltip>
        <Tooltip title={labels.fit}><Button size="small" type="text" icon={<CompressOutlined />} aria-label={labels.fit} onClick={fit} /></Tooltip>
      </div>
    </div>
  );
}
