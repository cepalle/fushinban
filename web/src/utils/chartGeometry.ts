// SPDX-License-Identifier: AGPL-3.0-or-later

import type { SLADailyRollupPoint } from '../api/enterprise';
import type { HistogramBucket, PerfdataPoint, StateHistoryEntry } from '../api/types';
import { t } from '../i18n/i18n';
import { assertNever } from './assertNever';
import type { NagiosDateFormat } from './dateFormat';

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

export type YScaleMode = 'auto' | 'thresholds' | 'zero';

export function isYScaleMode(value: unknown): value is YScaleMode {
  return value === 'auto' || value === 'thresholds' || value === 'zero';
}

export interface NumericRange {
  readonly min: number;
  readonly max: number;
}

export interface SeriesStats {
  readonly min: number;
  readonly avg: number;
  readonly p95: number;
  readonly max: number;
  readonly last: number;
  readonly count: number;
}

export interface ChartYTick {
  readonly ratio: number;
  readonly value: number;
  readonly y: number;
  readonly label: string;
}

export interface ChartXTick {
  readonly x: number;
  readonly timeMs: number;
  readonly textAnchor: 'start' | 'middle' | 'end';
}

export interface OffScaleThreshold {
  readonly kind: 'warn' | 'crit';
  readonly value: number;
  readonly direction: 'above' | 'below';
}

export interface ThresholdBand {
  readonly kind: 'warn' | 'crit';
  readonly y: number;
  readonly height: number;
}

export interface ThresholdGeometry {
  readonly warnY: number | null;
  readonly critY: number | null;
  readonly offScaleThresholds: readonly OffScaleThreshold[];
  readonly thresholdBands: readonly ThresholdBand[];
}

export interface PerfdataTimeWindow {
  readonly from: string;
  readonly to: string;
}

export interface PerfdataStateMarker {
  readonly at: string;
  readonly state: string;
  readonly stateType?: string;
  readonly output?: string;
}

export interface PositionedStateMarker {
  readonly id: string;
  readonly at: string;
  readonly ts: number;
  readonly x: number;
  readonly state: string;
  readonly stateType?: string;
  readonly output?: string;
  readonly color: string;
}

export interface TooltipPosition {
  readonly leftPct: number;
  readonly topPct: number;
  readonly flipLeft: boolean;
}

export interface PerfdataPlot {
  readonly width: number;
  readonly height: number;
  readonly pad: ChartPadding;
  readonly plotW: number;
  readonly plotH: number;
  readonly yScaleMode: YScaleMode;
  readonly minVal: number;
  readonly maxVal: number;
  readonly spanY: number;
  readonly minTs: number;
  readonly maxTs: number;
  readonly hasValidTimestamps: boolean;
  readonly xCoords: readonly number[];
  readonly yCoords: readonly number[];
  readonly linePath: string;
  readonly areaPath: string;
  readonly bandPath: string;
  readonly yTicks: readonly ChartYTick[];
  readonly xTicks: readonly ChartXTick[];
  readonly warn: number | undefined;
  readonly warnY: number | null;
  readonly crit: number | undefined;
  readonly critY: number | null;
  readonly offScaleThresholds: readonly OffScaleThreshold[];
  readonly thresholdBands: readonly ThresholdBand[];
  readonly uom: string;
  readonly min: number;
  readonly avg: number;
  readonly p95: number;
  readonly max: number;
  readonly last: number;
  readonly hasBand: boolean;
}

export interface DailySlaTrendPoint {
  readonly day: string;
  readonly pct: number;
  readonly unplanned: number;
}

export type SlaBarStatus = 'met' | 'warning' | 'breached';

export interface TimelineSegment {
  readonly id: number | string;
  readonly startMs: number;
  readonly endMs: number;
  readonly widthPct: number;
  readonly xPct: number;
  readonly color: string;
  readonly stateLabel: string;
  readonly stateTypeLabel: string;
  readonly output: string;
  readonly durationMs: number;
}

export interface StateHistoryTimeline {
  readonly segments: readonly TimelineSegment[];
  readonly startMs: number;
  readonly endMs: number;
}

export interface HistogramSeriesSpec {
  readonly key: string;
  readonly color: string;
  readonly label: string;
}

export const HISTOGRAM_SERIES: readonly HistogramSeriesSpec[] = [
  { key: 'CRITICAL', color: '#f43f5e', label: 'CRITICAL' },
  { key: 'DOWN', color: '#e11d48', label: 'DOWN' },
  { key: 'UNREACHABLE', color: '#f97316', label: 'UNREACHABLE' },
  { key: 'WARNING', color: '#f59e0b', label: 'WARNING' },
  { key: 'UNKNOWN', color: '#8b5cf6', label: 'UNKNOWN' },
  { key: 'OK', color: '#10b981', label: 'OK' },
  { key: 'UP', color: '#059669', label: 'UP' },
];

export interface HistogramBarRect {
  readonly key: string;
  readonly label: string;
  readonly count: number;
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
  readonly color: string;
  readonly title: string;
}

export interface HistogramColumnLayout {
  readonly label: string;
  readonly timestamp: string;
  readonly total: number;
  readonly slotX: number;
  readonly slotWidth: number;
  readonly centerX: number;
  readonly topY: number;
  readonly bars: readonly HistogramBarRect[];
}

export interface CategoryAxisTick {
  readonly x: number;
  readonly label: string;
  readonly textAnchor: 'start' | 'middle' | 'end';
}

export interface HistogramChartLayout {
  readonly viewBoxWidth: number;
  readonly viewBoxHeight: number;
  readonly pad: ChartPadding;
  readonly plotW: number;
  readonly plotH: number;
  readonly maxBucketTotal: number;
  readonly yMax: number;
  readonly yTicks: readonly ChartYTick[];
  readonly xTicks: readonly CategoryAxisTick[];
  readonly columns: readonly HistogramColumnLayout[];
}

export interface SlaTrendChartOptions {
  readonly targetPct?: number;
  readonly warningThresholdPct?: number;
  readonly width?: number;
  readonly height?: number;
}

export interface SlaTrendBar {
  readonly day: string;
  readonly pct: number;
  readonly unplanned: number;
  readonly status: SlaBarStatus;
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
  readonly centerX: number;
  readonly fill: string;
}

export interface SlaTrendChartLayout {
  readonly viewBoxWidth: number;
  readonly viewBoxHeight: number;
  readonly pad: ChartPadding;
  readonly plotW: number;
  readonly plotH: number;
  readonly yMin: number;
  readonly yMax: number;
  readonly targetPct: number;
  readonly warningThresholdPct: number;
  readonly targetY: number;
  readonly yTicks: readonly ChartYTick[];
  readonly xTicks: readonly CategoryAxisTick[];
  readonly bars: readonly SlaTrendBar[];
}

const TIME_TICK_STEPS_MS: readonly number[] = [
  1_000,
  5_000,
  10_000,
  15_000,
  30_000,
  60_000,
  2 * 60_000,
  5 * 60_000,
  10 * 60_000,
  15 * 60_000,
  30 * 60_000,
  3_600_000,
  2 * 3_600_000,
  3 * 3_600_000,
  6 * 3_600_000,
  12 * 3_600_000,
  86_400_000,
  2 * 86_400_000,
  5 * 86_400_000,
  7 * 86_400_000,
  14 * 86_400_000,
  30 * 86_400_000,
];

function pad2(n: number): string {
  return String(n).padStart(2, '0');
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
 * Pure linear-interpolated percentile (`percentile_cont`) over finite numeric samples.
 * Never mutates the input array and uses no argument spreads.
 */
export function computePercentile(values: Iterable<number>, percentile: number): number {
  const finite: number[] = [];
  for (const v of values) {
    if (Number.isFinite(v)) finite.push(v);
  }
  if (finite.length === 0) return 0;
  finite.sort((a, b) => a - b);
  if (finite.length === 1) return finite[0] ?? 0;
  const clamped = Math.max(0, Math.min(1, percentile));
  const pos = clamped * (finite.length - 1);
  const lo = Math.floor(pos);
  const hi = Math.ceil(pos);
  const loVal = finite[lo] ?? 0;
  const hiVal = finite[hi] ?? loVal;
  return loVal + (hiVal - loVal) * (pos - lo);
}

/**
 * Pure summary statistics (`min`, `avg`, `p95`, `max`, `last`) over finite samples.
 */
export function computeSeriesStats(values: Iterable<number>): SeriesStats {
  const finite: number[] = [];
  let min = Infinity;
  let max = -Infinity;
  let sum = 0;
  let last = 0;
  for (const v of values) {
    if (!Number.isFinite(v)) continue;
    finite.push(v);
    if (v < min) min = v;
    if (v > max) max = v;
    sum += v;
    last = v;
  }
  if (finite.length === 0) {
    return { min: 0, avg: 0, p95: 0, max: 0, last: 0, count: 0 };
  }
  return {
    min,
    avg: sum / finite.length,
    p95: computePercentile(finite, 0.95),
    max,
    last,
    count: finite.length,
  };
}

/**
 * Builds a closed SVG path string for a rectangle (useful for shaded bands and brush overlays).
 */
export function rectPath(x: number, y: number, width: number, height: number): string {
  if (width <= 0 || height <= 0) return '';
  const x0 = x.toFixed(1);
  const y0 = y.toFixed(1);
  const x1 = (x + width).toFixed(1);
  const y1 = (y + height).toFixed(1);
  return `M${x0},${y0} H${x1} V${y1} H${x0} Z`;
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
 * Computes threshold line Y coordinates, shaded warn/crit bands (handling both high-is-bad and
 * inverted low-is-bad thresholds), and off-scale badges when thresholds lie outside [minVal, maxVal].
 */
export function computeThresholdGeometry(
  warn: number | undefined,
  crit: number | undefined,
  minVal: number,
  maxVal: number,
  padTop: number,
  plotH: number,
): ThresholdGeometry {
  const spanY = maxVal - minVal || 1;
  const validWarn = warn !== undefined && Number.isFinite(warn) ? warn : undefined;
  const validCrit = crit !== undefined && Number.isFinite(crit) ? crit : undefined;

  const offScaleThresholds: OffScaleThreshold[] = [];
  let warnY: number | null = null;
  let critY: number | null = null;

  if (validWarn !== undefined) {
    if (validWarn >= minVal && validWarn <= maxVal) {
      warnY = valueToY(validWarn, minVal, spanY, padTop, plotH);
    } else {
      offScaleThresholds.push({
        kind: 'warn',
        value: validWarn,
        direction: validWarn > maxVal ? 'above' : 'below',
      });
    }
  }

  if (validCrit !== undefined) {
    if (validCrit >= minVal && validCrit <= maxVal) {
      critY = valueToY(validCrit, minVal, spanY, padTop, plotH);
    } else {
      offScaleThresholds.push({
        kind: 'crit',
        value: validCrit,
        direction: validCrit > maxVal ? 'above' : 'below',
      });
    }
  }

  const thresholdBands: ThresholdBand[] = [];
  const pushBand = (kind: 'warn' | 'crit', loVal: number, hiVal: number) => {
    const clampedLo = Math.max(minVal, loVal);
    const clampedHi = Math.min(maxVal, hiVal);
    if (clampedHi <= clampedLo) return;
    const yTop = valueToY(clampedHi, minVal, spanY, padTop, plotH);
    const yBot = valueToY(clampedLo, minVal, spanY, padTop, plotH);
    const height = yBot - yTop;
    if (height > 0.5) {
      thresholdBands.push({ kind, y: yTop, height });
    }
  };

  if (validWarn !== undefined && validCrit !== undefined) {
    if (validCrit >= validWarn) {
      pushBand('warn', validWarn, validCrit);
      pushBand('crit', validCrit, maxVal);
    } else {
      pushBand('warn', validCrit, validWarn);
      pushBand('crit', minVal, validCrit);
    }
  } else if (validWarn !== undefined) {
    pushBand('warn', validWarn, maxVal);
  } else if (validCrit !== undefined) {
    pushBand('crit', validCrit, maxVal);
  }

  return { warnY, critY, offScaleThresholds, thresholdBands };
}

/**
 * Computes 4–6 span-adaptive X-axis time ticks (or 2 compact endpoint ticks when targetCount <= 2).
 */
export function computeTimeTicks(
  minTs: number,
  maxTs: number,
  padLeft: number,
  plotW: number,
  targetCount = 5,
): ChartXTick[] {
  if (!Number.isFinite(minTs) || !Number.isFinite(maxTs)) return [];
  const anchorFor = (x: number): 'start' | 'middle' | 'end' => {
    if (x <= padLeft + 36) return 'start';
    if (x >= padLeft + plotW - 36) return 'end';
    return 'middle';
  };
  if (maxTs <= minTs) {
    return [{ x: padLeft + plotW / 2, timeMs: minTs, textAnchor: 'middle' }];
  }
  if (targetCount <= 2) {
    return [
      { x: padLeft, timeMs: minTs, textAnchor: 'start' },
      { x: padLeft + plotW, timeMs: maxTs, textAnchor: 'end' },
    ];
  }

  const span = maxTs - minTs;
  const minWanted = Math.max(3, targetCount - 1);
  const maxWanted = targetCount + 1;

  for (const step of TIME_TICK_STEPS_MS) {
    const first = Math.ceil(minTs / step) * step;
    const count = first <= maxTs ? Math.floor((maxTs - first) / step) + 1 : 0;
    if (count >= minWanted && count <= maxWanted) {
      const ticks: ChartXTick[] = [];
      for (let ts = first; ts <= maxTs; ts += step) {
        const x = padLeft + ((ts - minTs) / span) * plotW;
        ticks.push({ x, timeMs: ts, textAnchor: anchorFor(x) });
      }
      return ticks;
    }
  }

  const steps = Math.max(2, targetCount);
  const ticks: ChartXTick[] = [];
  for (let i = 0; i < steps; i += 1) {
    const ratio = i / (steps - 1);
    const timeMs = Math.round(minTs + span * ratio);
    const x = padLeft + plotW * ratio;
    ticks.push({ x, timeMs, textAnchor: i === 0 ? 'start' : i === steps - 1 ? 'end' : 'middle' });
  }
  return ticks;
}

/**
 * Formats a chart axis timestamp adapted to the total visible time span and user date format.
 */
export function formatAdaptiveAxisTime(
  timeMs: number,
  spanMs: number,
  format: NagiosDateFormat,
  compact = false,
): string {
  if (!Number.isFinite(timeMs)) return '—';
  const d = new Date(timeMs);
  if (Number.isNaN(d.getTime())) return '—';

  const useUtc = format === 'strict-iso8601';
  const yyyy = useUtc ? d.getUTCFullYear() : d.getFullYear();
  const mm = pad2((useUtc ? d.getUTCMonth() : d.getMonth()) + 1);
  const dd = pad2(useUtc ? d.getUTCDate() : d.getDate());
  const hh = pad2(useUtc ? d.getUTCHours() : d.getHours());
  const min = pad2(useUtc ? d.getUTCMinutes() : d.getMinutes());
  const ss = pad2(useUtc ? d.getUTCSeconds() : d.getSeconds());
  const tz = useUtc ? 'Z' : '';

  const shortDate = (): string => {
    switch (format) {
      case 'euro':
        return `${dd}/${mm}`;
      case 'us':
        return `${mm}/${dd}`;
      case 'iso8601':
      case 'strict-iso8601':
        return `${mm}-${dd}`;
      default:
        return assertNever(format, 'NagiosDateFormat');
    }
  };

  const fullDate = (): string => {
    switch (format) {
      case 'euro':
        return `${dd}-${mm}-${yyyy}`;
      case 'us':
        return `${mm}-${dd}-${yyyy}`;
      case 'iso8601':
      case 'strict-iso8601':
        return `${yyyy}-${mm}-${dd}`;
      default:
        return assertNever(format, 'NagiosDateFormat');
    }
  };

  if (spanMs < 15 * 60_000) {
    return compact ? `${hh}:${min}${tz}` : `${hh}:${min}:${ss}${tz}`;
  }
  if (spanMs <= 24 * 3_600_000) {
    return `${hh}:${min}${tz}`;
  }
  if (spanMs <= 14 * 86_400_000) {
    return compact ? shortDate() : `${shortDate()} ${hh}:${min}${tz}`;
  }
  return compact ? shortDate() : fullDate();
}

/**
 * Computes percentage-based floating tooltip coordinates that automatically flip left/right at 50% X.
 */
export function computeTooltipPosition(
  svgX: number,
  svgY: number,
  width: number,
  height: number,
): TooltipPosition {
  const safeW = width > 0 ? width : 1;
  const safeH = height > 0 ? height : 1;
  const leftPct = Math.max(0, Math.min(100, (svgX / safeW) * 100));
  const topPct = Math.max(8, Math.min(78, (svgY / safeH) * 100));
  return {
    leftPct,
    topPct,
    flipLeft: svgX > safeW * 0.5,
  };
}

/**
 * Resolves a pointer drag selection across the plot X-axis into an RFC3339 `{ from, to }` window.
 * Returns null if the drag is too narrow or timestamps are unusable.
 */
export function computeBrushTimeRange(
  startX: number,
  endX: number,
  minTs: number,
  maxTs: number,
  padLeft: number,
  plotW: number,
  minDragPx = 8,
): PerfdataTimeWindow | null {
  if (
    !Number.isFinite(startX) ||
    !Number.isFinite(endX) ||
    !Number.isFinite(minTs) ||
    !Number.isFinite(maxTs) ||
    plotW <= 0 ||
    maxTs <= minTs
  ) {
    return null;
  }
  const plotRight = padLeft + plotW;
  const a = Math.max(padLeft, Math.min(plotRight, startX));
  const b = Math.max(padLeft, Math.min(plotRight, endX));
  const x0 = Math.min(a, b);
  const x1 = Math.max(a, b);
  if (x1 - x0 < minDragPx) return null;

  const span = maxTs - minTs;
  const fromMs = Math.round(minTs + ((x0 - padLeft) / plotW) * span);
  const toMs = Math.round(minTs + ((x1 - padLeft) / plotW) * span);
  if (toMs - fromMs < 1000) return null;

  return {
    from: new Date(fromMs).toISOString(),
    to: new Date(toMs).toISOString(),
  };
}

/**
 * Pure keyboard roving index step for timelines and bar charts (`ArrowLeft`, `ArrowRight`, `Home`, `End`, `Escape`).
 * Returns `undefined` when the key is unrelated so callers leave state untouched.
 */
export function nextTimelineIndex(
  current: number | null,
  key: string,
  count: number,
): number | null | undefined {
  if (count <= 0) return null;
  switch (key) {
    case 'ArrowRight':
      return current === null ? 0 : Math.min(count - 1, current + 1);
    case 'ArrowLeft':
      return current === null ? count - 1 : Math.max(0, current - 1);
    case 'Home':
      return 0;
    case 'End':
      return count - 1;
    case 'Escape':
      return null;
    default:
      return undefined;
  }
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
 * Computes pure SVG plot geometry, Y-scale mode (`auto`, `thresholds`, `zero`), threshold bands,
 * off-scale threshold badges, span-adaptive X ticks, summary stats (`min`/`avg`/`p95`/`max`/`last`),
 * and hourly min/max envelope paths for a perfdata time series.
 */
export function computePerfdataPlot(
  points: readonly PerfdataPoint[],
  width = DEFAULT_PERFDATA_WIDTH,
  height = 220,
  pad: ChartPadding = DEFAULT_PERFDATA_PAD,
  yScaleMode: YScaleMode = 'auto',
): PerfdataPlot | null {
  if (points.length === 0) return null;

  const plotW = Math.max(1, width - pad.left - pad.right);
  const plotH = Math.max(1, height - pad.top - pad.bottom);

  let dataMin = Infinity;
  let dataMax = -Infinity;
  const finiteValues: number[] = [];
  let warn: number | undefined;
  let crit: number | undefined;
  let hasBand = false;

  const includeDataBound = (v: number) => {
    if (!Number.isFinite(v)) return;
    if (v < dataMin) dataMin = v;
    if (v > dataMax) dataMax = v;
  };

  for (const p of points) {
    if (Number.isFinite(p.value)) {
      includeDataBound(p.value);
      finiteValues.push(p.value);
    }
    if (p.warn != null && Number.isFinite(p.warn)) {
      warn = p.warn;
    }
    if (p.crit != null && Number.isFinite(p.crit)) {
      crit = p.crit;
    }
    if (p.min != null && Number.isFinite(p.min)) {
      includeDataBound(p.min);
    }
    if (p.max != null && Number.isFinite(p.max)) {
      includeDataBound(p.max);
    }
    if (p.min != null && p.max != null) {
      hasBand = true;
    }
  }

  let boundMin = dataMin;
  let boundMax = dataMax;
  if (yScaleMode === 'thresholds') {
    if (warn !== undefined) {
      if (warn < boundMin) boundMin = warn;
      if (warn > boundMax) boundMax = warn;
    }
    if (crit !== undefined) {
      if (crit < boundMin) boundMin = crit;
      if (crit > boundMax) boundMax = crit;
    }
  } else if (yScaleMode === 'zero') {
    if (0 < boundMin) boundMin = 0;
    if (0 > boundMax) boundMax = 0;
  }

  const hasBounds = Number.isFinite(boundMin) && Number.isFinite(boundMax);
  const rawMin = hasBounds ? boundMin : 0;
  const rawMax = hasBounds ? boundMax : 1;
  const dataSpan = rawMax - rawMin;

  let minVal: number;
  let maxVal: number;
  if (yScaleMode === 'zero') {
    const padY = dataSpan === 0 ? Math.max(Math.abs(rawMax) * 0.1, 1) : dataSpan * 0.12;
    minVal = rawMin >= 0 ? 0 : rawMin - padY;
    maxVal = rawMax <= 0 ? 0 : rawMax + padY;
    if (maxVal === minVal) maxVal = minVal + 1;
  } else if (dataSpan === 0) {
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
  const stats = computeSeriesStats(finiteValues);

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

  const xTicks = allValidTs ? computeTimeTicks(minTs, maxTs, pad.left, plotW, 5) : [];
  const thresholds = computeThresholdGeometry(warn, crit, minVal, maxVal, pad.top, plotH);
  const lastPoint = points[points.length - 1];

  return {
    width,
    height,
    pad,
    plotW,
    plotH,
    yScaleMode,
    minVal,
    maxVal,
    spanY,
    minTs,
    maxTs,
    hasValidTimestamps: allValidTs,
    xCoords,
    yCoords,
    linePath,
    areaPath,
    bandPath,
    yTicks,
    xTicks,
    warn,
    warnY: thresholds.warnY,
    crit,
    critY: thresholds.critY,
    offScaleThresholds: thresholds.offScaleThresholds,
    thresholdBands: thresholds.thresholdBands,
    uom: lastPoint?.uom ?? '',
    min: stats.min,
    avg: stats.avg,
    p95: stats.p95,
    max: stats.max,
    last: stats.last,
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

/**
 * Returns the canonical timeline bar fill color for a Nagios/Shinken host or service state.
 */
export function stateTimelineColor(state: string): string {
  switch (state.toUpperCase()) {
    case 'OK':
    case 'UP':
      return '#10b981';
    case 'WARNING':
      return '#f59e0b';
    case 'CRITICAL':
    case 'DOWN':
      return '#f43f5e';
    case 'UNREACHABLE':
      return '#f97316';
    case 'UNKNOWN':
      return '#8b5cf6';
    default:
      return '#64748b';
  }
}

/**
 * Maps state transition markers onto SVG X coordinates inside `[padLeft, padLeft + plotW]`,
 * omitting entries with unparseable timestamps or timestamps outside `[minTs, maxTs]`.
 */
export function computeChartStateMarkers(
  markers: readonly PerfdataStateMarker[],
  minTs: number,
  maxTs: number,
  padLeft: number,
  plotW: number,
): readonly PositionedStateMarker[] {
  if (
    markers.length === 0 ||
    !Number.isFinite(minTs) ||
    !Number.isFinite(maxTs) ||
    plotW <= 0 ||
    maxTs <= minTs
  ) {
    return [];
  }
  const span = maxTs - minTs;
  const visible: Array<{ readonly marker: PerfdataStateMarker; readonly ts: number; readonly order: number }> = [];
  for (let i = 0; i < markers.length; i += 1) {
    const marker = markers[i];
    if (!marker) continue;
    const ts = Date.parse(marker.at);
    if (!Number.isFinite(ts) || ts < minTs || ts > maxTs) continue;
    visible.push({ marker, ts, order: i });
  }
  visible.sort((a, b) => a.ts - b.ts || a.order - b.order);

  return visible.map(({ marker, ts, order }) => {
    const state = marker.state.trim().toUpperCase() || 'PENDING';
    const x = padLeft + ((ts - minTs) / span) * plotW;
    return {
      id: `${ts}-${state}-${order}`,
      at: marker.at,
      ts,
      x,
      state,
      ...(marker.stateType ? { stateType: marker.stateType } : {}),
      ...(marker.output ? { output: marker.output } : {}),
      color: stateTimelineColor(state),
    };
  });
}

/**
 * Formats a millisecond duration into a compact human-readable label (e.g. "2d 4h", "3h 12m", "45s").
 */
export function formatDurationMs(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return '<1s';
  const totalSec = Math.floor(ms / 1000);
  if (totalSec < 60) return `${Math.max(1, totalSec)}s`;
  const days = Math.floor(totalSec / 86_400);
  const hours = Math.floor((totalSec % 86_400) / 3600);
  const mins = Math.floor((totalSec % 3600) / 60);
  if (days > 0) return t('{days}d {hours}h', { days, hours });
  if (hours > 0) return `${hours}h ${mins}m`;
  return `${mins}m`;
}

/**
 * Formats an SLA error budget remaining (in seconds, positive, zero, or negative) using `formatDurationMs`.
 */
export function formatErrorBudgetSeconds(seconds: number): string {
  if (!Number.isFinite(seconds)) return '—';
  if (seconds === 0) return '0s';
  if (seconds < 0) return `-${formatDurationMs(Math.abs(seconds) * 1000)}`;
  return formatDurationMs(seconds * 1000);
}

/**
 * Builds a filtered Outage History URL (`/history?host=...&service=...&from=...&to=...`).
 */
export function outageHistoryPath(params: {
  readonly host: string;
  readonly service?: string;
  readonly from?: string;
  readonly to?: string;
}): string {
  const qs = new URLSearchParams();
  if (params.host) qs.set('host', params.host);
  if (params.service) qs.set('service', params.service);
  if (params.from) qs.set('from', params.from);
  if (params.to) qs.set('to', params.to);
  const query = qs.toString();
  return query ? `/history?${query}` : '/history';
}

/**
 * Computes normalized percentage-width SVG segments for a host or service state-transition timeline.
 * The last state lasts until `nowMs`.
 */
export function buildStateHistoryTimeline(
  history: readonly Pick<StateHistoryEntry, 'id' | 'occurred_at' | 'state' | 'state_type' | 'output'>[],
  nowMs: number,
): StateHistoryTimeline {
  if (history.length === 0) return { segments: [], startMs: 0, endMs: 0 };
  const sorted = history
    .map((entry) => ({ entry, ts: Date.parse(entry.occurred_at) }))
    .filter((x) => Number.isFinite(x.ts))
    .sort((a, b) => a.ts - b.ts);
  if (sorted.length === 0) return { segments: [], startMs: 0, endMs: 0 };

  const first = sorted[0];
  const last = sorted[sorted.length - 1];
  if (!first || !last) return { segments: [], startMs: 0, endMs: 0 };

  const startMs = first.ts;
  const endMs = Math.max(nowMs, last.ts);
  const totalSpan = Math.max(1, endMs - startMs);

  const segments: TimelineSegment[] = sorted.map((item, idx) => {
    const next = sorted[idx + 1];
    const segStart = item.ts;
    const segEnd = next ? next.ts : endMs;
    const durMs = Math.max(0, segEnd - segStart);
    const xPct = ((segStart - startMs) / totalSpan) * 100;
    const widthPct = Math.max(0.5, ((segEnd - segStart) / totalSpan) * 100);
    const stateLabel = item.entry.state.toUpperCase();
    return {
      id: item.entry.id,
      startMs: segStart,
      endMs: segEnd,
      xPct,
      widthPct: Math.min(100 - xPct, widthPct),
      color: stateTimelineColor(stateLabel),
      stateLabel,
      stateTypeLabel: item.entry.state_type === 1 ? 'HARD' : 'SOFT',
      output: item.entry.output,
      durationMs: durMs,
    };
  });

  return { segments, startMs, endMs };
}

function niceIntegerCeiling(maxVal: number): { readonly yMax: number; readonly step: number } {
  if (!Number.isFinite(maxVal) || maxVal <= 1) return { yMax: 1, step: 1 };
  const rough = maxVal / 4;
  const power = 10 ** Math.floor(Math.log10(rough));
  const mult = [1, 2, 2.5, 5, 10].find((m) => m * power >= rough) ?? 10;
  const step = Math.max(1, Math.ceil(mult * power));
  const yMax = Math.ceil(maxVal / step) * step;
  return { yMax, step };
}

function selectCategoryTicks(
  items: readonly { readonly x: number; readonly label: string }[],
  maxTicks = 6,
): CategoryAxisTick[] {
  if (items.length === 0) return [];
  if (items.length <= maxTicks) {
    return items.map((item, idx) => ({
      x: item.x,
      label: item.label,
      textAnchor:
        items.length === 1
          ? 'middle'
          : idx === 0
            ? 'start'
            : idx === items.length - 1
              ? 'end'
              : 'middle',
    }));
  }
  const ticks: CategoryAxisTick[] = [];
  const lastIdx = items.length - 1;
  const count = Math.max(2, maxTicks);
  for (let i = 0; i < count; i += 1) {
    const idx = Math.round((i / (count - 1)) * lastIdx);
    const item = items[idx];
    if (!item) continue;
    ticks.push({
      x: item.x,
      label: item.label,
      textAnchor: i === 0 ? 'start' : i === count - 1 ? 'end' : 'middle',
    });
  }
  return ticks;
}

function compactBucketLabel(label: string): string {
  // Trim leading "YYYY-" from "YYYY-MM-DD HH:mm" or "YYYY-MM-DD" for crisp X-axis ticks.
  if (/^\d{4}-\d{2}-\d{2}/.test(label)) {
    return label.slice(5);
  }
  return label;
}

/**
 * Computes stacked bar SVG geometry with Y/X axes and gridlines for an alert frequency histogram.
 */
export function computeHistogramChart(
  buckets: readonly HistogramBucket[],
  series: readonly HistogramSeriesSpec[] = HISTOGRAM_SERIES,
  width = 720,
  height = 200,
): HistogramChartLayout {
  const pad: ChartPadding = { top: 14, right: 16, bottom: 28, left: 42 };
  const plotW = Math.max(1, width - pad.left - pad.right);
  const plotH = Math.max(1, height - pad.top - pad.bottom);

  const bounds = finiteMinMax(buckets.map((b) => b.total));
  const maxBucketTotal = Math.max(1, bounds?.max ?? 0);
  const { yMax, step } = niceIntegerCeiling(maxBucketTotal);

  const yTicks: ChartYTick[] = [];
  for (let val = 0; val <= yMax; val += step) {
    const ratio = yMax > 0 ? val / yMax : 0;
    yTicks.push({
      ratio,
      value: val,
      y: valueToY(val, 0, yMax, pad.top, plotH),
      label: String(val),
    });
  }

  const slotWidth = buckets.length > 0 ? plotW / buckets.length : plotW;
  const barWidth = Math.max(3, Math.min(28, slotWidth * 0.72));

  const columns: HistogramColumnLayout[] = buckets.map((b, idx) => {
    const slotX = pad.left + idx * slotWidth;
    const centerX = slotX + slotWidth / 2;
    const barX = centerX - barWidth / 2;
    let yCursor = pad.top + plotH;
    const bars: HistogramBarRect[] = [];
    for (const s of series) {
      const count = b.counts[s.key] ?? 0;
      if (count <= 0) continue;
      const barH = (count / yMax) * plotH;
      yCursor -= barH;
      bars.push({
        key: s.key,
        label: s.label,
        count,
        x: barX,
        y: yCursor,
        width: barWidth,
        height: barH,
        color: s.color,
        title: `${b.label} · ${s.label}: ${count}`,
      });
    }
    return {
      label: b.label,
      timestamp: b.timestamp,
      total: b.total,
      slotX,
      slotWidth,
      centerX,
      topY: yCursor,
      bars,
    };
  });

  const xTicks = selectCategoryTicks(
    columns.map((c) => ({ x: c.centerX, label: compactBucketLabel(c.label) })),
    6,
  );

  return {
    viewBoxWidth: width,
    viewBoxHeight: height,
    pad,
    plotW,
    plotH,
    maxBucketTotal,
    yMax,
    yTicks,
    xTicks,
    columns,
  };
}

function formatSlaAxisPct(value: number, span: number): string {
  if (value >= 100) return '100%';
  if (span <= 2) return `${value.toFixed(2)}%`;
  if (span <= 10) return `${value.toFixed(1)}%`;
  return `${value.toFixed(0)}%`;
}

/**
 * Classifies an SLA percentage against the actual target and warning threshold.
 */
export function classifySlaPct(
  pct: number,
  targetPct: number,
  warningThresholdPct: number,
): SlaBarStatus {
  if (pct < targetPct) return 'breached';
  if (pct < warningThresholdPct) return 'warning';
  return 'met';
}

function slaBarColor(status: SlaBarStatus): string {
  switch (status) {
    case 'breached':
      return '#f43f5e';
    case 'warning':
      return '#f59e0b';
    case 'met':
      return '#10b981';
    default:
      return assertNever(status, 'SlaBarStatus');
  }
}

/**
 * Computes bar SVG geometry, Y/X axes, gridlines, actual-target reference line,
 * and target-relative status colors for the daily SLA availability trend chart.
 */
export function computeSlaTrendChart(
  series: readonly DailySlaTrendPoint[],
  options: SlaTrendChartOptions = {},
): SlaTrendChartLayout {
  const width = options.width ?? 680;
  const height = options.height ?? 168;
  const pad: ChartPadding = { top: 16, right: 56, bottom: 28, left: 48 };
  const plotW = Math.max(1, width - pad.left - pad.right);
  const plotH = Math.max(1, height - pad.top - pad.bottom);

  const rawTarget = options.targetPct;
  const targetPct =
    rawTarget !== undefined && Number.isFinite(rawTarget) && rawTarget > 0 && rawTarget <= 100
      ? rawTarget
      : 99.9;
  const defaultMargin = Math.min(0.5, Math.max(0.05, (100 - targetPct) * 0.5));
  const rawWarn = options.warningThresholdPct;
  const warningThresholdPct =
    rawWarn !== undefined && Number.isFinite(rawWarn)
      ? Math.min(100, Math.max(targetPct, rawWarn))
      : Math.min(100, targetPct + defaultMargin);

  let minObserved = targetPct;
  for (const pt of series) {
    if (!Number.isFinite(pt.pct)) continue;
    const clamped = Math.max(0, Math.min(100, pt.pct));
    if (clamped < minObserved) minObserved = clamped;
  }

  const yMax = 100;
  let yMin: number;
  if (minObserved >= 99) {
    yMin = Math.max(0, Math.floor((minObserved - 0.5) * 2) / 2);
    if (yMin >= 99.5) yMin = 99;
  } else if (minObserved >= 95) {
    yMin = Math.max(0, Math.floor(minObserved - 1));
  } else if (minObserved >= 80) {
    yMin = Math.max(0, Math.floor((minObserved - 5) / 5) * 5);
  } else {
    yMin = 0;
  }
  const spanY = Math.max(0.5, yMax - yMin);

  const yTicks: ChartYTick[] = [0, 0.25, 0.5, 0.75, 1].map((ratio) => {
    const value = yMin + spanY * ratio;
    return {
      ratio,
      value,
      y: valueToY(value, yMin, spanY, pad.top, plotH),
      label: formatSlaAxisPct(value, spanY),
    };
  });

  const targetY = valueToY(targetPct, yMin, spanY, pad.top, plotH);

  const slotWidth = series.length > 0 ? plotW / series.length : plotW;
  const barWidth = Math.max(4, Math.min(28, slotWidth * 0.7));
  const baselineY = pad.top + plotH;

  const bars: SlaTrendBar[] = series.map((pt, idx) => {
    const clamped = Math.max(0, Math.min(100, Number.isFinite(pt.pct) ? pt.pct : 0));
    const slotX = pad.left + idx * slotWidth;
    const centerX = slotX + slotWidth / 2;
    const x = centerX - barWidth / 2;
    const clampedForY = Math.max(yMin, clamped);
    const topY = valueToY(clampedForY, yMin, spanY, pad.top, plotH);
    const barHeight = Math.max(2, baselineY - topY);
    const status = classifySlaPct(clamped, targetPct, warningThresholdPct);
    return {
      day: pt.day,
      pct: clamped,
      unplanned: pt.unplanned,
      status,
      x,
      y: baselineY - barHeight,
      width: barWidth,
      height: barHeight,
      centerX,
      fill: slaBarColor(status),
    };
  });

  const xTicks = selectCategoryTicks(
    bars.map((b) => ({ x: b.centerX, label: compactBucketLabel(b.day) })),
    6,
  );

  return {
    viewBoxWidth: width,
    viewBoxHeight: height,
    pad,
    plotW,
    plotH,
    yMin,
    yMax,
    targetPct,
    warningThresholdPct,
    targetY,
    yTicks,
    xTicks,
    bars,
  };
}
