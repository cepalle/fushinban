// SPDX-License-Identifier: AGPL-3.0-or-later

import { show } from '../../i18n/i18n';
import type { ImpactGraphEdge, ImpactGraphNode } from '../../api/types';
import {
  computeWorldFrustum,
  getRelatedNodeIds,
  isColumnVisible,
  isEdgeVisible,
  isRectVisible,
  type ImpactGraphLayout,
  type ViewportState,
} from '../impactGraphLayout';

export function nodeColor(state: string, isProblem: boolean): string {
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

export function nodeLink(n: ImpactGraphNode): string {
  return n.object_type === 'host'
    ? `/hosts/${encodeURIComponent(n.host_name)}`
    : `/services/${encodeURIComponent(n.host_name)}/${encodeURIComponent(n.service_desc || '')}`;
}

export function drawRoundedRect(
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

export interface RenderImpactGraphCanvasParams {
  readonly ctx: CanvasRenderingContext2D;
  readonly canvasBackingWidth: number;
  readonly canvasBackingHeight: number;
  readonly canvasWidth: number;
  readonly viewportHeight: number;
  readonly dpr: number;
  readonly isDark: boolean;
  readonly view: ViewportState;
  readonly layout: ImpactGraphLayout;
  readonly edges: readonly ImpactGraphEdge[];
  readonly hoveredId: string | null;
}

/**
 * Renders the causal impact dependency DAG onto an HTML5 2D canvas with frustum culling.
 */
export function renderImpactGraphCanvas({
  ctx,
  canvasBackingWidth,
  canvasBackingHeight,
  canvasWidth,
  viewportHeight,
  dpr,
  isDark,
  view,
  layout,
  edges,
  hoveredId,
}: RenderImpactGraphCanvasParams): void {
  const curPan = view.pan;
  const curZoom = view.zoom;

  ctx.save();
  ctx.setTransform(1, 0, 0, 1, 0, 0);
  ctx.clearRect(0, 0, canvasBackingWidth, canvasBackingHeight);
  ctx.scale(dpr, dpr);

  const palette = isDark
    ? {
        bg: '#020617',
        header: '#94a3b8',
        cardBg: '#0f172a',
        label: '#f1f5f9',
        meta: '#94a3b8',
        edgeDefault: '#475569',
      }
    : {
        bg: '#f8fafc',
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

  const frustum = computeWorldFrustum(curPan, curZoom, canvasWidth, viewportHeight);

  // Subtle column guides
  ctx.font = '600 11px ui-sans-serif, system-ui, sans-serif';
  ctx.fillStyle = palette.header;
  for (const col of layout.columns) {
    if (!isColumnVisible(col.x, frustum)) continue;
    ctx.fillText(`${show(col.title).toUpperCase()} (${col.nodes.length})`, col.x, 28);
  }

  const relatedSet = getRelatedNodeIds(layout.adjacency, hoveredId);

  // Draw visible edges
  for (const e of edges) {
    const from = layout.positions.get(e.from);
    const to = layout.positions.get(e.to);
    if (!from || !to) continue;
    if (!isEdgeVisible(from, to, frustum)) continue;

    const x1 = from.x + from.w;
    const y1 = from.y + from.h / 2;
    const x2 = to.x;
    const y2 = to.y + to.h / 2;

    const highlighted = hoveredId !== null && (e.from === hoveredId || e.to === hoveredId);
    const dimmed = hoveredId !== null && !highlighted;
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
    if (!isRectVisible(rect, frustum)) continue;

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
}
