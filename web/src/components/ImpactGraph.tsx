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
const COL_START_X = 36;
const COL_GAP = 232;
const MAX_TOPO_DEPTH = 12;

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
  const layout = useMemo(() => {
    const nodeById = new Map<string, ImpactGraphNode>();
    const outgoing = new Map<string, string[]>();
    const inDegree = new Map<string, number>();
    const adjacency = new Map<string, Set<string>>();

    for (const n of data.nodes) {
      nodeById.set(n.id, n);
      inDegree.set(n.id, 0);
    }

    for (const e of data.edges) {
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

      if (e.from !== e.to && nodeById.has(e.from) && nodeById.has(e.to)) {
        let out = outgoing.get(e.from);
        if (!out) {
          out = [];
          outgoing.set(e.from, out);
        }
        out.push(e.to);
        inDegree.set(e.to, (inDegree.get(e.to) ?? 0) + 1);
      }
    }

    // Kahn topological depth pass (longest path from roots, cycle-safe).
    const depthById = new Map<string, number>();
    const queue: string[] = [];
    for (const n of data.nodes) {
      if ((inDegree.get(n.id) ?? 0) === 0) {
        depthById.set(n.id, n.is_bp_rule ? 2 : n.object_type === 'service' ? 1 : 0);
        queue.push(n.id);
      }
    }

    const processed = new Set<string>();
    let head = 0;
    while (head < queue.length) {
      const id = queue[head++];
      if (id === undefined) continue;
      processed.add(id);
      const curDepth = depthById.get(id) ?? 0;
      const children = outgoing.get(id);
      if (!children) continue;
      for (const next of children) {
        const nextNode = nodeById.get(next);
        const minRoleDepth = nextNode?.is_bp_rule ? 2 : nextNode?.object_type === 'service' ? 1 : 0;
        const candidate = Math.min(MAX_TOPO_DEPTH, Math.max(curDepth + 1, minRoleDepth));
        if (candidate > (depthById.get(next) ?? 0)) {
          depthById.set(next, candidate);
        }
        const rem = (inDegree.get(next) ?? 1) - 1;
        inDegree.set(next, rem);
        if (rem === 0) {
          queue.push(next);
        }
      }
    }

    // Fallback depth for nodes participating in cycles.
    for (const n of data.nodes) {
      if (!processed.has(n.id) && !depthById.has(n.id)) {
        depthById.set(n.id, n.is_bp_rule ? 2 : n.object_type === 'service' ? 1 : 0);
      }
    }

    const byDepth = new Map<number, ImpactGraphNode[]>();
    let maxDepth = 0;
    for (const n of data.nodes) {
      const d = depthById.get(n.id) ?? 0;
      if (d > maxDepth) maxDepth = d;
      let bucket = byDepth.get(d);
      if (!bucket) {
        bucket = [];
        byDepth.set(d, bucket);
      }
      bucket.push(n);
    }

    const byImpact = (a: ImpactGraphNode, b: ImpactGraphNode) =>
      b.effective_business_impact - a.effective_business_impact || a.label.localeCompare(b.label);

    const activeDepths = Array.from(byDepth.keys()).sort((a, b) => a - b);
    const columnTitleFor = (depth: number, nodes: ImpactGraphNode[]): string => {
      if (nodes.every((n) => n.is_bp_rule)) return 'BP Rules';
      if (nodes.every((n) => n.object_type === 'host')) {
        return depth === 0 ? 'Core Hosts' : `Tier ${depth} Hosts`;
      }
      if (nodes.every((n) => n.object_type === 'service' && !n.is_bp_rule)) return 'Services';
      return `Layer ${depth + 1}`;
    };

    const columns = activeDepths.map((depth, colIdx) => {
      const nodes = byDepth.get(depth) ?? [];
      nodes.sort(byImpact);
      return {
        title: columnTitleFor(depth, nodes),
        nodes,
        x: COL_START_X + colIdx * COL_GAP,
      };
    });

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
      worldWidth: Math.max(980, COL_START_X + Math.max(columns.length, 1) * COL_GAP),
      worldHeight,
      maxDepth,
    };
  }, [data]);

  const viewportHeight = Math.min(Math.max(layout.worldHeight, 420), 640);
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
      const cullMargin = 48;
      const viewLeft = -curPan.x / curZoom - cullMargin;
      const viewTop = -curPan.y / curZoom - cullMargin;
      const viewRight = (canvasWidth - curPan.x) / curZoom + cullMargin;
      const viewBottom = (viewportHeight - curPan.y) / curZoom + cullMargin;

      // Subtle column guides
      ctx.font = '600 11px ui-sans-serif, system-ui, sans-serif';
      ctx.fillStyle = palette.header;
      for (const col of layout.columns) {
        if (col.x + NODE_W < viewLeft || col.x > viewRight) continue;
        ctx.fillText(`${col.title.toUpperCase()} (${col.nodes.length})`, col.x, 28);
      }

      const relatedSet = new Set<string>();
      if (activeHoverId) {
        relatedSet.add(activeHoverId);
        const neighbors = layout.adjacency.get(activeHoverId);
        if (neighbors) {
          for (const nb of neighbors) {
            relatedSet.add(nb);
          }
        }
      }

      // Draw visible edges
      for (const e of data.edges) {
        const from = layout.positions.get(e.from);
        const to = layout.positions.get(e.to);
        if (!from || !to) continue;

        const x1 = from.x + from.w;
        const y1 = from.y + from.h / 2;
        const x2 = to.x;
        const y2 = to.y + to.h / 2;
        const edgeMinX = Math.min(x1, x2);
        const edgeMaxX = Math.max(x1, x2);
        const edgeMinY = Math.min(y1, y2);
        const edgeMaxY = Math.max(y1, y2);
        if (
          edgeMaxX < viewLeft ||
          edgeMinX > viewRight ||
          edgeMaxY < viewTop ||
          edgeMinY > viewBottom
        ) {
          continue;
        }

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
        if (x + w < viewLeft || x > viewRight || y + h < viewTop || y > viewBottom) {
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
      const { canvasX, canvasY } = screenToWorldCoords(
        e.clientX,
        e.clientY,
        bounds,
        cw,
        vh,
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
      const bounds = canvas.getBoundingClientRect();
      const { worldX, worldY } = screenToWorldCoords(
        clientX,
        clientY,
        bounds,
        canvasWidth,
        viewportHeight,
        viewRef.current.pan,
        viewRef.current.zoom,
      );
      // O(1) column/row bucket lookup matching layout grid geometry.
      const colIdx = Math.floor((worldX - COL_START_X) / COL_GAP);
      if (colIdx < 0 || colIdx >= layout.columns.length) return null;
      const col = layout.columns[colIdx];
      if (!col || worldX < col.x || worldX > col.x + NODE_W) return null;
      const rowOffset = worldY - 52;
      if (rowOffset < 0) return null;
      const rowIdx = Math.floor(rowOffset / ROW_STEP);
      if (rowIdx < 0 || rowIdx >= col.nodes.length) return null;
      if (rowOffset - rowIdx * ROW_STEP > NODE_H) return null;
      return col.nodes[rowIdx] ?? null;
    },
    [canvasWidth, viewportHeight, layout.columns],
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
      viewRef.current = {
        zoom: viewRef.current.zoom,
        pan: { x: dragRef.current.origX + dx, y: dragRef.current.origY + dy },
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
