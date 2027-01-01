// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ImpactGraphData, ImpactGraphNode } from '../api/types';
import {
  computeZoomAroundPointer,
  screenToWorldCoords,
  type CanvasBounds,
  type Point2D,
} from './impactGraphMath';
import { phrase, type Phrase } from '../i18n/i18n';

export const NODE_W = 192;
export const NODE_H = 44;
export const ROW_STEP = 58;
export const ROW_START_Y = 52;
export const COL_START_X = 36;
export const COL_GAP = 232;
export const MAX_TOPO_DEPTH = 12;
export const MIN_WORLD_WIDTH = 980;
export const MIN_WORLD_HEIGHT = 420;
export const MAX_VIEWPORT_HEIGHT = 640;
export const DEFAULT_CULL_MARGIN = 48;
export const MIN_ZOOM = 0.35;
export const MAX_ZOOM = 2.5;
export const DEFAULT_PAN_MARGIN = 80;

export interface NodeRect {
  readonly node: ImpactGraphNode;
  readonly x: number;
  readonly y: number;
  readonly w: number;
  readonly h: number;
}

export interface ImpactGraphColumn {
  readonly depth: number;
  readonly title: Phrase;
  readonly nodes: readonly ImpactGraphNode[];
  readonly x: number;
}

export interface ImpactGraphLayout {
  readonly columns: readonly ImpactGraphColumn[];
  readonly positions: ReadonlyMap<string, NodeRect>;
  readonly rects: readonly NodeRect[];
  readonly adjacency: ReadonlyMap<string, ReadonlySet<string>>;
  readonly worldWidth: number;
  readonly worldHeight: number;
  readonly maxDepth: number;
}

export interface WorldFrustum {
  readonly left: number;
  readonly top: number;
  readonly right: number;
  readonly bottom: number;
}

export interface ViewportState {
  readonly zoom: number;
  readonly pan: Point2D;
}

function minRoleDepth(node: ImpactGraphNode | undefined): number {
  if (!node) return 0;
  if (node.is_bp_rule) return 2;
  return node.object_type === 'service' ? 1 : 0;
}

function columnTitleFor(depth: number, nodes: readonly ImpactGraphNode[]): Phrase {
  if (nodes.length > 0 && nodes.every((n) => n.is_bp_rule)) return phrase('BP Rules');
  if (nodes.length > 0 && nodes.every((n) => n.object_type === 'host')) {
    return depth === 0 ? phrase('Core Hosts') : phrase('Tier {depth} Hosts', { depth });
  }
  if (nodes.length > 0 && nodes.every((n) => n.object_type === 'service' && !n.is_bp_rule)) {
    return phrase('Services');
  }
  return phrase('Layer {depth}', { depth: depth + 1 });
}

function compareByImpact(a: ImpactGraphNode, b: ImpactGraphNode): number {
  return b.effective_business_impact - a.effective_business_impact || a.label.localeCompare(b.label);
}

/**
 * Computes an O(N + E) Kahn topological layering and deterministic grid layout
 * supporting arbitrary multi-hop hierarchies and cycles.
 */
export function computeImpactGraphLayout(
  data: Pick<ImpactGraphData, 'nodes' | 'edges'>,
): ImpactGraphLayout {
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
      depthById.set(n.id, minRoleDepth(n));
      queue.push(n.id);
    }
  }

  const processed = new Set<string>();
  let head = 0;
  while (head < queue.length) {
    const id = queue[head];
    head += 1;
    if (id === undefined) continue;
    processed.add(id);
    const curDepth = depthById.get(id) ?? 0;
    const children = outgoing.get(id);
    if (!children) continue;
    for (const next of children) {
      const nextNode = nodeById.get(next);
      const candidate = Math.min(MAX_TOPO_DEPTH, Math.max(curDepth + 1, minRoleDepth(nextNode)));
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
      depthById.set(n.id, minRoleDepth(n));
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

  const activeDepths = Array.from(byDepth.keys()).sort((a, b) => a - b);
  const columns: ImpactGraphColumn[] = activeDepths.map((depth, colIdx) => {
    const nodes = [...(byDepth.get(depth) ?? [])].sort(compareByImpact);
    return {
      depth,
      title: columnTitleFor(depth, nodes),
      nodes,
      x: COL_START_X + colIdx * COL_GAP,
    };
  });

  const positions = new Map<string, NodeRect>();
  const rects: NodeRect[] = [];
  let worldHeight = MIN_WORLD_HEIGHT;
  for (const col of columns) {
    for (let idx = 0; idx < col.nodes.length; idx += 1) {
      const node = col.nodes[idx];
      if (!node) continue;
      const y = ROW_START_Y + idx * ROW_STEP;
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
    worldWidth: Math.max(MIN_WORLD_WIDTH, COL_START_X + Math.max(columns.length, 1) * COL_GAP),
    worldHeight,
    maxDepth,
  };
}

/**
 * O(1) spatial grid hit-test in world coordinates matching the column/row layout geometry.
 */
export function hitTestLayoutAtWorldPoint(
  layout: Pick<ImpactGraphLayout, 'columns'>,
  worldX: number,
  worldY: number,
): ImpactGraphNode | null {
  if (!Number.isFinite(worldX) || !Number.isFinite(worldY)) return null;
  const colIdx = Math.floor((worldX - COL_START_X) / COL_GAP);
  if (colIdx < 0 || colIdx >= layout.columns.length) return null;
  const col = layout.columns[colIdx];
  if (!col || worldX < col.x || worldX > col.x + NODE_W) return null;
  const rowOffset = worldY - ROW_START_Y;
  if (rowOffset < 0) return null;
  const rowIdx = Math.floor(rowOffset / ROW_STEP);
  if (rowIdx < 0 || rowIdx >= col.nodes.length) return null;
  if (rowOffset - rowIdx * ROW_STEP > NODE_H) return null;
  return col.nodes[rowIdx] ?? null;
}

/**
 * O(1) spatial grid hit-test converting pointer client coordinates into world space.
 */
export function hitTestLayoutAtClientPoint(
  layout: Pick<ImpactGraphLayout, 'columns'>,
  clientX: number,
  clientY: number,
  bounds: CanvasBounds,
  canvasWidth: number,
  viewportHeight: number,
  view: ViewportState,
): ImpactGraphNode | null {
  if (!Number.isFinite(view.zoom) || view.zoom <= 0) return null;
  const { worldX, worldY } = screenToWorldCoords(
    clientX,
    clientY,
    bounds,
    canvasWidth,
    viewportHeight,
    view.pan,
    view.zoom,
  );
  return hitTestLayoutAtWorldPoint(layout, worldX, worldY);
}

/**
 * Clamps the visible canvas height to ergonomic viewport bounds.
 */
export function computeViewportHeight(worldHeight: number): number {
  if (!Number.isFinite(worldHeight)) return MIN_WORLD_HEIGHT;
  return Math.min(Math.max(worldHeight, MIN_WORLD_HEIGHT), MAX_VIEWPORT_HEIGHT);
}

/**
 * Computes the visible world-space bounding frustum with padding for bezier edges and borders.
 */
export function computeWorldFrustum(
  pan: Point2D,
  zoom: number,
  canvasWidth: number,
  viewportHeight: number,
  cullMargin = DEFAULT_CULL_MARGIN,
): WorldFrustum {
  const safeZoom = Number.isFinite(zoom) && zoom > 0 ? zoom : 1;
  return {
    left: -pan.x / safeZoom - cullMargin,
    top: -pan.y / safeZoom - cullMargin,
    right: (canvasWidth - pan.x) / safeZoom + cullMargin,
    bottom: (viewportHeight - pan.y) / safeZoom + cullMargin,
  };
}

export function isColumnVisible(colX: number, frustum: WorldFrustum): boolean {
  return !(colX + NODE_W < frustum.left || colX > frustum.right);
}

export function isRectVisible(
  rect: Pick<NodeRect, 'x' | 'y' | 'w' | 'h'>,
  frustum: WorldFrustum,
): boolean {
  return !(
    rect.x + rect.w < frustum.left ||
    rect.x > frustum.right ||
    rect.y + rect.h < frustum.top ||
    rect.y > frustum.bottom
  );
}

export function isEdgeVisible(
  from: Pick<NodeRect, 'x' | 'y' | 'w' | 'h'>,
  to: Pick<NodeRect, 'x' | 'y' | 'w' | 'h'>,
  frustum: WorldFrustum,
): boolean {
  const x1 = from.x + from.w;
  const y1 = from.y + from.h / 2;
  const x2 = to.x;
  const y2 = to.y + to.h / 2;
  const edgeMinX = Math.min(x1, x2);
  const edgeMaxX = Math.max(x1, x2);
  const edgeMinY = Math.min(y1, y2);
  const edgeMaxY = Math.max(y1, y2);
  return !(
    edgeMaxX < frustum.left ||
    edgeMinX > frustum.right ||
    edgeMaxY < frustum.top ||
    edgeMinY > frustum.bottom
  );
}

/**
 * Returns the hovered node and all directly adjacent neighbors for highlight/dim rendering.
 */
export function getRelatedNodeIds(
  adjacency: ReadonlyMap<string, ReadonlySet<string>>,
  hoveredId: string | null,
): ReadonlySet<string> {
  const related = new Set<string>();
  if (hoveredId === null) return related;
  related.add(hoveredId);
  const neighbors = adjacency.get(hoveredId);
  if (neighbors) {
    for (const nb of neighbors) {
      related.add(nb);
    }
  }
  return related;
}

export function clampZoom(zoom: number): number {
  if (!Number.isFinite(zoom)) return 1;
  return Math.max(MIN_ZOOM, Math.min(MAX_ZOOM, Number(zoom.toFixed(2))));
}

export function stepZoom(currentZoom: number, factor: number): number {
  if (!Number.isFinite(currentZoom) || !Number.isFinite(factor)) return 1;
  return clampZoom(currentZoom * factor);
}

export function applyPanDelta(origPan: Point2D, dx: number, dy: number): Point2D {
  return {
    x: origPan.x + dx,
    y: origPan.y + dy,
  };
}

/**
 * Clamps pan offset so at least `margin` CSS pixels of the graph world stay within the viewport.
 */
export function clampPan(
  pan: Point2D,
  zoom: number,
  worldWidth: number,
  worldHeight: number,
  canvasWidth: number,
  viewportHeight: number,
  margin = DEFAULT_PAN_MARGIN,
): Point2D {
  const safeZoom = clampZoom(zoom);
  const safeMarginX = Math.min(margin, canvasWidth / 2, (worldWidth * safeZoom) / 2);
  const safeMarginY = Math.min(margin, viewportHeight / 2, (worldHeight * safeZoom) / 2);
  const minX = safeMarginX - worldWidth * safeZoom;
  const maxX = canvasWidth - safeMarginX;
  const minY = safeMarginY - worldHeight * safeZoom;
  const maxY = viewportHeight - safeMarginY;
  return {
    x: Math.max(minX, Math.min(maxX, pan.x)),
    y: Math.max(minY, Math.min(maxY, pan.y)),
  };
}

export function zoomAroundClientPoint(
  clientX: number,
  clientY: number,
  bounds: CanvasBounds,
  canvasWidth: number,
  viewportHeight: number,
  view: ViewportState,
  deltaY: number,
): ViewportState {
  const { canvasX, canvasY } = screenToWorldCoords(
    clientX,
    clientY,
    bounds,
    canvasWidth,
    viewportHeight,
    view.pan,
    view.zoom,
  );
  return computeZoomAroundPointer(canvasX, canvasY, view.zoom, view.pan, deltaY);
}

export function resetViewport(): ViewportState {
  return { zoom: 1, pan: { x: 0, y: 0 } };
}
