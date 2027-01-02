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
import {
  nodeLink,
  renderImpactGraphCanvas,
  renderImpactMinimap,
} from './graph/impactGraphCanvas';
import {
  applyPanDelta,
  centerOnNode,
  clampPan,
  computeImpactGraphLayout,
  computeViewportHeight,
  findMatchingNodes,
  fitViewportToBounds,
  hitTestLayoutAtClientPoint,
  impactNodeIdForObject,
  minimapPointToPan,
  resetViewport,
  stepZoom,
  zoomAroundClientPoint,
  type ViewportState,
} from './impactGraphLayout';
import { inspectObject } from './inspector/inspectTarget';
import { useInspector } from './inspector/useInspector';
import { StateBadge } from './StateBadge';
import { Trans } from '../i18n/Trans';
import { msg, t, useLocale } from '../i18n/i18n';

export type { ImpactGraphFilterState };

const MINIMAP_W = 176;
const MINIMAP_H = 100;

interface Props {
  data: ImpactGraphData;
  realms?: readonly string[];
  filter?: ImpactGraphFilterState;
  onFilterChange?: (next: ImpactGraphFilterState) => void;
}

export const ImpactGraph: React.FC<Props> = ({ data, realms, filter, onFilterChange }) => {
  const navigate = useNavigate();
  const { target: inspectedTarget, inspect } = useInspector();
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const minimapRef = useRef<HTMLCanvasElement | null>(null);
  const containerRef = useRef<HTMLDivElement | null>(null);

  const [hoveredId, setHoveredId] = useState<string | null>(null);
  const [showListFallback, setShowListFallback] = useState(false);
  const [showMinimap, setShowMinimap] = useState(true);
  const [findQuery, setFindQuery] = useState('');
  const [findIndex, setFindIndex] = useState(0);
  const [zoom, setZoom] = useState(1);
  const [pan, setPan] = useState({ x: 0, y: 0 });
  const [canvasWidth, setCanvasWidth] = useState(980);
  const [dpr, setDpr] = useState(() =>
    typeof window !== 'undefined' ? window.devicePixelRatio || 1 : 1,
  );
  const [isDark, setIsDark] = useState(() =>
    typeof document !== 'undefined' ? document.documentElement.classList.contains('dark') : true,
  );

  const layout = useMemo(() => computeImpactGraphLayout(data), [data]);
  const locale = useLocale();
  const viewportHeight = computeViewportHeight(layout.worldHeight);

  const inspectedNodeId = useMemo(() => {
    if (inspectedTarget?.kind !== 'object') return null;
    const candidate = impactNodeIdForObject(inspectedTarget.host, inspectedTarget.service);
    return layout.positions.has(candidate) ? candidate : null;
  }, [inspectedTarget, layout.positions]);

  const findMatches = useMemo(
    () => findMatchingNodes(data.nodes, findQuery),
    [data.nodes, findQuery],
  );
  const activeFindIndex = findMatches.length > 0 ? findIndex % findMatches.length : 0;
  const activeFindNode = findMatches[activeFindIndex] ?? null;
  const highlightId = activeFindNode?.id ?? null;

  const viewRef = useRef<ViewportState>(resetViewport());
  const sizeRef = useRef({ canvasWidth: 980, viewportHeight: 420 });
  const hoveredIdRef = useRef<string | null>(null);
  const selectedIdRef = useRef<string | null>(null);
  const highlightIdRef = useRef<string | null>(null);
  const drawFnRef = useRef<(() => void) | null>(null);
  const dragRafRef = useRef<number | null>(null);
  const minimapDraggingRef = useRef(false);

  useEffect(() => {
    viewRef.current = { zoom, pan };
    hoveredIdRef.current = hoveredId;
    selectedIdRef.current = inspectedNodeId;
    highlightIdRef.current = highlightId;
  }, [zoom, pan, hoveredId, inspectedNodeId, highlightId]);

  useEffect(() => {
    sizeRef.current = { canvasWidth, viewportHeight };
  }, [canvasWidth, viewportHeight]);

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

  const applyViewport = useCallback((next: ViewportState) => {
    viewRef.current = next;
    setZoom(next.zoom);
    setPan(next.pan);
  }, []);

  // Auto-fit bounds only when filters change or on initial non-empty load (never on background polls).
  const filterSignature = `${filter?.root ?? ''}|${filter?.radius ?? ''}|${filter?.maxNodes ?? ''}|${filter?.realm ?? ''}|${filter?.problemsOnly ? '1' : '0'}`;
  const lastFittedSigRef = useRef<string>('');
  useEffect(() => {
    if (data.nodes.length === 0) return;
    if (lastFittedSigRef.current === filterSignature) return;
    lastFittedSigRef.current = filterSignature;
    const fitted = fitViewportToBounds(layout, canvasWidth, viewportHeight);
    applyViewport(fitted);
  }, [filterSignature, data.nodes.length, layout, canvasWidth, viewportHeight, applyViewport]);

  const hoveredRect = hoveredId ? layout.positions.get(hoveredId) ?? null : null;

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    canvas.width = Math.floor(canvasWidth * dpr);
    canvas.height = Math.floor(viewportHeight * dpr);
  }, [canvasWidth, viewportHeight, dpr]);

  useEffect(() => {
    const mm = minimapRef.current;
    if (!mm) return;
    mm.width = Math.floor(MINIMAP_W * dpr);
    mm.height = Math.floor(MINIMAP_H * dpr);
  }, [dpr, showMinimap]);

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
      if (!ctx || typeof ctx.setTransform !== 'function') return;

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
        selectedId: selectedIdRef.current,
        highlightId: highlightIdRef.current,
      });

      const mm = minimapRef.current;
      if (mm) {
        try {
          const mmCtx = mm.getContext('2d');
          if (mmCtx && typeof mmCtx.setTransform === 'function') {
            renderImpactMinimap({
              ctx: mmCtx,
              width: MINIMAP_W,
              height: MINIMAP_H,
              dpr,
              isDark,
              layout,
              view: viewRef.current,
              canvasWidth,
              viewportHeight,
              selectedId: selectedIdRef.current,
              highlightId: highlightIdRef.current,
            });
          }
        } catch {
          // ignore jsdom canvas stub
        }
      }
    };

    drawFnRef.current = draw;
    const rafId = window.requestAnimationFrame(draw);
    return () => {
      window.cancelAnimationFrame(rafId);
    };
  }, [
    canvasWidth,
    viewportHeight,
    dpr,
    data.edges,
    layout,
    hoveredId,
    inspectedNodeId,
    highlightId,
    zoom,
    pan,
    isDark,
    locale,
    showMinimap,
  ]);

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
      applyViewport(next);
    };
    canvas.addEventListener('wheel', onWheel, { passive: false });
    return () => {
      canvas.removeEventListener('wheel', onWheel);
    };
  }, [applyViewport]);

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
  const windowCancelRef = useRef<((e: PointerEvent) => void) | null>(null);

  const detachWindowDragListeners = useCallback(() => {
    if (windowMoveRef.current) {
      window.removeEventListener('pointermove', windowMoveRef.current);
      windowMoveRef.current = null;
    }
    if (windowUpRef.current) {
      window.removeEventListener('pointerup', windowUpRef.current);
      windowUpRef.current = null;
    }
    if (windowCancelRef.current) {
      window.removeEventListener('pointercancel', windowCancelRef.current);
      windowCancelRef.current = null;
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
          if (ev.ctrlKey || ev.metaKey || ev.shiftKey) {
            void navigate(nodeLink(hit));
          } else {
            inspect(inspectObject(hit.host_name, hit.service_desc || undefined));
          }
        }
      }
    };

    const onWindowPointerCancel = (ev: PointerEvent) => {
      if (!dragRef.current.dragging || dragRef.current.pointerId !== ev.pointerId) return;
      const wasMoved = dragRef.current.moved;
      dragRef.current.dragging = false;
      dragRef.current.pointerId = null;
      detachWindowDragListeners();
      if (wasMoved) {
        setPan({ ...viewRef.current.pan });
      }
    };

    windowMoveRef.current = onWindowPointerMove;
    windowUpRef.current = onWindowPointerUp;
    windowCancelRef.current = onWindowPointerCancel;
    window.addEventListener('pointermove', onWindowPointerMove);
    window.addEventListener('pointerup', onWindowPointerUp);
    window.addEventListener('pointercancel', onWindowPointerCancel);
  };

  const handlePointerMove = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (dragRef.current.dragging) return;
    const hit = hitTest(e.clientX, e.clientY);
    setHoveredId(hit?.id ?? null);
  };

  const focusNode = useCallback(
    (node: ImpactGraphNode | undefined) => {
      if (!node) return;
      const { canvasWidth: cw, viewportHeight: vh } = sizeRef.current;
      const centered = centerOnNode(layout, node.id, cw, vh, viewRef.current.zoom);
      if (centered) {
        applyViewport(centered);
      }
    },
    [layout, applyViewport],
  );

  const handleFindQueryChange = (q: string) => {
    setFindQuery(q);
    setFindIndex(0);
    const nextMatches = findMatchingNodes(data.nodes, q);
    if (nextMatches[0]) {
      focusNode(nextMatches[0]);
    }
  };

  const handleFindStep = (delta: 1 | -1) => {
    if (findMatches.length === 0) return;
    const nextIdx = (activeFindIndex + delta + findMatches.length) % findMatches.length;
    setFindIndex(nextIdx);
    focusNode(findMatches[nextIdx]);
  };

  const fitView = () => {
    applyViewport(fitViewportToBounds(layout, canvasWidth, viewportHeight));
  };

  const panFromMinimapEvent = (e: React.PointerEvent<HTMLCanvasElement>) => {
    const mm = minimapRef.current;
    if (!mm) return;
    const bounds = mm.getBoundingClientRect();
    if (bounds.width <= 0 || bounds.height <= 0) return;
    const localX = ((e.clientX - bounds.left) / bounds.width) * MINIMAP_W;
    const localY = ((e.clientY - bounds.top) / bounds.height) * MINIMAP_H;
    const nextPan = minimapPointToPan(
      localX,
      localY,
      layout,
      viewRef.current.zoom,
      canvasWidth,
      viewportHeight,
      MINIMAP_W,
      MINIMAP_H,
    );
    applyViewport({ zoom: viewRef.current.zoom, pan: nextPan });
  };

  const rootCandidates = useMemo(() => {
    return [...data.nodes]
      .filter((n) => n.is_problem || n.object_type === 'host')
      .sort((a, b) => Number(b.is_problem) - Number(a.is_problem) || a.label.localeCompare(b.label))
      .slice(0, 60);
  }, [data.nodes]);

  const availableRealms = useMemo(() => {
    const set = new Set<string>(realms ?? []);
    for (const n of data.nodes) {
      if (n.realm) set.add(n.realm);
    }
    return Array.from(set).sort((a, b) => a.localeCompare(b));
  }, [realms, data.nodes]);

  return (
    <div className="space-y-3">
      <ImpactGraphToolbar
        nodeCount={data.nodes.length}
        edgeCount={data.edges.length}
        rootCandidates={rootCandidates}
        realms={availableRealms}
        filter={filter}
        onFilterChange={onFilterChange}
        findQuery={findQuery}
        findMatchIndex={activeFindIndex}
        findMatchCount={findMatches.length}
        onFindQueryChange={handleFindQueryChange}
        onFindPrev={() => handleFindStep(-1)}
        onFindNext={() => handleFindStep(1)}
        zoom={zoom}
        showListFallback={showListFallback}
        showMinimap={showMinimap}
        onZoomOut={() => setZoom((z) => stepZoom(z, 0.85))}
        onZoomIn={() => setZoom((z) => stepZoom(z, 1.15))}
        onFitView={fitView}
        onToggleMinimap={() => setShowMinimap((v) => !v)}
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
          className={`block select-none touch-none ${hoveredRect ? 'cursor-pointer' : 'cursor-grab active:cursor-grabbing'}`}
          onPointerDown={handlePointerDown}
          onPointerMove={handlePointerMove}
          onPointerLeave={() => {
            if (!dragRef.current.dragging) {
              setHoveredId(null);
            }
          }}
        />

        {data.nodes.length === 0 && (
          <div
            role="status"
            data-testid="impact-graph-empty"
            className="absolute inset-0 flex flex-col items-center justify-center gap-2 bg-slate-50/90 p-6 text-center dark:bg-slate-950/90"
          >
            <p className="text-sm font-medium text-slate-700 dark:text-slate-200">
              {filter?.problemsOnly
                ? t('No problems match the current graph filters.')
                : t('No nodes match the current graph filters.')}
            </p>
            {filter && onFilterChange && (filter.problemsOnly || filter.realm || filter.root) && (
              <button
                type="button"
                onClick={() =>
                  onFilterChange({
                    ...filter,
                    root: '',
                    realm: '',
                    problemsOnly: false,
                  })
                }
                className="rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-1.5 text-xs font-semibold text-sky-800 hover:bg-sky-500/20 dark:text-sky-300"
              >
                {t('Reset graph filters')}
              </button>
            )}
          </div>
        )}

        {hoveredRect && (
          <div
            data-testid="impact-graph-hover-card"
            className="pointer-events-none absolute top-3 right-3 max-w-xs rounded-xl border border-slate-200 dark:border-slate-700 bg-white/95 dark:bg-slate-900/95 px-3 py-2.5 text-xs text-slate-900 dark:text-slate-100 shadow-lg backdrop-blur-xs space-y-1.5"
          >
            <div className="flex items-center justify-between gap-2">
              <div className="truncate font-mono font-semibold text-sky-700 dark:text-sky-400">
                {hoveredRect.node.host_name}
                {hoveredRect.node.service_desc ? ` / ${hoveredRect.node.service_desc}` : ''}
              </div>
              <StateBadge state={hoveredRect.node.state} />
            </div>
            <div className="flex flex-wrap items-center gap-x-2.5 gap-y-0.5 text-[11px] text-slate-600 dark:text-slate-300">
              <span className="font-mono">
                {t('Business Impact {bi}', { bi: hoveredRect.node.effective_business_impact })}
              </span>
              {hoveredRect.node.realm && (
                <span>
                  {t('Realm')}: <strong className="font-mono">{hoveredRect.node.realm}</strong>
                </span>
              )}
              {hoveredRect.node.is_problem && (
                <span className="rounded bg-rose-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-rose-700 dark:text-rose-300">
                  {t('Root Problem')}
                </span>
              )}
              {!hoveredRect.node.is_problem && hoveredRect.node.is_impact && (
                <span className="rounded bg-violet-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-violet-700 dark:text-violet-300">
                  {t('Impact')}
                </span>
              )}
            </div>
            <div className="text-[10px] text-slate-500 dark:text-slate-400">
              {t('Click to inspect · Ctrl+Click for full page')}
            </div>
          </div>
        )}

        {showMinimap && layout.rects.length > 0 && (
          <div className="hidden sm:block absolute bottom-3 right-3 overflow-hidden rounded-lg border border-slate-300 dark:border-slate-700 shadow-md">
            <canvas
              ref={minimapRef}
              data-testid="impact-graph-minimap"
              aria-label={t('Graph overview minimap — click or drag to pan')}
              style={{ width: `${MINIMAP_W}px`, height: `${MINIMAP_H}px` }}
              className="block cursor-crosshair select-none"
              onPointerDown={(e) => {
                if (e.button !== 0) return;
                minimapDraggingRef.current = true;
                if (typeof e.currentTarget.setPointerCapture === 'function') {
                  e.currentTarget.setPointerCapture(e.pointerId);
                }
                panFromMinimapEvent(e);
              }}
              onPointerMove={(e) => {
                if (!minimapDraggingRef.current) return;
                panFromMinimapEvent(e);
              }}
              onPointerUp={(e) => {
                minimapDraggingRef.current = false;
                if (typeof e.currentTarget.releasePointerCapture === 'function') {
                  e.currentTarget.releasePointerCapture(e.pointerId);
                }
              }}
              onPointerCancel={() => {
                minimapDraggingRef.current = false;
              }}
            />
          </div>
        )}
      </div>

      {showListFallback && (
        <ImpactGraphAccessibleList nodes={data.nodes} onHoverNode={setHoveredId} />
      )}
    </div>
  );
};
