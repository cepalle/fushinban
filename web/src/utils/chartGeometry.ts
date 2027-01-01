// SPDX-License-Identifier: AGPL-3.0-or-later

import type { SLADailyRollupPoint } from '../api/enterprise';
import type { HistogramBucket, PerfdataPoint, StateHistoryEntry } from '../api/types';
import { type Phrase, phrase, t } from '../i18n/i18n';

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
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
  readonly color: string;
  readonly title: string;
}

export interface HistogramColumnLayout {
  readonly label: string;
  readonly bars: readonly HistogramBarRect[];
}

export interface HistogramChartLayout {
  readonly viewBoxWidth: number;
  readonly viewBoxHeight: number;
  readonly maxBucketTotal: number;
  readonly columns: readonly HistogramColumnLayout[];
}

export interface SlaTrendBar {
  readonly day: string;
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
  readonly fill: string;
  readonly title: Phrase;
}

export interface SlaTrendChartLayout {
  readonly viewBoxWidth: number;
  readonly viewBoxHeight: number;
  readonly bars: readonly SlaTrendBar[];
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

/**
 * Computes stacked bar SVG geometry for an alert frequency histogram.
 */
export function computeHistogramChart(
  buckets: readonly HistogramBucket[],
  series: readonly HistogramSeriesSpec[] = HISTOGRAM_SERIES,
): HistogramChartLayout {
  const bounds = finiteMinMax(buckets.map((b) => b.total));
  const maxBucketTotal = Math.max(1, bounds?.max ?? 0);
  const viewBoxWidth = Math.max(100, buckets.length * 14);
  const viewBoxHeight = 140;

  const columns: HistogramColumnLayout[] = buckets.map((b, idx) => {
    const x = idx * 14 + 2;
    let yCursor = 128;
    const bars: HistogramBarRect[] = [];
    for (const s of series) {
      const count = b.counts[s.key] ?? 0;
      if (count <= 0) continue;
      const height = (count / maxBucketTotal) * 116;
      yCursor -= height;
      bars.push({
        key: s.key,
        x,
        y: yCursor,
        width: 10,
        height,
        color: s.color,
        title: `${b.label} · ${s.label}: ${count}`,
      });
    }
    return { label: b.label, bars };
  });

  return { viewBoxWidth, viewBoxHeight, maxBucketTotal, columns };
}

/**
 * Computes bar SVG geometry for the daily SLA availability trend chart.
 */
export function computeSlaTrendChart(
  series: readonly DailySlaTrendPoint[],
): SlaTrendChartLayout {
  const viewBoxWidth = Math.max(120, series.length * 24);
  const viewBoxHeight = 96;
  const bars: SlaTrendBar[] = series.map((pt, idx) => {
    const x = idx * 24 + 4;
    const clamped = Math.max(0, Math.min(100, pt.pct));
    const height = Math.max(2, (clamped / 100) * 78);
    const fill = clamped < 99 ? '#f43f5e' : clamped < 99.8 ? '#f59e0b' : '#10b981';
    return {
      day: pt.day,
      x,
      y: 86 - height,
      width: 16,
      height,
      fill,
      title: phrase('{day}: {pct}% (unplanned downtime: {unplanned}s)', { day: pt.day, pct: pt.pct.toFixed(2), unplanned: Math.round(pt.unplanned) }),
    };
  });
  return { viewBoxWidth, viewBoxHeight, bars };
}
