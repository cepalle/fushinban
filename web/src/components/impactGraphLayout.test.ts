// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { ImpactGraphData, ImpactGraphNode } from '../api/types';
import { phrase, show } from '../i18n/i18n';
import {
  COL_GAP,
  COL_START_X,
  MAX_TOPO_DEPTH,
  MAX_VIEWPORT_HEIGHT,
  MAX_ZOOM,
  MIN_WORLD_HEIGHT,
  MIN_WORLD_WIDTH,
  MIN_ZOOM,
  NODE_H,
  NODE_W,
  ROW_START_Y,
  ROW_STEP,
  applyPanDelta,
  centerOnNode,
  clampPan,
  clampZoom,
  computeImpactGraphLayout,
  computeMinimapGeometry,
  computeViewportHeight,
  computeWorldFrustum,
  findMatchingNodes,
  fitViewportToBounds,
  getRelatedNodeIds,
  hitTestLayoutAtClientPoint,
  hitTestLayoutAtWorldPoint,
  impactNodeIdForObject,
  isColumnVisible,
  isEdgeVisible,
  isRectVisible,
  minimapPointToPan,
  resetViewport,
  stepZoom,
  zoomAroundClientPoint,
} from './impactGraphLayout';

function makeNode(
  id: string,
  overrides: Partial<ImpactGraphNode> = {},
): ImpactGraphNode {
  return {
    id,
    object_type: 'host',
    host_name: id,
    label: id,
    state: 'UP',
    is_problem: false,
    is_impact: false,
    is_bp_rule: false,
    business_impact: 3,
    effective_business_impact: 3,
    realm: 'All',
    ...overrides,
  };
}

describe('computeImpactGraphLayout', () => {
  it('handles empty graph with minimum world dimensions', () => {
    const layout = computeImpactGraphLayout({ nodes: [], edges: [] });
    expect(layout.columns).toHaveLength(0);
    expect(layout.rects).toHaveLength(0);
    expect(layout.positions.size).toBe(0);
    expect(layout.worldWidth).toBe(MIN_WORLD_WIDTH);
    expect(layout.worldHeight).toBe(MIN_WORLD_HEIGHT);
    expect(layout.maxDepth).toBe(0);
  });

  it('layers hosts -> services -> BP rules using Kahn longest-path topological depth', () => {
    const data: Pick<ImpactGraphData, 'nodes' | 'edges'> = {
      nodes: [
        makeNode('host:core-gw', {
          label: 'core-gw',
          effective_business_impact: 5,
          is_problem: true,
        }),
        makeNode('host:web-01', {
          label: 'web-01',
          effective_business_impact: 3,
        }),
        makeNode('svc:web-01/HTTP', {
          object_type: 'service',
          host_name: 'web-01',
          service_desc: 'HTTP',
          label: 'HTTP',
          effective_business_impact: 4,
        }),
        makeNode('svc:bp/Checkout', {
          object_type: 'service',
          host_name: 'bp',
          service_desc: 'Checkout',
          label: 'Checkout',
          is_bp_rule: true,
          effective_business_impact: 5,
        }),
      ],
      edges: [
        { from: 'host:core-gw', to: 'host:web-01', kind: 'parent' },
        { from: 'host:web-01', to: 'svc:web-01/HTTP', kind: 'host_service' },
        { from: 'svc:web-01/HTTP', to: 'svc:bp/Checkout', kind: 'bp_rule' },
      ],
    };

    const layout = computeImpactGraphLayout(data);
    expect(layout.columns.map((c) => c.depth)).toEqual([0, 1, 2, 3]);
    expect(layout.columns.map((c) => show(c.title))).toEqual([
      'Core Hosts',
      'Tier 1 Hosts',
      'Services',
      'BP Rules',
    ]);
    expect(layout.columns[0]?.x).toBe(COL_START_X);
    expect(layout.columns[1]?.x).toBe(COL_START_X + COL_GAP);
    expect(layout.columns[2]?.x).toBe(COL_START_X + 2 * COL_GAP);
    expect(layout.columns[3]?.x).toBe(COL_START_X + 3 * COL_GAP);
    expect(layout.maxDepth).toBe(3);

    // Undirected adjacency map links both directions
    expect(layout.adjacency.get('host:web-01')?.has('host:core-gw')).toBe(true);
    expect(layout.adjacency.get('host:web-01')?.has('svc:web-01/HTTP')).toBe(true);
  });

  it('sorts nodes within a column by effective business impact descending then label ascending', () => {
    const data: Pick<ImpactGraphData, 'nodes' | 'edges'> = {
      nodes: [
        makeNode('h-low', { label: 'zeta', effective_business_impact: 2 }),
        makeNode('h-mid-b', { label: 'beta', effective_business_impact: 4 }),
        makeNode('h-mid-a', { label: 'alpha', effective_business_impact: 4 }),
        makeNode('h-top', { label: 'omega', effective_business_impact: 5 }),
      ],
      edges: [],
    };
    const layout = computeImpactGraphLayout(data);
    expect(layout.columns).toHaveLength(1);
    expect(layout.columns[0]?.nodes.map((n) => n.id)).toEqual([
      'h-top',
      'h-mid-a',
      'h-mid-b',
      'h-low',
    ]);
    expect(layout.positions.get('h-top')?.y).toBe(ROW_START_Y);
    expect(layout.positions.get('h-mid-a')?.y).toBe(ROW_START_Y + ROW_STEP);
    expect(layout.positions.get('h-low')?.y).toBe(ROW_START_Y + 3 * ROW_STEP);
  });

  it('places cycle-participating nodes safely using role-based fallback depth and ignores self-loops', () => {
    const data: Pick<ImpactGraphData, 'nodes' | 'edges'> = {
      nodes: [
        makeNode('host:a', { label: 'a' }),
        makeNode('host:b', { label: 'b' }),
        makeNode('svc:c', { object_type: 'service', label: 'c' }),
        makeNode('bp:d', { object_type: 'service', is_bp_rule: true, label: 'd' }),
      ],
      edges: [
        { from: 'host:a', to: 'host:b', kind: 'parent' },
        { from: 'host:b', to: 'host:a', kind: 'parent' },
        { from: 'host:a', to: 'host:a', kind: 'parent' },
        { from: 'svc:c', to: 'bp:d', kind: 'bp_rule' },
        { from: 'bp:d', to: 'svc:c', kind: 'bp_rule' },
      ],
    };

    const layout = computeImpactGraphLayout(data);
    expect(layout.positions.size).toBe(4);
    expect(layout.positions.get('host:a')).toBeDefined();
    expect(layout.positions.get('host:b')).toBeDefined();
    expect(layout.positions.get('svc:c')).toBeDefined();
    expect(layout.positions.get('bp:d')).toBeDefined();
    expect(layout.columns.map((c) => show(c.title))).toEqual(['Core Hosts', 'Services', 'BP Rules']);
  });

  it('caps topological depth at MAX_TOPO_DEPTH for very deep chains', () => {
    const nodes = Array.from({ length: MAX_TOPO_DEPTH + 5 }, (_, i) =>
      makeNode(`h-${i}`, { label: `h-${i}` }),
    );
    const edges = Array.from({ length: MAX_TOPO_DEPTH + 4 }, (_, i) => ({
      from: `h-${i}`,
      to: `h-${i + 1}`,
      kind: 'parent' as const,
    }));

    const layout = computeImpactGraphLayout({ nodes, edges });
    expect(layout.maxDepth).toBe(MAX_TOPO_DEPTH);
    expect(layout.worldWidth).toBeGreaterThan(MIN_WORLD_WIDTH);
  });

  it('uses generic Layer N title for mixed node types at the same depth', () => {
    const data: Pick<ImpactGraphData, 'nodes' | 'edges'> = {
      nodes: [
        makeNode('host:root', { label: 'root' }),
        makeNode('host:child', { label: 'child-host' }),
        makeNode('svc:orphan', { object_type: 'service', label: 'orphan-svc' }),
      ],
      edges: [{ from: 'host:root', to: 'host:child', kind: 'parent' }],
    };

    const layout = computeImpactGraphLayout(data);
    // Depth 1 contains both host:child and svc:orphan
    expect(layout.columns[1]?.title).toEqual(phrase('Layer {depth}', { depth: 2 }));
  });
});

describe('O(1) spatial grid hitTest', () => {
  const layout = computeImpactGraphLayout({
    nodes: [
      makeNode('host:a', { label: 'a', effective_business_impact: 5 }),
      makeNode('host:b', { label: 'b', effective_business_impact: 2 }),
      makeNode('svc:c', { object_type: 'service', label: 'c' }),
    ],
    edges: [{ from: 'host:a', to: 'svc:c', kind: 'host_service' }],
  });

  it('hits exact node interiors and misses inter-column / inter-row gutters', () => {
    const rectA = layout.positions.get('host:a');
    const rectB = layout.positions.get('host:b');
    const rectC = layout.positions.get('svc:c');
    expect(rectA).toBeDefined();
    expect(rectB).toBeDefined();
    expect(rectC).toBeDefined();
    if (!rectA || !rectB || !rectC) return;

    // Exact top-left and bottom-right boundaries hit
    expect(hitTestLayoutAtWorldPoint(layout, rectA.x, rectA.y)?.id).toBe('host:a');
    expect(hitTestLayoutAtWorldPoint(layout, rectA.x + NODE_W, rectA.y + NODE_H)?.id).toBe('host:a');
    expect(hitTestLayoutAtWorldPoint(layout, rectB.x + 10, rectB.y + 10)?.id).toBe('host:b');
    expect(hitTestLayoutAtWorldPoint(layout, rectC.x + 10, rectC.y + 10)?.id).toBe('svc:c');

    // Horizontal gutter between column 0 and column 1 misses
    expect(hitTestLayoutAtWorldPoint(layout, rectA.x + NODE_W + 5, rectA.y + 10)).toBeNull();
    // Vertical gutter between row 0 and row 1 misses
    expect(hitTestLayoutAtWorldPoint(layout, rectA.x + 10, rectA.y + NODE_H + 5)).toBeNull();
    // Above top row / left of first column / beyond last column / NaN miss
    expect(hitTestLayoutAtWorldPoint(layout, rectA.x + 10, ROW_START_Y - 1)).toBeNull();
    expect(hitTestLayoutAtWorldPoint(layout, COL_START_X - 5, rectA.y + 10)).toBeNull();
    expect(hitTestLayoutAtWorldPoint(layout, rectC.x + COL_GAP + 10, rectC.y + 10)).toBeNull();
    expect(hitTestLayoutAtWorldPoint(layout, Number.NaN, rectA.y + 10)).toBeNull();
  });

  it('converts client coordinates with CSS scaling, pan, and zoom into hit-tests', () => {
    const rectC = layout.positions.get('svc:c');
    expect(rectC).toBeDefined();
    if (!rectC) return;

    // Suppose canvas is 980x420 backing but rendered at CSS 490x210 (scale=2), pan=(20,10), zoom=1.5
    const pan = { x: 20, y: 10 };
    const zoom = 1.5;
    const targetWorldX = rectC.x + 20;
    const targetWorldY = rectC.y + 15;
    const canvasX = targetWorldX * zoom + pan.x;
    const canvasY = targetWorldY * zoom + pan.y;
    const bounds = { left: 100, top: 50, width: 490, height: 210 };
    const clientX = bounds.left + canvasX / 2;
    const clientY = bounds.top + canvasY / 2;

    const hit = hitTestLayoutAtClientPoint(
      layout,
      clientX,
      clientY,
      bounds,
      980,
      420,
      { zoom, pan },
    );
    expect(hit?.id).toBe('svc:c');
    expect(
      hitTestLayoutAtClientPoint(layout, clientX, clientY, bounds, 980, 420, { zoom: 0, pan }),
    ).toBeNull();
  });
});

describe('frustum culling & viewport pan/zoom/clamp math', () => {
  it('computes visible world frustum and culls off-screen columns, rects, and edges', () => {
    const frustum = computeWorldFrustum({ x: -200, y: -100 }, 2, 800, 400, 20);
    // left = 200/2 - 20 = 80, right = (800+200)/2 + 20 = 520
    expect(frustum.left).toBe(80);
    expect(frustum.top).toBe(30);
    expect(frustum.right).toBe(520);
    expect(frustum.bottom).toBe(270);

    expect(isColumnVisible(100, frustum)).toBe(true);
    expect(isColumnVisible(-300, frustum)).toBe(false);
    expect(isColumnVisible(600, frustum)).toBe(false);

    const visibleRect = { x: 100, y: 100, w: NODE_W, h: NODE_H };
    const offRight = { x: 700, y: 100, w: NODE_W, h: NODE_H };
    const offBottom = { x: 100, y: 400, w: NODE_W, h: NODE_H };
    expect(isRectVisible(visibleRect, frustum)).toBe(true);
    expect(isRectVisible(offRight, frustum)).toBe(false);
    expect(isRectVisible(offBottom, frustum)).toBe(false);

    // Edge spanning across the frustum stays visible even if target node is off-right
    expect(isEdgeVisible(visibleRect, offRight, frustum)).toBe(true);
    // Edge completely below frustum is culled
    expect(isEdgeVisible(offBottom, { x: 350, y: 420, w: NODE_W, h: NODE_H }, frustum)).toBe(false);
  });

  it('computes related node sets for hover highlighting', () => {
    const adjacency = new Map<string, Set<string>>([
      ['a', new Set(['b', 'c'])],
      ['b', new Set(['a'])],
    ]);
    expect(getRelatedNodeIds(adjacency, null).size).toBe(0);
    expect(Array.from(getRelatedNodeIds(adjacency, 'a')).sort()).toEqual(['a', 'b', 'c']);
    expect(Array.from(getRelatedNodeIds(adjacency, 'isolated'))).toEqual(['isolated']);
  });

  it('clamps viewport height, zoom, pan, and zooms around client pointer', () => {
    expect(computeViewportHeight(100)).toBe(MIN_WORLD_HEIGHT);
    expect(computeViewportHeight(520)).toBe(520);
    expect(computeViewportHeight(2000)).toBe(MAX_VIEWPORT_HEIGHT);

    expect(clampZoom(0.1)).toBe(MIN_ZOOM);
    expect(clampZoom(5)).toBe(MAX_ZOOM);
    expect(clampZoom(Number.NaN)).toBe(1);
    expect(stepZoom(1, 1.15)).toBe(1.15);
    expect(stepZoom(1, 0.85)).toBe(0.85);
    expect(stepZoom(2.5, 1.15)).toBe(MAX_ZOOM);

    expect(applyPanDelta({ x: 10, y: -5 }, 25, 15)).toEqual({ x: 35, y: 10 });
    expect(resetViewport()).toEqual({ zoom: 1, pan: { x: 0, y: 0 } });

    // Clamping pan prevents losing the graph completely off-screen
    expect(clampPan({ x: 5000, y: -5000 }, 1, 1000, 600, 800, 420, 80)).toEqual({
      x: 720,
      y: -520,
    });
    expect(clampPan({ x: 0, y: 0 }, 1, 1000, 600, 800, 420, 80)).toEqual({ x: 0, y: 0 });

    // Zoom around client point keeps world coordinate pinned
    const zoomed = zoomAroundClientPoint(
      200,
      100,
      { left: 0, top: 0, width: 980, height: 420 },
      980,
      420,
      { zoom: 1, pan: { x: 0, y: 0 } },
      -100,
    );
    expect(zoomed.zoom).toBe(1.12);
    expect((200 - zoomed.pan.x) / zoomed.zoom).toBeCloseTo(200, 4);
    expect((100 - zoomed.pan.y) / zoomed.zoom).toBeCloseTo(100, 4);
  });
});

describe('fitViewportToBounds, centerOnNode, findMatchingNodes & minimap geometry', () => {
  it('fits large multi-column graphs into the viewport without exceeding zoom 1', () => {
    const empty = computeImpactGraphLayout({ nodes: [], edges: [] });
    expect(fitViewportToBounds(empty, 900, 420)).toEqual(resetViewport());

    // Wide 6-column chain (worldWidth > 1400) scales down cleanly to fit inside 800x420.
    const nodes = Array.from({ length: 6 }, (_, i) => makeNode(`h-${i}`, { label: `h-${i}` }));
    const edges = Array.from({ length: 5 }, (_, i) => ({
      from: `h-${i}`,
      to: `h-${i + 1}`,
      kind: 'parent' as const,
    }));
    const layout = computeImpactGraphLayout({ nodes, edges });
    const fitted = fitViewportToBounds(layout, 800, 420, 24);
    expect(fitted.zoom).toBeGreaterThanOrEqual(MIN_ZOOM);
    expect(fitted.zoom).toBeLessThan(1);

    // Every node rect projects inside [0, 800] x [0, 420].
    for (const rect of layout.rects) {
      const sx1 = rect.x * fitted.zoom + fitted.pan.x;
      const sx2 = (rect.x + rect.w) * fitted.zoom + fitted.pan.x;
      const sy1 = rect.y * fitted.zoom + fitted.pan.y;
      const sy2 = (rect.y + rect.h) * fitted.zoom + fitted.pan.y;
      expect(sx1).toBeGreaterThanOrEqual(0);
      expect(sx2).toBeLessThanOrEqual(800);
      expect(sy1).toBeGreaterThanOrEqual(0);
      expect(sy2).toBeLessThanOrEqual(420);
    }

    // Small single-node graph caps zoom at 1 (never blows up giant cards).
    const small = computeImpactGraphLayout({ nodes: [makeNode('host:only')], edges: [] });
    expect(fitViewportToBounds(small, 980, 420).zoom).toBe(1);
  });

  it('centers viewport on a target node and returns null for unknown IDs', () => {
    const nodes = Array.from({ length: 12 }, (_, i) =>
      makeNode(`host:n-${i}`, { label: `n-${i}`, effective_business_impact: 5 - (i % 5) }),
    );
    const layout = computeImpactGraphLayout({ nodes, edges: [] });
    expect(centerOnNode(layout, 'host:missing', 900, 420, 1)).toBeNull();

    const targetId = 'host:n-8';
    const rect = layout.positions.get(targetId);
    expect(rect).toBeDefined();
    if (!rect) return;

    const centered = centerOnNode(layout, targetId, 900, 420, 0.5, 0.9);
    expect(centered).not.toBeNull();
    if (!centered) return;
    expect(centered.zoom).toBe(0.9);
    const projectedCenterX = (rect.x + rect.w / 2) * centered.zoom + centered.pan.x;
    const projectedCenterY = (rect.y + rect.h / 2) * centered.zoom + centered.pan.y;
    expect(projectedCenterX).toBeCloseTo(450, 0);
    expect(projectedCenterY).toBeCloseTo(210, 0);
  });

  it('ranks matching nodes with exact/prefix matches before substring matches', () => {
    const nodes = [
      makeNode('host:app-db-01', { host_name: 'app-db-01', label: 'app-db-01', effective_business_impact: 5 }),
      makeNode('host:db-01', { host_name: 'db-01', label: 'db-01', effective_business_impact: 3 }),
      makeNode('host:db', { host_name: 'db', label: 'db', effective_business_impact: 2 }),
      makeNode('host:web-01', { host_name: 'web-01', label: 'web-01', realm: 'db-realm' }),
    ];
    expect(findMatchingNodes(nodes, '   ')).toEqual([]);
    expect(findMatchingNodes(nodes, 'db').map((n) => n.id)).toEqual([
      'host:db',
      'host:db-01',
      'host:app-db-01',
      'host:web-01',
    ]);
    expect(impactNodeIdForObject('web-01')).toBe('host:web-01');
    expect(impactNodeIdForObject('web-01', 'HTTP')).toBe('service:web-01/HTTP');
  });

  it('computes minimap viewport projection and converts minimap clicks back to clamped pan', () => {
    const layout = computeImpactGraphLayout({
      nodes: Array.from({ length: 10 }, (_, i) => makeNode(`host:h-${i}`)),
      edges: [],
    });
    const geom = computeMinimapGeometry(
      layout,
      { zoom: 1, pan: { x: 0, y: 0 } },
      800,
      420,
      176,
      100,
    );
    expect(geom.scale).toBeGreaterThan(0);
    expect(geom.viewportRect.w).toBeGreaterThanOrEqual(6);
    expect(geom.viewportRect.h).toBeGreaterThanOrEqual(6);
    expect(geom.viewportRect.x + geom.viewportRect.w).toBeLessThanOrEqual(176);
    expect(geom.viewportRect.y + geom.viewportRect.h).toBeLessThanOrEqual(100);

    const panned = minimapPointToPan(88, 50, layout, 1, 800, 420, 176, 100);
    expect(Number.isFinite(panned.x)).toBe(true);
    expect(Number.isFinite(panned.y)).toBe(true);
  });
});
