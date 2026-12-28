// SPDX-License-Identifier: AGPL-3.0-or-later

export interface CanvasBounds {
  left: number;
  top: number;
  width: number;
  height: number;
}

export interface Point2D {
  x: number;
  y: number;
}

export function screenToWorldCoords(
  clientX: number,
  clientY: number,
  bounds: CanvasBounds,
  canvasWidth: number,
  viewportHeight: number,
  pan: Point2D,
  zoom: number,
): { worldX: number; worldY: number; canvasX: number; canvasY: number } {
  const scaleX = bounds.width > 0 ? canvasWidth / bounds.width : 1;
  const scaleY = bounds.height > 0 ? viewportHeight / bounds.height : 1;
  const canvasX = (clientX - bounds.left) * scaleX;
  const canvasY = (clientY - bounds.top) * scaleY;
  return {
    canvasX,
    canvasY,
    worldX: (canvasX - pan.x) / zoom,
    worldY: (canvasY - pan.y) / zoom,
  };
}

export function computeZoomAroundPointer(
  pointerX: number,
  pointerY: number,
  prevZoom: number,
  prevPan: Point2D,
  deltaY: number,
): { zoom: number; pan: Point2D } {
  const factor = deltaY < 0 ? 1.12 : 0.89;
  const nextZoom = Math.max(0.35, Math.min(2.5, Number((prevZoom * factor).toFixed(2))));
  if (nextZoom === prevZoom) {
    return { zoom: prevZoom, pan: prevPan };
  }
  const ratio = nextZoom / prevZoom;
  return {
    zoom: nextZoom,
    pan: {
      x: pointerX - (pointerX - prevPan.x) * ratio,
      y: pointerY - (pointerY - prevPan.y) * ratio,
    },
  };
}
