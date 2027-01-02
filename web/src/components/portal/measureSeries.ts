// SPDX-License-Identifier: AGPL-3.0-or-later

import { z } from 'zod';
import type { PerfdataBatchSeries, PerfdataBatchTarget } from '../../api/enterprise';
import {
  computeSeriesStats,
  computeThresholdGeometry,
  computeTimeTicks,
  finiteMinMax,
  type ChartXTick,
  type OffScaleThreshold,
  type SeriesStats,
  type ThresholdBand,
} from '../../utils/chartGeometry';

/** How many objects one request may ask the measures of. */
export const MAX_TARGETS = 16;

/**
 * The colours of the curves of a chart, always in this order, chosen to be told apart with any
 * sight on a light and on a dark page. Red is left out, as it means critical everywhere else. The
 * curves after the last one share a neutral grey: a pointer or the legend tells them apart.
 */
export const SERIES_INKS = [
  'text-[#257de0] dark:text-[#338ced]',
  'text-[#f47230] dark:text-[#e76624]',
  'text-[#00b894] dark:text-[#00a888]',
  'text-[#f2a600] dark:text-[#d28e05]',
  'text-[#ee7fac] dark:text-[#e24d8b]',
  'text-[#008a17] dark:text-[#0aac23]',
  'text-[#6a4ce2] dark:text-[#9887ef]',
] as const;
const OTHER_INK = 'text-slate-400 dark:text-slate-500';

export function seriesInk(index: number): string {
  return SERIES_INKS[index] ?? OTHER_INK;
}

const TargetSchema = z.looseObject({
  host: z.string(),
  service: z.string().optional().catch(undefined),
  metric: z.string().optional().catch(undefined),
  label: z.string().optional().catch(undefined),
});

/**
 * Names a target on one line: "host/service/metric", or less. A service that holds a slash, such as
 * "Disk /var", is followed by one even without a metric: its end would be taken for the metric.
 */
export function formatTarget({ host, service, metric }: PerfdataBatchTarget): string {
  if (metric) return `${host}/${service ?? ''}/${metric}`;
  if (!service) return host;
  return service.includes('/') ? `${host}/${service}/` : `${host}/${service}`;
}

/** Reads a line back: the host ends at the first slash, the metric starts after the last one. */
function parseTargetLine(line: string): PerfdataBatchTarget | null {
  const first = line.indexOf('/');
  const last = line.lastIndexOf('/');
  const host = (first < 0 ? line : line.slice(0, first)).trim();
  if (host === '') return null;
  const service = first < 0 ? '' : line.slice(first + 1, last > first ? last : undefined).trim();
  const metric = last > first ? line.slice(last + 1).trim() : '';
  return { host, service: service || undefined, metric: metric || undefined };
}

/** Reads what the measures of an element come from: lines of text, or a list. */
export function parseBatchTargets(raw: unknown): PerfdataBatchTarget[] {
  if (typeof raw === 'string') {
    return raw
      .split(/\r?\n|,/)
      .map((line) => line.trim())
      .filter(Boolean)
      .flatMap((line) => parseTargetLine(line) ?? []);
  }
  if (!Array.isArray(raw)) return [];
  return raw.flatMap((item: unknown) => {
    if (typeof item === 'string') return parseBatchTargets(item);
    const parsed = TargetSchema.safeParse(item);
    const host = parsed.data?.host.trim();
    if (!parsed.success || !host) return [];
    return {
      host,
      service: parsed.data.service?.trim() || undefined,
      metric: parsed.data.metric?.trim() || undefined,
      label: parsed.data.label?.trim() || undefined,
    };
  });
}

export function formatBatchTargetsInput(raw: unknown): string {
  return typeof raw === 'string' ? raw : parseBatchTargets(raw).map(formatTarget).join('\n');
}

export interface SeriesPoint {
  readonly time: number;
  readonly value: number;
}

export interface MeasureSeries {
  readonly key: string;
  readonly label: string;
  readonly host: string;
  readonly service?: string;
  readonly metric: string;
  readonly unit: string;
  readonly ink: string;
  /** From the oldest to the latest, without what cannot be drawn. */
  readonly points: readonly SeriesPoint[];
  readonly warn?: number;
  readonly crit?: number;
}

/** What came back for each target. The colour goes with the target, whatever the others hold. */
export function readSeries(batch: readonly PerfdataBatchSeries[]): readonly MeasureSeries[] {
  return batch.map((series, i) => {
    const points = series.points
      .map(({ time, value }) => ({ time: Date.parse(time), value }))
      .filter(({ time, value }) => Number.isFinite(time) && Number.isFinite(value));
    const last = series.points.at(-1);
    return {
      key: `${i}:${series.host}/${series.service ?? ''}/${series.metric}`,
      label: series.label,
      host: series.host,
      ...(series.service ? { service: series.service } : {}),
      metric: series.metric,
      unit: last?.uom ?? '',
      ink: seriesInk(i),
      points,
      ...(last?.warn != null ? { warn: last.warn } : {}),
      ...(last?.crit != null ? { crit: last.crit } : {}),
    };
  });
}

/** Curves of one unit go on one chart: two scales on the same one would compare nothing. */
export function byUnit(series: readonly MeasureSeries[]): readonly (readonly MeasureSeries[])[] {
  const groups = new Map<string, MeasureSeries[]>();
  for (const one of series) {
    if (one.points.length === 0) continue;
    const group = groups.get(one.unit);
    if (group) group.push(one);
    else groups.set(one.unit, [one]);
  }
  return [...groups.values()];
}

export type MeasureLevel = 'ok' | 'warning' | 'critical';

/**
 * Where a value stands against its thresholds. When the critical one is the lower of the two, as
 * for free space, it is going down that is bad.
 */
export function measureLevel(value: number, warn?: number, crit?: number): MeasureLevel {
  const lowIsBad = warn !== undefined && crit !== undefined && crit < warn;
  const beyond = (limit?: number) => limit !== undefined && (lowIsBad ? value <= limit : value >= limit);
  if (beyond(crit)) return 'critical';
  return beyond(warn) ? 'warning' : 'ok';
}

/** Summary statistics (`min`, `avg`, `p95`, `max`, `last`) for one measure series. */
export function computeMeasureStats(points: readonly SeriesPoint[]): SeriesStats {
  function* values(): Generator<number> {
    for (const p of points) yield p.value;
  }
  return computeSeriesStats(values());
}

/** Round values that cover a range, three to six of them. */
export function niceTicks(min: number, max: number): readonly number[] {
  const span = max - min;
  if (!(span > 0)) return [min];
  const rough = span / 4;
  const power = 10 ** Math.floor(Math.log10(rough));
  const step = ([1, 2, 2.5, 5, 10].find((m) => m * power >= rough) ?? 10) * power;
  const ticks: number[] = [];
  const first = Math.floor(min / step);
  for (let i = first; ; i += 1) {
    // Multiplied, not added up: 0.1 three times is not 0.3.
    ticks.push(Number((i * step).toPrecision(12)));
    if (i * step >= max) return ticks;
  }
}

export interface ChartFrame {
  readonly width: number;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
  readonly bottom: number;
}

export interface SeriesChartOptions {
  /** Include single-series warn/crit thresholds when computing Y bounds (default: false = data-fit). */
  readonly includeThresholds?: boolean;
}

export interface SeriesChart {
  readonly ticks: readonly { readonly value: number; readonly y: number }[];
  readonly xTicks: readonly ChartXTick[];
  readonly lines: readonly { readonly series: MeasureSeries; readonly path: string }[];
  readonly low: number;
  readonly high: number;
  readonly from: number;
  readonly to: number;
  readonly warn: number | undefined;
  readonly warnY: number | null;
  readonly crit: number | undefined;
  readonly critY: number | null;
  readonly offScaleThresholds: readonly OffScaleThreshold[];
  readonly thresholdBands: readonly ThresholdBand[];
  readonly x: (time: number) => number;
  readonly y: (value: number) => number;
  readonly timeAt: (x: number) => number;
}

/** Places curves in a frame, or nothing without a point to draw. */
export function computeSeriesChart(
  series: readonly MeasureSeries[],
  frame: ChartFrame,
  options: SeriesChartOptions = {},
): SeriesChart | null {
  let minTime = Infinity;
  let maxTime = -Infinity;
  let minVal = Infinity;
  let maxVal = -Infinity;
  let found = false;

  for (const one of series) {
    for (const p of one.points) {
      if (!Number.isFinite(p.time) || !Number.isFinite(p.value)) continue;
      if (p.time < minTime) minTime = p.time;
      if (p.time > maxTime) maxTime = p.time;
      if (p.value < minVal) minVal = p.value;
      if (p.value > maxVal) maxVal = p.value;
      found = true;
    }
  }
  if (!found) return null;

  const single = series.length === 1 ? series[0] : undefined;
  const warn = single?.warn !== undefined && Number.isFinite(single.warn) ? single.warn : undefined;
  const crit = single?.crit !== undefined && Number.isFinite(single.crit) ? single.crit : undefined;

  if (options.includeThresholds && single) {
    if (warn !== undefined) {
      if (warn < minVal) minVal = warn;
      if (warn > maxVal) maxVal = warn;
    }
    if (crit !== undefined) {
      if (crit < minVal) minVal = crit;
      if (crit > maxVal) maxVal = crit;
    }
  }

  // A curve that stays near zero is seen from zero; one far from it keeps its relief.
  const floor = minVal >= 0 && minVal <= (maxVal - minVal) * 0.5 ? 0 : minVal;
  const pad = maxVal === floor ? Math.max(Math.abs(maxVal) * 0.1, 1) : 0;
  const scale = niceTicks(floor - (floor === 0 ? 0 : pad), maxVal + pad);
  const low = scale[0] ?? 0;
  const high = scale.at(-1) ?? 1;

  const plotWidth = Math.max(1, frame.width - frame.left - frame.right);
  const plotHeight = Math.max(1, frame.height - frame.top - frame.bottom);
  const duration = Math.max(1, maxTime - minTime);
  const x = (time: number) =>
    maxTime === minTime
      ? frame.left + plotWidth / 2
      : frame.left + ((time - minTime) / duration) * plotWidth;
  const y = (value: number) =>
    frame.top + plotHeight - ((value - low) / (high - low || 1)) * plotHeight;

  const thresholds = single
    ? computeThresholdGeometry(warn, crit, low, high, frame.top, plotHeight)
    : { warnY: null, critY: null, offScaleThresholds: [], thresholdBands: [] };

  const xTickTarget = frame.width <= 380 ? 2 : frame.width <= 520 ? 4 : 5;
  const xTicks = computeTimeTicks(minTime, maxTime, frame.left, plotWidth, xTickTarget);

  return {
    ticks: scale.map((value) => ({ value, y: y(value) })),
    xTicks,
    lines: series.map((one) => ({
      series: one,
      path: one.points
        .map((p, i) => `${i === 0 ? 'M' : 'L'}${x(p.time).toFixed(1)},${y(p.value).toFixed(1)}`)
        .join(' '),
    })),
    low,
    high,
    from: minTime,
    to: maxTime,
    warn,
    warnY: thresholds.warnY,
    crit,
    critY: thresholds.critY,
    offScaleThresholds: thresholds.offScaleThresholds,
    thresholdBands: thresholds.thresholdBands,
    x,
    y,
    timeAt: (at) => minTime + ((at - frame.left) / plotWidth) * duration,
  };
}

/** The point of a curve nearest to a time. */
export function pointAt(points: readonly SeriesPoint[], time: number): SeriesPoint | undefined {
  let low = 0;
  let high = points.length - 1;
  while (low < high) {
    const middle = (low + high) >> 1;
    if ((points[middle]?.time ?? 0) < time) low = middle + 1;
    else high = middle;
  }
  const after = points[low];
  const before = points[low - 1];
  return before && after && time - before.time < after.time - time ? before : after;
}

/** A curve without axes, for a narrow place. */
export function sparklinePath(points: readonly SeriesPoint[], width: number, height: number): string {
  const times = finiteMinMax(points.map((p) => p.time));
  const values = finiteMinMax(points.map((p) => p.value));
  if (!times || !values || points.length < 2) return '';
  const duration = Math.max(1, times.max - times.min);
  const span = values.max - values.min;
  return points
    .map((p, i) => {
      const x = 1 + ((p.time - times.min) / duration) * (width - 2);
      const y = span === 0 ? height / 2 : height - 2 - ((p.value - values.min) / span) * (height - 4);
      return `${i === 0 ? 'M' : 'L'}${x.toFixed(1)},${y.toFixed(1)}`;
    })
    .join(' ');
}
