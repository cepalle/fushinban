// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { AlertTriangle } from 'lucide-react';
import type { ImpactGraphData, ImpactGraphNode } from '../api/types';
import { ImpactGraphAccessibleList } from './graph/ImpactGraphAccessibleList';
import {
  ImpactGraphToolbar,
  type ImpactGraphFilterState,
} from './graph/ImpactGraphToolbar';
import { nodeLink, renderImpactGraphCanvas } from './graph/impactGraphCanvas';
import {
  applyPanDelta,
  clampPan,
  computeImpactGraphLayout,
  computeViewportHeight,
  hitTestLayoutAtClientPoint,
  resetViewport,
  stepZoom,
  zoomAroundClientPoint,
  type ViewportState,
} from './impactGraphLayout';
import { Trans } from '../i18n/Trans';
import { msg, t, useLocale } from '../i18n/i18n';

export type { ImpactGraphFilterState };

interface Props {
  data: ImpactGraphData;
  filter?: ImpactGraphFilterState;
  onFilterChange?: (next: ImpactGraphFilterState) => void;
}

export const ImpactGraph: React.FC<Props> = ({ data, filter, onFilterChange }) => {
  const navigate = useNavigate();
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const containerRef = useRef<HTMLDivElement | null>(null);

  const [hoveredId, setHoveredId] = useState<string | null>(null);
  const [showListFallback, setShowListFallback] = useState(false);
  const [zoom, setZoom] = useState(1);
  const [pan, setPan] = useState({ x: 0, y: 0 });
  const [canvasWidth, setCanvasWidth] = useState(980);
  const [dpr, setDpr] = useState(() =>
    typeof window !== 'undefined' ? window.devicePixelRatio || 1 : 1,
  );
  const [isDark, setIsDark] = useState(() =>
    typeof document !== 'undefined' ? document.documentElement.classList.contains('dark') : true,
  );

  const viewRef = useRef<ViewportState>(resetViewport());
  const sizeRef = useRef({ canvasWidth: 980, viewportHeight: 420 });
  const hoveredIdRef = useRef<string | null>(null);
  const drawFnRef = useRef<(() => void) | null>(null);
  const dragRafRef = useRef<number | null>(null);
  useEffect(() => {
    viewRef.current = { zoom, pan };
    hoveredIdRef.current = hoveredId;
  }, [zoom, pan, hoveredId]);

  const dragRef = useRef<{
    dragging: boolean;
    pointerId: number | null;
    startX: number;
    startY: number;
    origX: number;
    origY: number;
    moved: boolean;
  }>({
    dragging: false,
    pointerId: null,
    startX: 0,
    startY: 0,
    origX: 0,
    origY: 0,
    moved: false,
  });

  // Sync light & dark theme palette dynamically when user toggles theme.
  useEffect(() => {
    if (typeof MutationObserver === 'undefined') return;
    const obs = new MutationObserver(() => {
      setIsDark(document.documentElement.classList.contains('dark'));
    });
    obs.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });
    return () => obs.disconnect();
  }, []);

  useEffect(() => {
    const el = containerRef.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const obs = new ResizeObserver((entries) => {
      const entry = entries[0];
      if (entry && entry.contentRect.width > 0) {
        setCanvasWidth(Math.max(240, Math.floor(entry.contentRect.width)));
      }
      if (typeof window !== 'undefined') {
        const nextDpr = window.devicePixelRatio || 1;
        setDpr((prev) => (prev === nextDpr ? prev : nextDpr));
      }
    });
    obs.observe(el);
    return () => obs.disconnect();
  }, []);

  // Re-sample devicePixelRatio when moving the browser window across monitors.
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return;
    let mql: MediaQueryList | null = null;
    const onChange = () => {
      const nextDpr = window.devicePixelRatio || 1;
      setDpr((prev) => (prev === nextDpr ? prev : nextDpr));
      listen();
    };
    const listen = () => {
      mql?.removeEventListener('change', onChange);
      mql = window.matchMedia(`(resolution: ${window.devicePixelRatio || 1}dppx)`);
      mql.addEventListener('change', onChange);
    };
    listen();
    return () => {
      mql?.removeEventListener('change', onChange);
    };
  }, []);

  const layout = useMemo(() => computeImpactGraphLayout(data), [data]);
  // The canvas holds the titles as drawn: they have to be drawn again in another language.
  const locale = useLocale();
  const viewportHeight = computeViewportHeight(layout.worldHeight);
  useEffect(() => {
    sizeRef.current = { canvasWidth, viewportHeight };
  }, [canvasWidth, viewportHeight]);

  const hoveredRect = hoveredId ? layout.positions.get(hoveredId) ?? null : null;

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    canvas.width = Math.floor(canvasWidth * dpr);
    canvas.height = Math.floor(viewportHeight * dpr);
  }, [canvasWidth, viewportHeight, dpr]);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;

    const draw = () => {
      let ctx: CanvasRenderingContext2D | null = null;
      try {
        ctx = canvas.getContext('2d');
      } catch {
        return;
      }
      if (!ctx) return;

      renderImpactGraphCanvas({
        ctx,
        canvasBackingWidth: canvas.width,
        canvasBackingHeight: canvas.height,
        canvasWidth,
        viewportHeight,
        dpr,
        isDark,
        view: viewRef.current,
        layout,
        edges: data.edges,
        hoveredId: hoveredIdRef.current,
      });
    };

    drawFnRef.current = draw;
    const rafId = window.requestAnimationFrame(draw);
    return () => {
      window.cancelAnimationFrame(rafId);
    };
  }, [canvasWidth, viewportHeight, dpr, data.edges, layout, hoveredId, zoom, pan, isDark, locale]);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const onWheel = (e: WheelEvent) => {
      e.preventDefault();
      const bounds = canvas.getBoundingClientRect();
      const { canvasWidth: cw, viewportHeight: vh } = sizeRef.current;
      const next = zoomAroundClientPoint(
        e.clientX,
        e.clientY,
        bounds,
        cw,
        vh,
        viewRef.current,
        e.deltaY,
      );
      viewRef.current = next;
      setZoom(next.zoom);
      setPan(next.pan);
    };
    canvas.addEventListener('wheel', onWheel, { passive: false });
    return () => {
      canvas.removeEventListener('wheel', onWheel);
    };
  }, []);

  const scheduleDragDraw = useCallback(() => {
    if (dragRafRef.current !== null) return;
    dragRafRef.current = window.requestAnimationFrame(() => {
      dragRafRef.current = null;
      drawFnRef.current?.();
    });
  }, []);

  const hitTest = useCallback(
    (clientX: number, clientY: number): ImpactGraphNode | null => {
      const canvas = canvasRef.current;
      if (!canvas) return null;
      return hitTestLayoutAtClientPoint(
        layout,
        clientX,
        clientY,
        canvas.getBoundingClientRect(),
        canvasWidth,
        viewportHeight,
        viewRef.current,
      );
    },
    [canvasWidth, viewportHeight, layout],
  );

  const windowMoveRef = useRef<((e: PointerEvent) => void) | null>(null);
  const windowUpRef = useRef<((e: PointerEvent) => void) | null>(null);

  const detachWindowDragListeners = useCallback(() => {
    if (windowMoveRef.current) {
      window.removeEventListener('pointermove', windowMoveRef.current);
      windowMoveRef.current = null;
    }
    if (windowUpRef.current) {
      window.removeEventListener('pointerup', windowUpRef.current);
      window.removeEventListener('pointercancel', windowUpRef.current);
      windowUpRef.current = null;
    }
  }, []);

  useEffect(() => {
    return () => {
      detachWindowDragListeners();
      if (dragRafRef.current !== null) {
        window.cancelAnimationFrame(dragRafRef.current);
        dragRafRef.current = null;
      }
    };
  }, [detachWindowDragListeners]);

  const handlePointerDown = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (e.button !== 0) return;
    detachWindowDragListeners();
    dragRef.current = {
      dragging: true,
      pointerId: e.pointerId,
      startX: e.clientX,
      startY: e.clientY,
      origX: viewRef.current.pan.x,
      origY: viewRef.current.pan.y,
      moved: false,
    };

    const onWindowPointerMove = (ev: PointerEvent) => {
      if (!dragRef.current.dragging || dragRef.current.pointerId !== ev.pointerId) return;
      const dx = ev.clientX - dragRef.current.startX;
      const dy = ev.clientY - dragRef.current.startY;
      if (Math.abs(dx) > 3 || Math.abs(dy) > 3) {
        if (!dragRef.current.moved) {
          dragRef.current.moved = true;
          hoveredIdRef.current = null;
          setHoveredId(null);
        }
      }
      const { canvasWidth: cw, viewportHeight: vh } = sizeRef.current;
      const nextPan = clampPan(
        applyPanDelta({ x: dragRef.current.origX, y: dragRef.current.origY }, dx, dy),
        viewRef.current.zoom,
        layout.worldWidth,
        layout.worldHeight,
        cw,
        vh,
      );
      viewRef.current = {
        zoom: viewRef.current.zoom,
        pan: nextPan,
      };
      scheduleDragDraw();
    };

    const onWindowPointerUp = (ev: PointerEvent) => {
      if (!dragRef.current.dragging || dragRef.current.pointerId !== ev.pointerId) return;
      const wasMoved = dragRef.current.moved;
      dragRef.current.dragging = false;
      dragRef.current.pointerId = null;
      detachWindowDragListeners();
      if (wasMoved) {
        setPan({ ...viewRef.current.pan });
      } else {
        const hit = hitTest(ev.clientX, ev.clientY);
        if (hit) {
          void navigate(nodeLink(hit));
        }
      }
    };

    windowMoveRef.current = onWindowPointerMove;
    windowUpRef.current = onWindowPointerUp;
    window.addEventListener('pointermove', onWindowPointerMove);
    window.addEventListener('pointerup', onWindowPointerUp);
    window.addEventListener('pointercancel', onWindowPointerUp);
  };

  const handlePointerMove = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (dragRef.current.dragging) return;
    const hit = hitTest(e.clientX, e.clientY);
    setHoveredId(hit?.id ?? null);
  };

  const resetView = () => {
    const initial = resetViewport();
    setZoom(initial.zoom);
    setPan(initial.pan);
  };

  const rootCandidates = useMemo(() => {
    return [...data.nodes]
      .filter((n) => n.is_problem || n.object_type === 'host')
      .sort((a, b) => Number(b.is_problem) - Number(a.is_problem) || a.label.localeCompare(b.label))
      .slice(0, 60);
  }, [data.nodes]);

  return (
    <div className="space-y-3">
      <ImpactGraphToolbar
        nodeCount={data.nodes.length}
        edgeCount={data.edges.length}
        rootCandidates={rootCandidates}
        filter={filter}
        onFilterChange={onFilterChange}
        zoom={zoom}
        showListFallback={showListFallback}
        onZoomOut={() => setZoom((z) => stepZoom(z, 0.85))}
        onZoomIn={() => setZoom((z) => stepZoom(z, 1.15))}
        onResetView={resetView}
        onToggleListFallback={() => setShowListFallback((v) => !v)}
      />

      {data.truncated && (
        <div
          role="status"
          data-testid="impact-graph-truncated"
          className="flex items-center gap-2 rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-800 dark:text-amber-200"
        >
          <AlertTriangle className="h-4 w-4 shrink-0 text-amber-500" aria-hidden="true" />
          <span>
            <Trans
              message={msg('Showing top {shown} of {total} cluster nodes (root problems and impacts prioritized). Set a {root} node filter to focus on a specific subgraph.')}
              values={{
                shown: <strong>{data.nodes.length}</strong>,
                total: <strong>{data.total_nodes ?? data.nodes.length}</strong>,
                root: <strong>{t('Root')}</strong>,
              }}
            />
          </span>
        </div>
      )}

      <div
        ref={containerRef}
        className="relative overflow-hidden rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950"
      >
        <canvas
          ref={canvasRef}
          data-testid="impact-graph-canvas"
          role="img"
          aria-label={t('Causal impact dependency graph with {nodes} nodes and {edges} edges. Drag to pan, scroll to zoom, click a node to inspect, or open the Accessible Node List for keyboard navigation.', { nodes: data.nodes.length, edges: data.edges.length })}
          style={{ width: '100%', height: `${viewportHeight}px` }}
          className={`block select-none ${hoveredRect ? 'cursor-pointer' : 'cursor-grab active:cursor-grabbing'}`}
          onPointerDown={handlePointerDown}
          onPointerMove={handlePointerMove}
          onPointerLeave={() => {
            if (!dragRef.current.dragging) {
              setHoveredId(null);
            }
          }}
        />

        {hoveredRect && (
          <div className="pointer-events-none absolute top-3 right-3 rounded-xl border border-slate-700 bg-slate-900/95 px-3 py-2 text-xs text-slate-100 shadow-lg space-y-0.5">
            <div className="font-mono font-semibold text-sky-400">
              {hoveredRect.node.host_name}
              {hoveredRect.node.service_desc ? ` / ${hoveredRect.node.service_desc}` : ''}
            </div>
            <div className="font-mono text-[11px] text-slate-300">
              {`state=${hoveredRect.node.state} · BI ${hoveredRect.node.effective_business_impact} · realm=${hoveredRect.node.realm}`}
            </div>
            <div className="text-[10px] text-slate-400">{t('Click node to open details')}</div>
          </div>
        )}
      </div>

      {showListFallback && (
        <ImpactGraphAccessibleList nodes={data.nodes} onHoverNode={setHoveredId} />
      )}
    </div>
  );
};
