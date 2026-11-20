import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Alert, Button, Empty, Space, Spin, Tooltip, Typography } from "antd";
import { CompressOutlined, MinusOutlined, PlusOutlined, ReloadOutlined } from "@ant-design/icons";
import { renderMermaidToSvg } from "../../lib/peleRender";
import { buildBlueprint, nextDiagramId, type BlueprintGraph, type BlueprintNodeKind } from "./blueprintModel";
import type { WorkDelegation, WorkResource, WorkSessionLink } from "../../lib/apiWorkContext";

/**
 * BlueprintView draws the desktop's architecture as ONE zoomable map.
 *
 * Why zoom/pan is hand-rolled instead of using pele-interactive: that wrapper adds
 * highlight/pulse/edge-flow, but it exposes no zoom or pan at all (its own README says
 * "No dragging"), so it cannot satisfy the "zoomable, focus-position adjustable" need.
 * The repo already had a pure render helper (peleRender), so the view keeps that and
 * owns the viewport transform itself — a few dozen lines, no new dependency, and the
 * transform is plain React state, which makes it testable.
 *
 * The transform model is deliberately small: `scale` plus `tx`/`ty` on one wrapper.
 * Wheel zooms around the CURSOR (zooming around the origin makes the thing you are
 * looking at slide away), drag pans, and the buttons cover the cases a trackpad-less
 * user hits. Every one of those writes the same three numbers, so "reset" can never
 * disagree with where the picture actually is.
 */

const MIN_SCALE = 0.3;
const MAX_SCALE = 3;
const ZOOM_STEP = 1.2;

interface Transform {
  scale: number;
  tx: number;
  ty: number;
}

const INITIAL_TRANSFORM: Transform = { scale: 1, tx: 0, ty: 0 };

function clampScale(value: number): number {
  return Math.min(MAX_SCALE, Math.max(MIN_SCALE, value));
}

export function BlueprintView(props: {
  streamTitle: string;
  delegations: WorkDelegation[];
  resources: WorkResource[];
  sessions: WorkSessionLink[];
  nextActions: string[];
  onOpenCard?: (cardId: string) => void;
  onOpenSession?: (sessionId: string) => void;
  tr: (key: string, vars?: Record<string, string | number>) => string;
  trLabel: (prefix: string, value: string) => string;
}) {
  const { streamTitle, delegations, resources, sessions, nextActions, onOpenCard, onOpenSession, tr } = props;

  const graph: BlueprintGraph = useMemo(
    () => buildBlueprint({ streamTitle, delegations, resources, sessions, nextActions }),
    [streamTitle, delegations, resources, sessions, nextActions],
  );

  const viewportRef = useRef<HTMLDivElement | null>(null);
  const canvasRef = useRef<HTMLDivElement | null>(null);
  const [svg, setSvg] = useState<string | null>(null);
  const [svgSize, setSvgSize] = useState<{ width: number; height: number }>({ width: 0, height: 0 });
  const [error, setError] = useState<string | null>(null);
  const [transform, setTransform] = useState<Transform>(INITIAL_TRANSFORM);
  const [focusedKind, setFocusedKind] = useState<BlueprintNodeKind | null>(null);
  // Kept so a failed re-render does not blank a picture the user was reading.
  const lastGoodSource = useRef<string | null>(null);

  useEffect(() => {
    if (graph.empty) return;
    let cancelled = false;
    setError(null);
    (async () => {
      try {
        const rendered = await renderMermaidToSvg(graph.source, {
          idPrefix: nextDiagramId(),
          // Natural size on purpose: the viewport owns scaling, so Pele must not also
          // squeeze the SVG to the container — two scalers fight and labels blur.
          responsive: false,
        });
        if (cancelled) return;
        setSvg(rendered.svg);
        setSvgSize({ width: rendered.width, height: rendered.height });
        lastGoodSource.current = graph.source;
      } catch (err) {
        if (cancelled) return;
        if (lastGoodSource.current === null) {
          setError(err instanceof Error ? err.message : String(err));
        }
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [graph.source, graph.empty]);

  // A new graph means the old zoom may be pointing at nothing. Reset rather than carry
  // a transform over to a different picture.
  useEffect(() => {
    setTransform(INITIAL_TRANSFORM);
    setFocusedKind(null);
  }, [graph.source]);

  const fitWidth = useCallback(() => {
    const viewport = viewportRef.current;
    if (!viewport || !svgSize.width) return;
    const available = viewport.clientWidth - 24;
    if (available <= 0) return;
    const scale = clampScale(available / svgSize.width);
    setTransform({ scale, tx: 0, ty: 0 });
  }, [svgSize.width]);

  // Zoom around a point in viewport coordinates, so the pixel under the cursor stays put.
  const zoomAt = useCallback((nextScaleRaw: number, originX: number, originY: number) => {
    setTransform((prev) => {
      const nextScale = clampScale(nextScaleRaw);
      const ratio = nextScale / prev.scale;
      return {
        scale: nextScale,
        tx: originX - (originX - prev.tx) * ratio,
        ty: originY - (originY - prev.ty) * ratio,
      };
    });
  }, []);

  const zoomBy = useCallback((factor: number) => {
    const viewport = viewportRef.current;
    const width = viewport?.clientWidth ?? 0;
    const height = viewport?.clientHeight ?? 0;
    zoomAt(transform.scale * factor, width / 2, height / 2);
  }, [transform.scale, zoomAt]);

  // Wheel is bound manually because React's onWheel is passive: preventDefault there
  // does nothing, and the panel would scroll the dock instead of zooming the map.
  useEffect(() => {
    const viewport = viewportRef.current;
    if (!viewport) return undefined;
    const onWheel = (event: WheelEvent) => {
      if (!event.ctrlKey && !event.metaKey && Math.abs(event.deltaY) < 2) return;
      event.preventDefault();
      const rect = viewport.getBoundingClientRect();
      const factor = event.deltaY < 0 ? ZOOM_STEP : 1 / ZOOM_STEP;
      setTransform((prev) => {
        const nextScale = clampScale(prev.scale * factor);
        const ratio = nextScale / prev.scale;
        const originX = event.clientX - rect.left;
        const originY = event.clientY - rect.top;
        return {
          scale: nextScale,
          tx: originX - (originX - prev.tx) * ratio,
          ty: originY - (originY - prev.ty) * ratio,
        };
      });
    };
    viewport.addEventListener("wheel", onWheel, { passive: false });
    return () => viewport.removeEventListener("wheel", onWheel);
  }, []);

  // Drag to pan. Pointer capture keeps the drag alive when the cursor leaves the box,
  // which is the difference between a usable pan and one that stops at the edge.
  const dragRef = useRef<{ x: number; y: number; tx: number; ty: number; id: number } | null>(null);
  const [dragging, setDragging] = useState(false);

  const onPointerDown = (event: React.PointerEvent<HTMLDivElement>) => {
    if (event.button !== 0) return;
    dragRef.current = { x: event.clientX, y: event.clientY, tx: transform.tx, ty: transform.ty, id: event.pointerId };
    setDragging(true);
    event.currentTarget.setPointerCapture(event.pointerId);
  };
  const onPointerMove = (event: React.PointerEvent<HTMLDivElement>) => {
    const drag = dragRef.current;
    if (!drag || drag.id !== event.pointerId) return;
    setTransform((prev) => ({ ...prev, tx: drag.tx + (event.clientX - drag.x), ty: drag.ty + (event.clientY - drag.y) }));
  };
  const endDrag = (event: React.PointerEvent<HTMLDivElement>) => {
    if (dragRef.current?.id === event.pointerId) {
      dragRef.current = null;
      setDragging(false);
      if (event.currentTarget.hasPointerCapture(event.pointerId)) {
        event.currentTarget.releasePointerCapture(event.pointerId);
      }
    }
  };

  // Click routing: the SVG is inserted as markup, so the handler reads pele's own
  // `data-id` off the closest node group instead of binding per-node listeners.
  const handleCanvasClick = (event: React.MouseEvent<HTMLDivElement>) => {
    const target = event.target as Element | null;
    const group = target?.closest?.("g.pele-node");
    if (!group) return;
    const nodeId = group.getAttribute("data-id") ?? "";
    const node = graph.nodes.find((item) => item.id === nodeId);
    if (!node) return;
    if (node.kind === "card" && node.refId && onOpenCard) onOpenCard(node.refId);
    else if (node.kind === "worker" && node.refId && onOpenSession) onOpenSession(node.refId);
    // Stream/module nodes carry no jump target: they are the map's frame, and faking a
    // destination for them would teach the user that clicking does nothing.
  };

  // Focusing a kind dims everything else. Done with a class on the node group because
  // pele owns the SVG internals; adding a second SVG renderer for this would drift.
  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const groups = canvas.querySelectorAll<SVGGElement>("g.pele-node");
    groups.forEach((group) => {
      const nodeId = group.getAttribute("data-id") ?? "";
      const node = graph.nodes.find((item) => item.id === nodeId);
      const on = !focusedKind || node?.kind === focusedKind;
      group.classList.toggle("bp-dimmed", !on);
    });
  }, [focusedKind, svg, graph.nodes]);

  if (graph.empty) {
    return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={tr("blueprintEmpty")} />;
  }
  if (error) {
    return <Alert type="warning" showIcon title={tr("blueprintRenderFailed")} description={error} />;
  }

  return (
    <div className="wd-blueprint">
      <div className="wd-blueprint-toolbar">
        <Space size={4} wrap>
          {/* Legend doubles as a focus control and a progress readout: the count is the
              same number the stream node shows, so the two cannot disagree. */}
          {(["card", "worker", "module"] as BlueprintNodeKind[]).map((kind) => {
            const count = graph.nodes.filter((node) => node.kind === kind).length;
            if (!count) return null;
            const active = focusedKind === kind;
            return (
              <Tooltip key={kind} title={tr("blueprintFocusHint")}>
                <button
                  type="button"
                  className={`wd-blueprint-chip${active ? " wd-blueprint-chip-active" : ""}`}
                  aria-pressed={active}
                  onClick={() => setFocusedKind((prev) => (prev === kind ? null : kind))}
                >
                  {tr(kind === "card" ? "blueprintLegendCard" : kind === "worker" ? "blueprintLegendWorker" : "blueprintLegendModule")}
                  <span className="wd-blueprint-chip-count">{count}</span>
                </button>
              </Tooltip>
            );
          })}
        </Space>
        <Space size={2}>
          <Tooltip title={tr("blueprintZoomOut")}>
            <Button size="small" type="text" icon={<MinusOutlined />} aria-label={tr("blueprintZoomOut")} onClick={() => zoomBy(1 / ZOOM_STEP)} />
          </Tooltip>
          <span className="wd-blueprint-scale" aria-live="polite">{Math.round(transform.scale * 100)}%</span>
          <Tooltip title={tr("blueprintZoomIn")}>
            <Button size="small" type="text" icon={<PlusOutlined />} aria-label={tr("blueprintZoomIn")} onClick={() => zoomBy(ZOOM_STEP)} />
          </Tooltip>
          <Tooltip title={tr("blueprintFit")}>
            <Button size="small" type="text" icon={<CompressOutlined />} aria-label={tr("blueprintFit")} onClick={fitWidth} />
          </Tooltip>
          <Tooltip title={tr("blueprintReset")}>
            <Button size="small" type="text" icon={<ReloadOutlined />} aria-label={tr("blueprintReset")} onClick={() => { setTransform(INITIAL_TRANSFORM); setFocusedKind(null); }} />
          </Tooltip>
        </Space>
      </div>
      <div
        ref={viewportRef}
        className={`wd-blueprint-viewport${dragging ? " wd-blueprint-dragging" : ""}`}
        data-testid="wd-blueprint-viewport"
        data-scale={transform.scale.toFixed(2)}
        onPointerDown={onPointerDown}
        onPointerMove={onPointerMove}
        onPointerUp={endDrag}
        onPointerCancel={endDrag}
        onClick={handleCanvasClick}
      >
        {svg ? (
          <div
            ref={canvasRef}
            className="wd-blueprint-canvas"
            style={{ transform: `translate(${transform.tx}px, ${transform.ty}px) scale(${transform.scale})` }}
            // Safe by construction: pele escapes diagram text and filters links/styles,
            // and every label is our own data passed through mermaidLabel().
            dangerouslySetInnerHTML={{ __html: svg }}
          />
        ) : (
          <div className="wd-blueprint-loading">
            <Spin size="small" /> <Typography.Text type="secondary">{tr("blueprintRendering")}</Typography.Text>
          </div>
        )}
      </div>
    </div>
  );
}
