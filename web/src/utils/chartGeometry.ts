// SPDX-License-Identifier: AGPL-3.0-or-later

import type { SLADailyRollupPoint } from '../api/enterprise';
import type { PerfdataPoint } from '../api/types';

export interface ChartPadding {
  readonly top: number;
  readonly right: number;
  readonly bottom: number;
  readonly left: number;
}

export const DEFAULT_PERFDATA_WIDTH = 760;
export const DEFAULT_PERFDATA_PAD: ChartPadding = {
  top: 20,
  right: 24,
  bottom: 32,
  left: 54,
};

export interface NumericRange {
  readonly min: number;
  readonly max: number;
}

export interface ChartYTick {
  readonly ratio: number;
  readonly value: number;
  readonly y: number;
  readonly label: string;
}

export interface PerfdataPlot {
  readonly width: number;
  readonly height: number;
  readonly pad: ChartPadding;
  readonly plotW: number;
  readonly plotH: number;
  readonly minVal: number;
  readonly maxVal: number;
  readonly spanY: number;
  readonly xCoords: readonly number[];
  readonly yCoords: readonly number[];
  readonly linePath: string;
  readonly areaPath: string;
  readonly bandPath: string;
  readonly yTicks: readonly ChartYTick[];
  readonly warn: number | undefined;
  readonly warnY: number | null;
  readonly crit: number | undefined;
  readonly critY: number | null;
  readonly uom: string;
  readonly last: number;
  readonly max: number;
  readonly avg: number;
  readonly hasBand: boolean;
}

export interface DailySlaTrendPoint {
  readonly day: string;
  readonly pct: number;
  readonly unplanned: number;
}

/**
 * Single-pass finite min/max computation without argument spreads (`Math.min(...arr)`),
 * safe for arbitrarily large arrays and ignoring NaN/Infinity values.
 */
export function finiteMinMax(values: Iterable<number>): NumericRange | null {
  let min = Infinity;
  let max = -Infinity;
  let found = false;
  for (const v of values) {
    if (!Number.isFinite(v)) continue;
    if (v < min) min = v;
    if (v > max) max = v;
    found = true;
  }
  return found ? { min, max } : null;
}

/**
 * Formats a numeric axis tick with precision adapted to its magnitude.
 */
export function formatAxisTick(val: number): string {
  if (!Number.isFinite(val)) return '0';
  const abs = Math.abs(val);
  if (abs >= 100) return val.toFixed(0);
  if (abs < 10) return val.toFixed(2);
  return val.toFixed(1);
}

/**
 * Maps a data value onto SVG Y coordinates inside the plot area.
 */
export function valueToY(
  value: number,
  minVal: number,
  spanY: number,
  padTop: number,
  plotH: number,
): number {
  const safeSpan = spanY === 0 || !Number.isFinite(spanY) ? 1 : spanY;
  return padTop + plotH - ((value - minVal) / safeSpan) * plotH;
}

/**
 * Finds the index of the sample closest to the given SVG X coordinate.
 */
export function findNearestPointIndex(
  xCoords: readonly number[],
  svgX: number,
): number | null {
  const first = xCoords[0];
  if (first === undefined || !Number.isFinite(svgX)) return null;
  let nearest = 0;
  let bestDist = Math.abs(first - svgX);
  for (let i = 1; i < xCoords.length; i += 1) {
    const x = xCoords[i];
    if (x === undefined) continue;
    const dist = Math.abs(x - svgX);
    if (dist < bestDist) {
      bestDist = dist;
      nearest = i;
    }
  }
  return nearest;
}

/**
 * Computes pure SVG plot geometry, adaptive Y bounds, threshold lines, summary stats,
 * and hourly min/max envelope paths for a perfdata time series.
 */
export function computePerfdataPlot(
  points: readonly PerfdataPoint[],
  width = DEFAULT_PERFDATA_WIDTH,
  height = 220,
  pad: ChartPadding = DEFAULT_PERFDATA_PAD,
): PerfdataPlot | null {
  if (points.length === 0) return null;

  const plotW = Math.max(1, width - pad.left - pad.right);
  const plotH = Math.max(1, height - pad.top - pad.bottom);

  let allMin = Infinity;
  let allMax = -Infinity;
  let valMax = -Infinity;
  let foundVal = false;
  let valSum = 0;
  let valCount = 0;
  let last = 0;
  let warn: number | undefined;
  let crit: number | undefined;
  let hasBand = false;

  const includeBound = (v: number) => {
    if (!Number.isFinite(v)) return;
    if (v < allMin) allMin = v;
    if (v > allMax) allMax = v;
  };

  for (const p of points) {
    if (Number.isFinite(p.value)) {
      includeBound(p.value);
      if (p.value > valMax) valMax = p.value;
      foundVal = true;
      valSum += p.value;
      valCount += 1;
      last = p.value;
    }
    if (p.warn != null && Number.isFinite(p.warn)) {
      includeBound(p.warn);
      warn = p.warn;
    }
    if (p.crit != null && Number.isFinite(p.crit)) {
      includeBound(p.crit);
      crit = p.crit;
    }
    if (p.min != null && Number.isFinite(p.min)) {
      includeBound(p.min);
    }
    if (p.max != null && Number.isFinite(p.max)) {
      includeBound(p.max);
    }
    if (p.min != null && p.max != null) {
      hasBand = true;
    }
  }

  const hasBounds = Number.isFinite(allMin) && Number.isFinite(allMax);
  const rawMin = hasBounds ? allMin : 0;
  const rawMax = hasBounds ? allMax : 1;
  const dataSpan = rawMax - rawMin;

  let minVal: number;
  let maxVal: number;
  if (dataSpan === 0) {
    const padY = Math.max(Math.abs(rawMax) * 0.1, 1);
    minVal = rawMin >= 0 ? Math.max(0, rawMin - padY) : rawMin - padY;
    maxVal = rawMax + padY;
  } else {
    const padY = dataSpan * 0.12;
    // Preserve high-baseline series detail instead of clamping down to 0 unless data/min warrants it.
    minVal = rawMin >= 0 && rawMin - padY <= 0 ? 0 : rawMin - padY;
    maxVal = rawMax + padY;
  }

  const spanY = maxVal - minVal || 1;

  const timestamps = new Array<number>(points.length);
  let allValidTs = true;
  for (let i = 0; i < points.length; i += 1) {
    const p = points[i];
    const ts = p ? Date.parse(p.time) : Number.NaN;
    timestamps[i] = ts;
    if (!Number.isFinite(ts)) {
      allValidTs = false;
    }
  }
  const tsBounds = allValidTs ? finiteMinMax(timestamps) : null;
  const minTs = tsBounds ? tsBounds.min : 0;
  const maxTs = tsBounds ? tsBounds.max : Math.max(points.length - 1, 0);
  const tsSpan = maxTs - minTs;

  const xCoords = new Array<number>(points.length);
  const yCoords = new Array<number>(points.length);
  const lineSegments = new Array<string>(points.length);

  for (let i = 0; i < points.length; i += 1) {
    const p = points[i];
    let x: number;
    if (points.length === 1 || (allValidTs && tsSpan === 0)) {
      x = pad.left + plotW / 2;
    } else if (allValidTs) {
      const ts = timestamps[i] ?? minTs;
      x = pad.left + ((ts - minTs) / tsSpan) * plotW;
    } else {
      x = pad.left + (i / (points.length - 1)) * plotW;
    }
    const safeVal = p && Number.isFinite(p.value) ? p.value : minVal;
    const y = valueToY(safeVal, minVal, spanY, pad.top, plotH);
    xCoords[i] = x;
    yCoords[i] = y;
    lineSegments[i] = `${i === 0 ? 'M' : 'L'}${x.toFixed(1)},${y.toFixed(1)}`;
  }

  const linePath = lineSegments.join(' ');
  const firstX = xCoords[0] ?? pad.left;
  const lastX = xCoords[points.length - 1] ?? pad.left;
  const baselineY = (pad.top + plotH).toFixed(1);
  const areaPath = `${linePath} L${lastX.toFixed(1)},${baselineY} L${firstX.toFixed(1)},${baselineY} Z`;

  let bandPath = '';
  if (hasBand && points.length > 1) {
    const upperSegments = new Array<string>(points.length);
    const lowerSegments = new Array<string>(points.length);
    for (let i = 0; i < points.length; i += 1) {
      const p = points[i];
      const x = xCoords[i] ?? pad.left;
      const hi = p && p.max != null && Number.isFinite(p.max) ? p.max : p?.value ?? minVal;
      upperSegments[i] = `${i === 0 ? 'M' : 'L'}${x.toFixed(1)},${valueToY(hi, minVal, spanY, pad.top, plotH).toFixed(1)}`;

      const revIdx = points.length - 1 - i;
      const revP = points[revIdx];
      const revX = xCoords[revIdx] ?? pad.left;
      const lo =
        revP && revP.min != null && Number.isFinite(revP.min) ? revP.min : revP?.value ?? minVal;
      lowerSegments[i] = `L${revX.toFixed(1)},${valueToY(lo, minVal, spanY, pad.top, plotH).toFixed(1)}`;
    }
    bandPath = `${upperSegments.join(' ')} ${lowerSegments.join(' ')} Z`;
  }

  const yTicks: ChartYTick[] = [0, 0.25, 0.5, 0.75, 1].map((ratio) => {
    const value = minVal + spanY * ratio;
    return {
      ratio,
      value,
      y: valueToY(value, minVal, spanY, pad.top, plotH),
      label: formatAxisTick(value),
    };
  });

  const lastPoint = points[points.length - 1];
  return {
    width,
    height,
    pad,
    plotW,
    plotH,
    minVal,
    maxVal,
    spanY,
    xCoords,
    yCoords,
    linePath,
    areaPath,
    bandPath,
    yTicks,
    warn,
    warnY: warn !== undefined ? valueToY(warn, minVal, spanY, pad.top, plotH) : null,
    crit,
    critY: crit !== undefined ? valueToY(crit, minVal, spanY, pad.top, plotH) : null,
    uom: lastPoint?.uom ?? '',
    last,
    max: foundVal ? valMax : 0,
    avg: valCount > 0 ? valSum / valCount : 0,
    hasBand,
  };
}

/**
 * Aggregates per-object daily SLA rollup rows into a chronologically sorted
 * daily availability percentage & unplanned-downtime series.
 */
export function aggregateDailySlaTrend(
  points: ReadonlyArray<
    Pick<
      SLADailyRollupPoint,
      'day' | 'total_seconds' | 'available_seconds' | 'unplanned_downtime_seconds'
    >
  >,
): DailySlaTrendPoint[] {
  const byDay = new Map<
    string,
    { day: string; total: number; avail: number; unplanned: number }
  >();
  for (const p of points) {
    const dayKey = p.day.slice(0, 10);
    const cur = byDay.get(dayKey) ?? { day: dayKey, total: 0, avail: 0, unplanned: 0 };
    cur.total += p.total_seconds;
    cur.avail += p.available_seconds;
    cur.unplanned += p.unplanned_downtime_seconds;
    byDay.set(dayKey, cur);
  }
  return Array.from(byDay.values())
    .sort((a, b) => a.day.localeCompare(b.day))
    .map((d) => ({
      day: d.day,
      pct: d.total > 0 ? (d.avail / d.total) * 100 : 100,
      unplanned: d.unplanned,
    }));
}
