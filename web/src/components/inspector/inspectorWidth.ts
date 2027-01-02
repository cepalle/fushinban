// SPDX-License-Identifier: AGPL-3.0-or-later

export const INSPECTOR_WIDTH_STORAGE_KEY = 'fushinban_inspector_width_px';

/** 24rem (384px) minimum docked width. */
export const MIN_INSPECTOR_WIDTH = 384;
/** 30rem (480px) default docked width. */
export const DEFAULT_INSPECTOR_WIDTH = 480;
/** 42rem (672px) maximum docked width. */
export const MAX_INSPECTOR_WIDTH = 672;
/** Keyboard resize step when adjusting the docked panel separator. */
export const INSPECTOR_KEYBOARD_STEP = 24;

export function clampInspectorWidth(widthPx: number): number {
  if (!Number.isFinite(widthPx)) return DEFAULT_INSPECTOR_WIDTH;
  return Math.round(Math.min(MAX_INSPECTOR_WIDTH, Math.max(MIN_INSPECTOR_WIDTH, widthPx)));
}

export function parseInspectorWidth(raw: string | null): number {
  if (raw === null || raw.trim() === '') return DEFAULT_INSPECTOR_WIDTH;
  const parsed = Number(raw);
  return Number.isFinite(parsed) ? clampInspectorWidth(parsed) : DEFAULT_INSPECTOR_WIDTH;
}

/** Resizing from the left edge: dragging left (negative deltaX) widens the right-docked panel. */
export function resizeInspectorWidth(startWidth: number, deltaX: number): number {
  if (!Number.isFinite(deltaX)) return clampInspectorWidth(startWidth);
  return clampInspectorWidth(startWidth - deltaX);
}
