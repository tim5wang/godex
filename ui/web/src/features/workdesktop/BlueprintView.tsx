import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Button, Empty, Space, Spin, Tag, Tooltip, Typography } from "antd";
import { CompressOutlined, MinusOutlined, PlusOutlined, ReloadOutlined, ThunderboltOutlined } from "@ant-design/icons";
import { renderMermaidToSvg } from "../../lib/peleRender";
import { architectureFromDerived, buildArchitecture, nextDiagramId, type ArchGraph } from "./blueprintModel";
import type { WorkArchitecture, WorkDelegation, WorkSessionLink } from "../../lib/apiWorkContext";

/**
 * BlueprintView draws the project's ARCHITECTURE, with the work layered on top.
 *
 * The earlier version drew the delegation list as a graph (stream → cards → modules).
 * That was a task breakdown in a diagram's clothes: it changed shape every time the
 * backlog moved, and it never answered "what is this project made of". This version
 * draws the module skeleton always, colours it by the work underneath, and reveals
 * per-module detail only when a module is clicked. The map therefore stays recognisable
 * while the work it carries changes — which is the point of putting architecture first.
 *
 * Zoom/pan is hand-rolled: pele-interactive exposes highlight/pulse/edge-flow but no
 * zoom or pan at all (its README says "No dragging"), so it cannot serve this. The repo
 * already had a pure render helper (peleRender), so the view keeps that and owns the
 * viewport transform: scale plus tx/ty, wheel zooms around the CURSOR so the pixel under
 * the pointer stays put, drag pans with pointer capture, and buttons cover the
 * trackpad-less case. Every control writes the same three numbers, so "reset" can never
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

/**
 * isDescendantOf walks the EXPLICIT parent chain.
 *
 * A prefix test (`path.startsWith(selected + "/")`) works for derived paths, where a child is
 * literally a longer directory path — but a declared child's key is an authored id (`plugins`)
 * whose parent key is a different authored id (`core`). Under the prefix test the declared tree
 * therefore looked flat: selecting a parent dimmed its own children. Walking `parentPath` is
 * the one rule that holds in both modes, and the cycle guard keeps a malformed document from
 * hanging the render.
 */
function isDescendantOf(
  node: { path: string; parentPath: string },
  ancestorPath: string,
  all: ReadonlyArray<{ path: string; parentPath: string }>,
): boolean {
  const byPath = new Map(all.map((item) => [item.path, item]));
  let cursor = node.parentPath;
  const seen = new Set<string>();
  while (cursor) {
    if (cursor === ancestorPath) return true;
    if (seen.has(cursor)) return false;
    seen.add(cursor);
    cursor = byPath.get(cursor)?.parentPath ?? "";
  }
  return false;
}

function clampScale(value: number): number {
  return Math.min(MAX_SCALE, Math.max(MIN_SCALE, value));
}

export function BlueprintView(props: {
  streamTitle: string;
  delegations: WorkDelegation[];
  sessions: WorkSessionLink[];
  nextActions: string[];
  /**
   * The DECLARED architecture, when the stream has one. Passed straight through: the model
   * prefers it over deriving a skeleton, so the frame stays put as the work changes.
   */
  architecture?: WorkArchitecture | null;
  /**
   * Freeze the derived skeleton into a declared document.
   *
   * The derived map is a guess from today's work; this is the only way a user can get from
   * that guess to an authored frame without hand-writing JSON. Without it the declarative
   * path would exist but be unreachable, and the picture would keep reshuffling.
   */
  onDeclare?: (nodes: WorkArchitecture["nodes"]) => void;
  /**
   * Open the tree editor.
   *
   * Kept apart from `onDeclare`: freezing is a one-click conversion of what is already on
   * screen, while editing is a whole-document form. Conflating them would drag a table into
   * the map's own state.
   */
  onEdit?: () => void;
  onOpenCard?: (cardId: string) => void;
  onOpenSession?: (sessionId: string) => void;
  tr: (key: string, vars?: Record<string, string | number>) => string;
  trLabel: (prefix: string, value: string) => string;
}) {
  const { streamTitle, delegations, sessions, nextActions, architecture, onDeclare, onEdit, onOpenCard, onOpenSession, tr, trLabel } = props;

  const graph: ArchGraph = useMemo(
    () => buildArchitecture({ streamTitle, delegations, sessions, nextActions, architecture }),
    [streamTitle, delegations, sessions, nextActions, architecture],
  );

  const viewportRef = useRef<HTMLDivElement | null>(null);
  const canvasRef = useRef<HTMLDivElement | null>(null);
  const [svg, setSvg] = useState<string | null>(null);
  const [svgSize, setSvgSize] = useState<{ width: number; height: number }>({ width: 0, height: 0 });
  const [error, setError] = useState<string | null>(null);
  const [transform, setTransform] = useState<Transform>(INITIAL_TRANSFORM);
  // The box whose work is expanded below the map. `null` means "nothing picked"; `""` is
  // the ROOT node's path, which is a real selection. The two must stay distinct — using
  // "" for both made the root unclickable (selecting it looked identical to not selecting).
  const [selectedPath, setSelectedPath] = useState<string | null>(null);
  // Kept so a failed re-render does not blank a picture the user was reading.
  const lastGoodSource = useRef<string | null>(null);

  useEffect(() => {
    if (graph.empty || !graph.source) return;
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

  // A new architecture means the old zoom may point at nothing, so the transform resets.
  //
  // Keyed on `graph.source` (a string) and NOT on `graph.nodes`: the parent re-creates its
  // arrays on every render, so the memo produces a fresh nodes array each time, and a
  // dependency on it fired this effect on every render — which reset the selection the
  // instant a user picked a module, making the map look completely unclickable. A
  // vanished selection is handled at render time instead (selectedNode simply resolves to
  // undefined and the panel hides), which needs no effect at all.
  useEffect(() => {
    setTransform(INITIAL_TRANSFORM);
  }, [graph.source]);

  const fitWidth = useCallback(() => {
    const viewport = viewportRef.current;
    if (!viewport || !svgSize.width) return;
    const available = viewport.clientWidth - 24;
    if (available <= 0) return;
    setTransform({ scale: clampScale(available / svgSize.width), tx: 0, ty: 0 });
  }, [svgSize.width]);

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
    zoomAt(
      transform.scale * factor,
      (viewport?.clientWidth ?? 0) / 2,
      (viewport?.clientHeight ?? 0) / 2,
    );
  }, [transform.scale, zoomAt]);

  // Wheel is bound manually because React's onWheel is passive: preventDefault there does
  // nothing, and the panel would scroll the dock instead of zooming the map.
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
  // Whether the pointer travelled far enough to count as a pan. Kept SEPARATE from dragRef
  // because endDrag nulls dragRef before the click fires, so reading it there always saw
  // null — which is why every pan also selected whatever node the drag ended over.
  const pannedRef = useRef(false);
  // Which node the gesture STARTED on. Resolved at pointerdown on purpose: setPointerCapture
  // retargets the later click event to the capturing container, so `event.target` inside the
  // click handler is the viewport, not the node — reading it there made every node
  // unclickable (the map rendered perfectly and ignored every click).
  const pressedNodeRef = useRef<string | null>(null);
  const [dragging, setDragging] = useState(false);

  const onPointerDown = (event: React.PointerEvent<HTMLDivElement>) => {
    if (event.button !== 0) return;
    pannedRef.current = false;
    const pressed = (event.target as Element | null)?.closest?.("g.pele-node");
    pressedNodeRef.current = pressed?.getAttribute("data-id") ?? null;
    dragRef.current = { x: event.clientX, y: event.clientY, tx: transform.tx, ty: transform.ty, id: event.pointerId };
    setDragging(true);
    event.currentTarget.setPointerCapture(event.pointerId);
  };
  const onPointerMove = (event: React.PointerEvent<HTMLDivElement>) => {
    const drag = dragRef.current;
    if (!drag || drag.id !== event.pointerId) return;
    const dx = event.clientX - drag.x;
    const dy = event.clientY - drag.y;
    // 3px tolerance: a click is never pixel-perfect, and tripping on 1px would make
    // selecting a node feel unreliable.
    if (Math.abs(dx) > 3 || Math.abs(dy) > 3) pannedRef.current = true;
    setTransform((prev) => ({ ...prev, tx: drag.tx + dx, ty: drag.ty + dy }));
  };
  const endDrag = (event: React.PointerEvent<HTMLDivElement>) => {
    if (dragRef.current?.id !== event.pointerId) return;
    const wasPan = pannedRef.current;
    const pressedNodeId = pressedNodeRef.current;
    dragRef.current = null;
    pressedNodeRef.current = null;
    setDragging(false);
    if (event.currentTarget.hasPointerCapture(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId);
    }
    // Selection is decided HERE, not in a click handler.
    //
    // Measured: with pointer capture set, the sequence is pointerdown(target=text,
    // node=m0_0) then pointerup(target=DIV, node=-), and NO click event is delivered — the
    // down and up land on different elements, so the browser suppresses the click. The
    // handler never ran, which is why the map rendered perfectly and ignored every click.
    // Deciding on pointerup from the id captured at pointerdown is immune to that.
    if (wasPan || !pressedNodeId) return;
    const node = graph.nodes.find((item) => item.id === pressedNodeId);
    if (!node) return;
    // Every box opens its own workload, including the root (the whole project): the panel
    // below the map is the ONE place detail appears, so the canvas never grows text.
    setSelectedPath(node.path);
  };

  // Dimming, not hiding: selecting a module greys out unrelated boxes so the subtree
  // stands out, but the shape of the map stays put — hiding would lose the context.
  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const keep = new Set<string>();
    if (selectedPath === null) {
      canvas.querySelectorAll<SVGGElement>("g.pele-node").forEach((group) => group.classList.remove("bp-dimmed"));
      return;
    }
    for (const node of graph.nodes) {
      // The root is the frame, so it always stays legible.
      if (node.kind === "root" || node.path === selectedPath || isDescendantOf(node, selectedPath, graph.nodes)) {
        keep.add(node.id);
      }
    }
    canvas.querySelectorAll<SVGGElement>("g.pele-node").forEach((group) => {
      const nodeId = group.getAttribute("data-id") ?? "";
      group.classList.toggle("bp-dimmed", !keep.has(nodeId));
    });
  }, [selectedPath, svg, graph.nodes]);

  const workload = selectedPath === null ? undefined : graph.workload[selectedPath];
  const selectedNode = selectedPath === null ? undefined : graph.nodes.find((node) => node.path === selectedPath);

  if (graph.empty) {
    return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={tr("blueprintEmpty")} />;
  }
  if (error) {
    return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={tr("blueprintRenderFailed")} />;
  }

  return (
    <div className="wd-blueprint">
      <div className="wd-blueprint-toolbar">
        <Space size={6} wrap>
          <Typography.Text type="secondary" className="wd-blueprint-hint">{tr("blueprintPickModule")}</Typography.Text>
          {/* Where the skeleton came from is load-bearing information: a derived map is a
              picture of today's work, not the structure of the project, and a reader must
              not mistake one for the other. */}
          <Typography.Text
            type="secondary"
            className="wd-blueprint-origin"
            data-testid="wd-blueprint-origin"
            data-origin={graph.origin}
          >
            {graph.origin === "declared"
              ? tr("blueprintDeclaredNotice", { revision: architecture?.revision ?? 1 })
              : tr("blueprintDerivedNotice")}
          </Typography.Text>
          {graph.origin === "derived" && onDeclare ? (
            <Button
              size="small"
              type="link"
              data-testid="wd-blueprint-declare"
              onClick={() => onDeclare(architectureFromDerived(graph).nodes)}
            >
              {tr("blueprintDeclare")}
            </Button>
          ) : null}
          {/* Editing is offered in BOTH modes: a declared tree needs maintenance as work moves,
              and a derived map is the starting point most authors will want to correct rather
              than freeze verbatim. */}
          {onEdit ? (
            <Button size="small" type="link" data-testid="wd-blueprint-edit" onClick={onEdit}>
              {tr("blueprintEdit")}
            </Button>
          ) : null}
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
            <Button size="small" type="text" icon={<ReloadOutlined />} aria-label={tr("blueprintReset")} onClick={() => { setTransform(INITIAL_TRANSFORM); setSelectedPath(null); }} />
          </Tooltip>
        </Space>
      </div>
      <div
        ref={viewportRef}
        className={`wd-blueprint-viewport${dragging ? " wd-blueprint-dragging" : ""}`}
        data-testid="wd-blueprint-viewport"
        data-scale={transform.scale.toFixed(2)}
        data-selected={selectedPath === null ? "none" : selectedPath === "" ? "root" : selectedPath}
        onPointerDown={onPointerDown}
        onPointerMove={onPointerMove}
        onPointerUp={endDrag}
        onPointerCancel={endDrag}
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

      {/* The click-through panel: what is happening inside ONE module. This is the part
          that ties architecture to work — the map says WHERE, this says WHO and WHAT. */}
      {selectedNode ? (
        <div className="wd-blueprint-panel" data-testid="wd-blueprint-panel" data-path={selectedPath === "" ? "root" : selectedPath}>
          <div className="wd-blueprint-panel-head">
            <Space size={6} align="center">
              <Tag color={selectedNode.activeCount > 0 ? "processing" : "default"}>{selectedNode.name || tr("blueprintLegendStream")}</Tag>
              <Typography.Text type="secondary">
                {tr("blueprintModuleCounts", { tasks: selectedNode.taskCount, active: selectedNode.activeCount })}
              </Typography.Text>
            </Space>
            <Button size="small" type="link" onClick={() => setSelectedPath(null)}>{tr("blueprintBackToAll")}</Button>
          </div>

          <div className="wd-blueprint-panel-section">
            <div className="wd-muted">{tr("blueprintLegendCard")}</div>
            {workload?.tasks.length ? (
              <ul className="wd-blueprint-list">
                {workload.tasks.map((task) => (
                  <li key={task.cardId}>
                    <button
                      type="button"
                      className="wd-blueprint-item"
                      onClick={() => onOpenCard?.(task.cardId)}
                      title={task.title}
                    >
                      <span className={`wd-blueprint-dot wd-blueprint-${task.statusClass}`} aria-hidden="true" />
                      <span className="wd-blueprint-item-label">{task.title}</span>
                      <span className="wd-blueprint-item-state">{trLabel("cardStatus", task.status)}</span>
                    </button>
                  </li>
                ))}
              </ul>
            ) : <Typography.Text type="secondary">{tr("blueprintNoWork")}</Typography.Text>}
          </div>

          <div className="wd-blueprint-panel-section">
            <div className="wd-muted">{tr("blueprintLegendWorker")}</div>
            {workload?.workers.length ? (
              <ul className="wd-blueprint-list">
                {workload.workers.map((worker) => (
                  <li key={worker.sessionId}>
                    <button
                      type="button"
                      className="wd-blueprint-item"
                      onClick={() => onOpenSession?.(worker.sessionId)}
                      title={worker.topic}
                    >
                      <span className={`wd-blueprint-dot wd-blueprint-${worker.statusClass}`} aria-hidden="true" />
                      <span className="wd-blueprint-item-label">{worker.topic}</span>
                      <ThunderboltOutlined aria-hidden="true" className="wd-blueprint-item-icon" />
                    </button>
                  </li>
                ))}
              </ul>
            ) : <Typography.Text type="secondary">{tr("blueprintNoWorker")}</Typography.Text>}
          </div>
        </div>
      ) : null}
    </div>
  );
}
