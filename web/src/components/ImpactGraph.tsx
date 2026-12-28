// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { AlertTriangle, List, Maximize2, ZoomIn, ZoomOut } from 'lucide-react';
import type { ImpactGraphData, ImpactGraphNode } from '../api/types';
import { StateBadge } from './StateBadge';
import { useVirtualList } from '../hooks/useVirtualList';
import { computeZoomAroundPointer, screenToWorldCoords } from './impactGraphMath';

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

interface NodeRect {
  node: ImpactGraphNode;
  x: number;
  y: number;
  w: number;
  h: number;
}

const NODE_W = 192;
const NODE_H = 44;
const ROW_STEP = 58;
const COL_X = [36, 268, 500, 748] as const;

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
  const viewRef = useRef({ zoom: 1, pan: { x: 0, y: 0 } });
  viewRef.current = { zoom, pan };
  const dragRef = useRef<{ dragging: boolean; startX: number; startY: number; origX: number; origY: number; moved: boolean }>({
    dragging: false,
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
        setCanvasWidth(Math.max(480, Math.floor(entry.contentRect.width)));
      }
      if (typeof window !== 'undefined') {
        const nextDpr = window.devicePixelRatio || 1;
        setDpr((prev) => (prev === nextDpr ? prev : nextDpr));
      }
    });
    obs.observe(el);
    return () => obs.disconnect();
  }, []);

  // O(N + E) topological layering (eliminates O(N^2) edges.some inside nodes.filter).
  const layout = useMemo(() => {
    const childHostIds = new Set<string>();
    const adjacency = new Map<string, Set<string>>();
    for (const e of data.edges) {
      if (e.kind === 'parent') {
        childHostIds.add(e.to);
      }
      let fromNeighbors = adjacency.get(e.from);
      if (!fromNeighbors) {
        fromNeighbors = new Set<string>();
        adjacency.set(e.from, fromNeighbors);
      }
      fromNeighbors.add(e.to);

      let toNeighbors = adjacency.get(e.to);
      if (!toNeighbors) {
        toNeighbors = new Set<string>();
        adjacency.set(e.to, toNeighbors);
      }
      toNeighbors.add(e.from);
    }

    const col0: ImpactGraphNode[] = [];
    const col1: ImpactGraphNode[] = [];
    const col2: ImpactGraphNode[] = [];
    const col3: ImpactGraphNode[] = [];

    for (const n of data.nodes) {
      if (n.object_type === 'host') {
        if (childHostIds.has(n.id)) {
          col1.push(n);
        } else {
          col0.push(n);
        }
      } else if (n.is_bp_rule) {
        col3.push(n);
      } else {
        col2.push(n);
      }
    }

    const byImpact = (a: ImpactGraphNode, b: ImpactGraphNode) =>
      b.effective_business_impact - a.effective_business_impact || a.label.localeCompare(b.label);
    col0.sort(byImpact);
    col1.sort(byImpact);
    col2.sort(byImpact);
    col3.sort(byImpact);

    const columns = [
      { title: 'Core Hosts', nodes: col0, x: COL_X[0] },
      { title: 'Child Hosts', nodes: col1, x: COL_X[1] },
      { title: 'Services', nodes: col2, x: COL_X[2] },
      { title: 'BP Rules', nodes: col3, x: COL_X[3] },
    ];

    const positions = new Map<string, NodeRect>();
    const rects: NodeRect[] = [];
    let worldHeight = 420;
    for (const col of columns) {
      for (let idx = 0; idx < col.nodes.length; idx += 1) {
        const node = col.nodes[idx];
        if (!node) continue;
        const y = 52 + idx * ROW_STEP;
        const rect: NodeRect = { node, x: col.x, y, w: NODE_W, h: NODE_H };
        positions.set(node.id, rect);
        rects.push(rect);
        if (y + NODE_H + 40 > worldHeight) {
          worldHeight = y + NODE_H + 40;
        }
      }
    }

    return {
      columns,
      positions,
      rects,
      adjacency,
      worldWidth: 980,
      worldHeight,
    };
  }, [data]);

  const viewportHeight = Math.min(Math.max(layout.worldHeight, 420), 640);

  const hoveredRect = hoveredId ? layout.positions.get(hoveredId) ?? null : null;

  // Resize backing store only when viewport dimensions or DPR change.
  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    canvas.width = Math.floor(canvasWidth * dpr);
    canvas.height = Math.floor(viewportHeight * dpr);
  }, [canvasWidth, viewportHeight, dpr]);

  // Draw graph onto HTML5 Canvas, throttled via requestAnimationFrame.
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

      ctx.translate(pan.x, pan.y);
      ctx.scale(zoom, zoom);

      // Subtle column guides
      ctx.font = '600 11px ui-sans-serif, system-ui, sans-serif';
      ctx.fillStyle = palette.header;
      for (const col of layout.columns) {
        ctx.fillText(`${col.title.toUpperCase()} (${col.nodes.length})`, col.x, 28);
      }

      const relatedSet = new Set<string>();
      if (hoveredId) {
        relatedSet.add(hoveredId);
        const neighbors = layout.adjacency.get(hoveredId);
        if (neighbors) {
          for (const nb of neighbors) {
            relatedSet.add(nb);
          }
        }
      }

      // Draw edges
      for (const e of data.edges) {
        const from = layout.positions.get(e.from);
        const to = layout.positions.get(e.to);
        if (!from || !to) continue;

        const highlighted = hoveredId !== null && (e.from === hoveredId || e.to === hoveredId);
        const dimmed = hoveredId !== null && !highlighted;
        const x1 = from.x + from.w;
        const y1 = from.y + from.h / 2;
        const x2 = to.x;
        const y2 = to.y + to.h / 2;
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

      // Draw nodes
      for (const rect of layout.rects) {
        const { node, x, y, w, h } = rect;
        const color = nodeColor(node.state, node.is_problem);
        const dimmed = hoveredId !== null && !relatedSet.has(node.id);
        const isHovered = hoveredId === node.id;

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

    const rafId = window.requestAnimationFrame(draw);
    return () => {
      window.cancelAnimationFrame(rafId);
    };
  }, [canvasWidth, viewportHeight, dpr, data.edges, layout, hoveredId, zoom, pan, isDark]);

  // Attach native non-passive wheel listener to zoom smoothly around the cursor position.
  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const onWheel = (e: WheelEvent) => {
      e.preventDefault();
      const bounds = canvas.getBoundingClientRect();
      const { canvasX, canvasY } = screenToWorldCoords(
        e.clientX,
        e.clientY,
        bounds,
        canvasWidth,
        viewportHeight,
        viewRef.current.pan,
        viewRef.current.zoom,
      );
      const next = computeZoomAroundPointer(
        canvasX,
        canvasY,
        viewRef.current.zoom,
        viewRef.current.pan,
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
  }, [canvasWidth, viewportHeight]);

  const hitTest = useCallback(
    (clientX: number, clientY: number): ImpactGraphNode | null => {
      const canvas = canvasRef.current;
      if (!canvas) return null;
      const bounds = canvas.getBoundingClientRect();
      const { worldX, worldY } = screenToWorldCoords(
        clientX,
        clientY,
        bounds,
        canvasWidth,
        viewportHeight,
        pan,
        zoom,
      );
      for (const rect of layout.rects) {
        if (
          worldX >= rect.x &&
          worldX <= rect.x + rect.w &&
          worldY >= rect.y &&
          worldY <= rect.y + rect.h
        ) {
          return rect.node;
        }
      }
      return null;
    },
    [canvasWidth, viewportHeight, layout.rects, pan, zoom],
  );

  const handleMouseDown = (e: React.MouseEvent<HTMLCanvasElement>) => {
    dragRef.current = {
      dragging: true,
      startX: e.clientX,
      startY: e.clientY,
      origX: pan.x,
      origY: pan.y,
      moved: false,
    };
  };

  const handleMouseMove = (e: React.MouseEvent<HTMLCanvasElement>) => {
    if (dragRef.current.dragging) {
      const dx = e.clientX - dragRef.current.startX;
      const dy = e.clientY - dragRef.current.startY;
      if (Math.abs(dx) > 3 || Math.abs(dy) > 3) {
        dragRef.current.moved = true;
      }
      setPan({ x: dragRef.current.origX + dx, y: dragRef.current.origY + dy });
      return;
    }
    const hit = hitTest(e.clientX, e.clientY);
    setHoveredId(hit?.id ?? null);
  };

  const handleMouseUp = (e: React.MouseEvent<HTMLCanvasElement>) => {
    const wasMoved = dragRef.current.moved;
    dragRef.current.dragging = false;
    if (!wasMoved) {
      const hit = hitTest(e.clientX, e.clientY);
      if (hit) {
        navigate(nodeLink(hit));
      }
    }
  };

  const resetView = () => {
    setZoom(1);
    setPan({ x: 0, y: 0 });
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
            onClick={() => setZoom((z) => Math.max(0.35, Number((z * 0.85).toFixed(2))))}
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
            onClick={() => setZoom((z) => Math.min(2.5, Number((z * 1.15).toFixed(2))))}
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
          onMouseDown={handleMouseDown}
          onMouseMove={handleMouseMove}
          onMouseUp={handleMouseUp}
          onMouseLeave={() => {
            dragRef.current.dragging = false;
            setHoveredId(null);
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
