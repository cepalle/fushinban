// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { AlertTriangle, List, Maximize2, ZoomIn, ZoomOut } from 'lucide-react';
import type { ImpactGraphData, ImpactGraphNode } from '../api/types';
import { StateBadge } from './StateBadge';
import { useVirtualList } from '../hooks/useVirtualList';
import {
  computeImpactGraphLayout,
  computeViewportHeight,
  computeWorldFrustum,
  getRelatedNodeIds,
  hitTestLayoutAtClientPoint,
  isColumnVisible,
  isEdgeVisible,
  isRectVisible,
  applyPanDelta,
  clampPan,
  resetViewport,
  stepZoom,
  zoomAroundClientPoint,
  type ViewportState,
} from './impactGraphLayout';

export interface ImpactGraphFilterState {
  root: string;
  radius: number;
  maxNodes: number;
}

interface Props {
  data: ImpactGraphData;
  filter?: ImpactGraphFilterState;
  onFilterChange?: (next: ImpactGraphFilterState) => void;
}

function nodeColor(state: string, isProblem: boolean): string {
  if (isProblem) return '#f43f5e';
  switch (state.toUpperCase()) {
    case 'UP':
    case 'OK':
      return '#10b981';
    case 'WARNING':
      return '#f59e0b';
    case 'DOWN':
    case 'CRITICAL':
      return '#f43f5e';
    case 'UNREACHABLE':
    case 'UNKNOWN':
      return '#8b5cf6';
    default:
      return '#64748b';
  }
}

function nodeLink(n: ImpactGraphNode): string {
  return n.object_type === 'host'
    ? `/hosts/${encodeURIComponent(n.host_name)}`
    : `/services/${encodeURIComponent(n.host_name)}/${encodeURIComponent(n.service_desc || '')}`;
}

function drawRoundedRect(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  w: number,
  h: number,
  r: number,
): void {
  ctx.beginPath();
  ctx.moveTo(x + r, y);
  ctx.lineTo(x + w - r, y);
  ctx.quadraticCurveTo(x + w, y, x + w, y + r);
  ctx.lineTo(x + w, y + h - r);
  ctx.quadraticCurveTo(x + w, y + h, x + w - r, y + h);
  ctx.lineTo(x + r, y + h);
  ctx.quadraticCurveTo(x, y + h, x, y + h - r);
  ctx.lineTo(x, y + r);
  ctx.quadraticCurveTo(x, y, x + r, y);
  ctx.closePath();
}

export const ImpactGraph: React.FC<Props> = ({ data, filter, onFilterChange }) => {
  const navigate = useNavigate();
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const containerRef = useRef<HTMLDivElement | null>(null);

  const [hoveredId, setHoveredId] = useState<string | null>(null);
  const [showListFallback, setShowListFallback] = useState(false);
  const [listSearch, setListSearch] = useState('');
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

  // O(N + E) topological depth layering supporting arbitrary multi-hop hierarchies.
  const layout = useMemo(() => computeImpactGraphLayout(data), [data]);

  const viewportHeight = computeViewportHeight(layout.worldHeight);
  useEffect(() => {
    sizeRef.current = { canvasWidth, viewportHeight };
  }, [canvasWidth, viewportHeight]);

  const hoveredRect = hoveredId ? layout.positions.get(hoveredId) ?? null : null;

  // Resize backing store only when viewport dimensions or DPR change.
  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    canvas.width = Math.floor(canvasWidth * dpr);
    canvas.height = Math.floor(viewportHeight * dpr);
  }, [canvasWidth, viewportHeight, dpr]);

  // Draw graph onto HTML5 Canvas with viewport frustum culling, throttled via requestAnimationFrame.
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

      const curPan = viewRef.current.pan;
      const curZoom = viewRef.current.zoom;
      const activeHoverId = hoveredIdRef.current;

      ctx.save();
      ctx.setTransform(1, 0, 0, 1, 0, 0);
      ctx.clearRect(0, 0, canvas.width, canvas.height);
      ctx.scale(dpr, dpr);

      const palette = isDark
        ? {
            bg: '#020617',
            grid: 'rgba(51, 65, 85, 0.25)',
            header: '#94a3b8',
            cardBg: '#0f172a',
            label: '#f1f5f9',
            meta: '#94a3b8',
            edgeDefault: '#475569',
          }
        : {
            bg: '#f8fafc',
            grid: 'rgba(148, 163, 184, 0.22)',
            header: '#475569',
            cardBg: '#ffffff',
            label: '#0f172a',
            meta: '#64748b',
            edgeDefault: '#94a3b8',
          };

      ctx.fillStyle = palette.bg;
      ctx.fillRect(0, 0, canvasWidth, viewportHeight);

      ctx.translate(curPan.x, curPan.y);
      ctx.scale(curZoom, curZoom);

      // Compute visible world frustum with margin for bezier curves and borders.
      const frustum = computeWorldFrustum(curPan, curZoom, canvasWidth, viewportHeight);

      // Subtle column guides
      ctx.font = '600 11px ui-sans-serif, system-ui, sans-serif';
      ctx.fillStyle = palette.header;
      for (const col of layout.columns) {
        if (!isColumnVisible(col.x, frustum)) continue;
        ctx.fillText(`${col.title.toUpperCase()} (${col.nodes.length})`, col.x, 28);
      }

      const relatedSet = getRelatedNodeIds(layout.adjacency, activeHoverId);

      // Draw visible edges
      for (const e of data.edges) {
        const from = layout.positions.get(e.from);
        const to = layout.positions.get(e.to);
        if (!from || !to) continue;
        if (!isEdgeVisible(from, to, frustum)) continue;

        const x1 = from.x + from.w;
        const y1 = from.y + from.h / 2;
        const x2 = to.x;
        const y2 = to.y + to.h / 2;

        const highlighted =
          activeHoverId !== null && (e.from === activeHoverId || e.to === activeHoverId);
        const dimmed = activeHoverId !== null && !highlighted;
        const cx = (x1 + x2) / 2;

        ctx.save();
        ctx.beginPath();
        ctx.moveTo(x1, y1);
        ctx.bezierCurveTo(cx, y1, cx, y2, x2, y2);
        ctx.strokeStyle = highlighted
          ? '#f43f5e'
          : e.kind === 'bp_rule'
            ? '#38bdf8'
            : e.kind === 'parent'
              ? '#f59e0b'
              : palette.edgeDefault;
        ctx.lineWidth = highlighted ? 2.4 : e.kind === 'bp_rule' ? 1.8 : 1.1;
        ctx.globalAlpha = dimmed ? 0.14 : highlighted ? 0.95 : 0.5;
        if (e.kind === 'service_dependency') {
          ctx.setLineDash([4, 3]);
        }
        ctx.stroke();
        ctx.restore();
      }

      // Draw visible nodes
      for (const rect of layout.rects) {
        const { node, x, y, w, h } = rect;
        if (!isRectVisible(rect, frustum)) {
          continue;
        }
        const color = nodeColor(node.state, node.is_problem);
        const dimmed = activeHoverId !== null && !relatedSet.has(node.id);
        const isHovered = activeHoverId === node.id;

        ctx.save();
        ctx.globalAlpha = dimmed ? 0.25 : 1;

        drawRoundedRect(ctx, x, y, w, h, 8);
        ctx.fillStyle = palette.cardBg;
        ctx.fill();
        ctx.lineWidth = node.is_problem || isHovered ? 2.2 : 1.2;
        ctx.strokeStyle = color;
        ctx.stroke();

        // Status dot
        ctx.beginPath();
        ctx.arc(x + 13, y + h / 2, 4, 0, Math.PI * 2);
        ctx.fillStyle = color;
        ctx.fill();

        // Primary label
        const labelText = node.label.length > 22 ? `${node.label.slice(0, 21)}…` : node.label;
        ctx.fillStyle = palette.label;
        ctx.font = '600 11px ui-sans-serif, system-ui, sans-serif';
        ctx.fillText(labelText, x + 24, y + 18);

        // Meta subtitle
        const roleTag = node.is_problem
          ? 'ROOT'
          : node.is_impact
            ? 'IMPACT'
            : node.is_bp_rule
              ? 'BP'
              : node.state;
        ctx.fillStyle = palette.meta;
        ctx.font = '500 9.5px ui-monospace, SFMono-Regular, Menlo, monospace';
        ctx.fillText(`${roleTag} · BI ${node.effective_business_impact}`, x + 24, y + 33);

        ctx.restore();
      }

      ctx.restore();
    };

    drawFnRef.current = draw;
    const rafId = window.requestAnimationFrame(draw);
    return () => {
      window.cancelAnimationFrame(rafId);
    };
  }, [canvasWidth, viewportHeight, dpr, data.edges, layout, hoveredId, zoom, pan, isDark]);

  // Attach native non-passive wheel listener once to zoom smoothly around the cursor position.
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

  // Clean up any pending rAF + window pointer listeners on unmount.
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
        const finalPan = { ...viewRef.current.pan };
        setPan(finalPan);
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

  const filteredAccessibleNodes = useMemo(() => {
    const q = listSearch.trim().toLowerCase();
    if (!q) return data.nodes;
    return data.nodes.filter(
      (n) =>
        n.label.toLowerCase().includes(q) ||
        n.host_name.toLowerCase().includes(q) ||
        (n.service_desc ?? '').toLowerCase().includes(q) ||
        n.state.toLowerCase().includes(q) ||
        n.realm.toLowerCase().includes(q),
    );
  }, [data.nodes, listSearch]);

  const nodeRows = useMemo(() => {
    const rows: ImpactGraphNode[][] = [];
    for (let i = 0; i < filteredAccessibleNodes.length; i += 3) {
      rows.push(filteredAccessibleNodes.slice(i, i + 3));
    }
    return rows;
  }, [filteredAccessibleNodes]);

  const {
    scrollRef: listScrollRef,
    virtualizer: listVirtualizer,
    virtualItems: listVirtualItems,
    totalSize: listTotalSize,
  } = useVirtualList({
    count: nodeRows.length,
    estimateSize: 64,
    overscan: 6,
  });

  return (
    <div className="space-y-3">
      {/* Subgraph filter & canvas toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 px-3.5 py-2.5 text-xs">
        {filter && onFilterChange ? (
          <div className="flex flex-wrap items-center gap-2.5">
            <label className="inline-flex items-center gap-1.5">
              <span className="text-slate-500">Root:</span>
              <input
                aria-label="Root node filter"
                list="impact-graph-root-options"
                value={filter.root}
                onChange={(e) => onFilterChange({ ...filter, root: e.target.value })}
                placeholder="All nodes"
                className="w-36 rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-2 py-1 font-mono text-xs focus:border-sky-500 focus:outline-none"
              />
              <datalist id="impact-graph-root-options">
                {rootCandidates.map((n) => (
                  <option key={n.id} value={n.object_type === 'host' ? n.host_name : n.id} />
                ))}
              </datalist>
            </label>

            <label className="inline-flex items-center gap-1.5">
              <span className="text-slate-500">Radius:</span>
              <select
                aria-label="Subgraph radius"
                value={filter.radius}
                onChange={(e) => onFilterChange({ ...filter, radius: Number(e.target.value) })}
                className="rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-2 py-1 font-mono text-xs"
              >
                {[1, 2, 3, 4, 6].map((r) => (
                  <option key={r} value={r}>
                    {r} hop{r === 1 ? '' : 's'}
                  </option>
                ))}
              </select>
            </label>

            <label className="inline-flex items-center gap-1.5">
              <span className="text-slate-500">Max Nodes:</span>
              <select
                aria-label="Maximum nodes"
                value={filter.maxNodes}
                onChange={(e) => onFilterChange({ ...filter, maxNodes: Number(e.target.value) })}
                className="rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-2 py-1 font-mono text-xs"
              >
                {[100, 250, 500, 1000].map((cap) => (
                  <option key={cap} value={cap}>
                    {cap}
                  </option>
                ))}
              </select>
            </label>
          </div>
        ) : (
          <span className="font-mono text-slate-500">
            {data.nodes.length} nodes · {data.edges.length} edges
          </span>
        )}

        <div className="flex flex-wrap items-center gap-1.5">
          <button
            type="button"
            aria-label="Zoom out"
            onClick={() => setZoom((z) => stepZoom(z, 0.85))}
            className="rounded-md border border-slate-300 dark:border-slate-700 p-1.5 hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <ZoomOut className="h-3.5 w-3.5" />
          </button>
          <span className="w-12 text-center font-mono text-[11px] tabular-nums text-slate-500">
            {Math.round(zoom * 100)}%
          </span>
          <button
            type="button"
            aria-label="Zoom in"
            onClick={() => setZoom((z) => stepZoom(z, 1.15))}
            className="rounded-md border border-slate-300 dark:border-slate-700 p-1.5 hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <ZoomIn className="h-3.5 w-3.5" />
          </button>
          <button
            type="button"
            aria-label="Reset graph view"
            onClick={resetView}
            className="rounded-md border border-slate-300 dark:border-slate-700 p-1.5 hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <Maximize2 className="h-3.5 w-3.5" />
          </button>
          <button
            type="button"
            aria-expanded={showListFallback}
            onClick={() => setShowListFallback((v) => !v)}
            className={`inline-flex items-center gap-1 rounded-md border px-2.5 py-1 text-xs font-medium ${
              showListFallback
                ? 'border-sky-500 bg-sky-500/15 text-sky-600 dark:text-sky-300'
                : 'border-slate-300 dark:border-slate-700 hover:bg-slate-100 dark:hover:bg-slate-800'
            }`}
          >
            <List className="h-3.5 w-3.5" />
            Accessible Node List ({data.nodes.length})
          </button>
        </div>
      </div>

      {data.truncated && (
        <div
          role="status"
          data-testid="impact-graph-truncated"
          className="flex items-center gap-2 rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-800 dark:text-amber-200"
        >
          <AlertTriangle className="h-4 w-4 shrink-0 text-amber-500" />
          <span>
            Showing top <strong>{data.nodes.length}</strong> of{' '}
            <strong>{data.total_nodes ?? data.nodes.length}</strong> cluster nodes (root problems and
            impacts prioritized). Set a <strong>Root</strong> node filter to focus on a specific
            subgraph.
          </span>
        </div>
      )}

      {/* High-scale HTML5 Canvas viewport */}
      <div
        ref={containerRef}
        className="relative overflow-hidden rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950"
      >
        <canvas
          ref={canvasRef}
          data-testid="impact-graph-canvas"
          role="img"
          aria-label={`Causal impact dependency graph with ${data.nodes.length} nodes and ${data.edges.length} edges. Drag to pan, scroll to zoom, click a node to inspect, or open the Accessible Node List for keyboard navigation.`}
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
              state={hoveredRect.node.state} · BI {hoveredRect.node.effective_business_impact} · realm=
              {hoveredRect.node.realm}
            </div>
            <div className="text-[10px] text-slate-400">Click node to open details</div>
          </div>
        )}
      </div>

      {/* Accessible keyboard-navigable node list fallback */}
      {showListFallback && (
        <section
          aria-label="Accessible impact graph node list"
          data-testid="impact-graph-accessible-list"
          className="rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-3"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-500">
              Keyboard-Navigable Nodes ({filteredAccessibleNodes.length})
            </h3>
            <input
              aria-label="Filter graph node list"
              value={listSearch}
              onChange={(e) => setListSearch(e.target.value)}
              placeholder="Filter nodes…"
              className="w-56 rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-2.5 py-1 text-xs focus:border-sky-500 focus:outline-none"
            />
          </div>
          <div ref={listScrollRef} className="max-h-72 overflow-y-auto pr-1">
            {nodeRows.length === 0 ? (
              <div className="py-4 text-center text-xs text-slate-500">No nodes match filter.</div>
            ) : (
              <ul style={{ height: `${listTotalSize}px`, position: 'relative' }}>
                {listVirtualItems.map((vRow) => {
                  const rowNodes = nodeRows[vRow.index];
                  if (!rowNodes) return null;
                  return (
                    <li
                      key={vRow.index}
                      ref={listVirtualizer.measureElement}
                      data-index={vRow.index}
                      style={{
                        position: 'absolute',
                        top: 0,
                        left: 0,
                        width: '100%',
                        transform: `translateY(${vRow.start}px)`,
                      }}
                      className="grid gap-2 pb-2 sm:grid-cols-2 lg:grid-cols-3"
                    >
                      {rowNodes.map((n) => (
                        <Link
                          key={n.id}
                          to={nodeLink(n)}
                          onFocus={() => setHoveredId(n.id)}
                          onBlur={() => setHoveredId(null)}
                          className="flex items-center justify-between gap-2 rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/70 px-3 py-2 text-xs hover:border-sky-500 focus:border-sky-500 focus:outline-none"
                        >
                          <div className="min-w-0">
                            <div className="truncate font-mono font-semibold text-sky-600 dark:text-sky-400">
                              {n.label}
                            </div>
                            <div className="font-mono text-[10px] text-slate-500">
                              {n.object_type} · BI {n.effective_business_impact} · {n.realm}
                            </div>
                          </div>
                          <StateBadge state={n.state} />
                        </Link>
                      ))}
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        </section>
      )}
    </div>
  );
};
