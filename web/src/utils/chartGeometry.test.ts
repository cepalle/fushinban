// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { PerfdataPoint } from '../api/types';
import {
  DEFAULT_PERFDATA_PAD,
  DEFAULT_PERFDATA_WIDTH,
  aggregateDailySlaTrend,
  buildStateHistoryTimeline,
  computeHistogramChart,
  computePerfdataPlot,
  computeSlaTrendChart,
  findNearestPointIndex,
  finiteMinMax,
  formatAxisTick,
  formatDurationMs,
  stateTimelineColor,
} from './chartGeometry';

describe('finiteMinMax', () => {
  it('returns null for empty or non-finite inputs', () => {
    expect(finiteMinMax([])).toBeNull();
    expect(finiteMinMax([Number.NaN, Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY])).toBeNull();
  });

  it('ignores non-finite values and handles large arrays without stack overflow', () => {
    const large = Array.from({ length: 150_000 }, (_, i) => i - 50_000);
    large[10] = Number.NaN;
    large[20] = Number.POSITIVE_INFINITY;
    expect(finiteMinMax(large)).toEqual({ min: -50_000, max: 99_999 });
  });
});

describe('formatAxisTick & findNearestPointIndex', () => {
  it('formats ticks by magnitude', () => {
    expect(formatAxisTick(150.4)).toBe('150');
    expect(formatAxisTick(-100)).toBe('-100');
    expect(formatAxisTick(42.34)).toBe('42.3');
    expect(formatAxisTick(3.1415)).toBe('3.14');
    expect(formatAxisTick(Number.NaN)).toBe('0');
  });

  it('finds the nearest point index or null when empty/non-finite', () => {
    expect(findNearestPointIndex([], 50)).toBeNull();
    expect(findNearestPointIndex([10, 50, 90], Number.NaN)).toBeNull();
    expect(findNearestPointIndex([10, 50, 90], 12)).toBe(0);
    expect(findNearestPointIndex([10, 50, 90], 48)).toBe(1);
    expect(findNearestPointIndex([10, 50, 90], 85)).toBe(2);
  });
});

describe('computePerfdataPlot', () => {
  it('returns null for empty series', () => {
    expect(computePerfdataPlot([])).toBeNull();
  });

  it('centers a single sample and computes non-zero vertical span for flat data', () => {
    const plot = computePerfdataPlot([
      {
        time: '2026-12-28T00:00:00Z',
        host_name: 'web-01',
        metric: 'cpu',
        value: 50,
        uom: '%',
      },
    ]);
    expect(plot).not.toBeNull();
    if (!plot) return;

    const expectedCenterX =
      DEFAULT_PERFDATA_PAD.left +
      (DEFAULT_PERFDATA_WIDTH - DEFAULT_PERFDATA_PAD.left - DEFAULT_PERFDATA_PAD.right) / 2;
    expect(plot.xCoords).toEqual([expectedCenterX]);
    expect(plot.minVal).toBeLessThan(50);
    expect(plot.maxVal).toBeGreaterThan(50);
    expect(plot.last).toBe(50);
    expect(plot.avg).toBe(50);
    expect(plot.max).toBe(50);
    expect(plot.uom).toBe('%');
    expect(plot.hasBand).toBe(false);
    expect(plot.bandPath).toBe('');
    expect(plot.yTicks).toHaveLength(5);
  });

  it('preserves high-baseline detail, builds rollup min/max band, and places warn/crit thresholds', () => {
    const points: PerfdataPoint[] = [
      {
        time: '2026-12-28T00:00:00Z',
        host_name: 'web-01',
        metric: 'mem_pct',
        value: 94,
        min: 92,
        max: 96,
        warn: 95,
        crit: 99,
        uom: '%',
      },
      {
        time: '2026-12-28T01:00:00Z',
        host_name: 'web-01',
        metric: 'mem_pct',
        value: 96,
        min: 93,
        max: 98,
        warn: 95,
        crit: 99,
        uom: '%',
      },
      {
        time: '2026-12-28T03:00:00Z',
        host_name: 'web-01',
        metric: 'mem_pct',
        value: 98,
        min: 95,
        max: 99,
        warn: 95,
        crit: 99,
        uom: '%',
      },
    ];

    const plot = computePerfdataPlot(points, 760, 220);
    expect(plot).not.toBeNull();
    if (!plot) return;

    // High-baseline detail preserved (>90 rather than clamped to 0)
    expect(plot.minVal).toBeGreaterThan(90);
    expect(plot.hasBand).toBe(true);
    expect(plot.bandPath).toMatch(/^M.* Z$/);
    expect(plot.warn).toBe(95);
    expect(plot.crit).toBe(99);
    expect(plot.warnY).not.toBeNull();
    expect(plot.critY).not.toBeNull();
    // Higher value sits higher on SVG (smaller Y)
    expect(plot.critY ?? 0).toBeLessThan(plot.warnY ?? 0);

    // Non-uniform timestamps (00:00, 01:00, 03:00) place point 1 at 1/3 width
    const [x0, x1, x2] = plot.xCoords;
    expect(x0).toBeDefined();
    expect(x1).toBeDefined();
    expect(x2).toBeDefined();
    if (x0 !== undefined && x1 !== undefined && x2 !== undefined) {
      expect((x1 - x0) / (x2 - x0)).toBeCloseTo(1 / 3, 4);
    }
  });

  it('falls back to uniform index spacing when timestamps are invalid', () => {
    const plot = computePerfdataPlot([
      { time: 'not-a-date', host_name: 'web-01', metric: 'm', value: 1 },
      { time: 'also-invalid', host_name: 'web-01', metric: 'm', value: 2 },
      { time: 'still-invalid', host_name: 'web-01', metric: 'm', value: 3 },
    ]);
    expect(plot).not.toBeNull();
    if (!plot) return;
    const [x0, x1, x2] = plot.xCoords;
    expect(x0).toBeCloseTo(DEFAULT_PERFDATA_PAD.left, 4);
    expect(x1).toBeCloseTo(DEFAULT_PERFDATA_PAD.left + plot.plotW / 2, 4);
    expect(x2).toBeCloseTo(DEFAULT_PERFDATA_PAD.left + plot.plotW, 4);
  });
});

describe('aggregateDailySlaTrend', () => {
  it('groups multi-object rollups by YYYY-MM-DD, sorts chronologically, and handles zero-total days', () => {
    const series = aggregateDailySlaTrend([
      {
        day: '2027-03-03T00:00:00Z',
        total_seconds: 1000,
        available_seconds: 990,
        unplanned_downtime_seconds: 10,
      },
      {
        day: '2027-03-01T12:00:00Z',
        total_seconds: 1000,
        available_seconds: 1000,
        unplanned_downtime_seconds: 0,
      },
      {
        day: '2027-03-01T00:00:00Z',
        total_seconds: 1000,
        available_seconds: 900,
        unplanned_downtime_seconds: 100,
      },
      {
        day: '2027-03-02T00:00:00Z',
        total_seconds: 0,
        available_seconds: 0,
        unplanned_downtime_seconds: 0,
      },
    ]);

    expect(series).toEqual([
      { day: '2027-03-01', pct: 95, unplanned: 100 },
      { day: '2027-03-02', pct: 100, unplanned: 0 },
      { day: '2027-03-03', pct: 99, unplanned: 10 },
    ]);
  });

  it('returns empty array for empty input', () => {
    expect(aggregateDailySlaTrend([])).toEqual([]);
  });
});

describe('buildStateHistoryTimeline & helpers', () => {
  it('formats durations and maps states to canonical colors', () => {
    expect(formatDurationMs(0)).toBe('<1s');
    expect(formatDurationMs(12_000)).toBe('12s');
    expect(formatDurationMs(5 * 60_000)).toBe('5m');
    expect(formatDurationMs(2 * 3600_000 + 15 * 60_000)).toBe('2h 15m');
    expect(formatDurationMs(3 * 86_400_000 + 4 * 3600_000)).toBe('3d 4h');
    expect(stateTimelineColor('ok')).toBe('#10b981');
    expect(stateTimelineColor('WARNING')).toBe('#f59e0b');
    expect(stateTimelineColor('CRITICAL')).toBe('#f43f5e');
    expect(stateTimelineColor('UNREACHABLE')).toBe('#f97316');
    expect(stateTimelineColor('UNKNOWN')).toBe('#8b5cf6');
    expect(stateTimelineColor('PENDING')).toBe('#64748b');
  });

  it('sorts entries chronologically, skips invalid dates, and produces bounded percentage segments', () => {
    const nowMs = Date.parse('2026-12-30T13:10:00Z');
    expect(buildStateHistoryTimeline([], nowMs)).toEqual({ segments: [], startMs: 0, endMs: 0 });
    const tl = buildStateHistoryTimeline([
      {
        id: 2,
        occurred_at: '2026-12-30T10:10:00Z',
        state: 'CRITICAL',
        state_type: 1,
        output: 'Down',
      },
      {
        id: 1,
        occurred_at: '2026-12-30T10:00:00Z',
        state: 'OK',
        state_type: 0,
        output: 'Up',
      },
      {
        id: 3,
        occurred_at: 'invalid-ts',
        state: 'WARNING',
        state_type: 1,
        output: 'Skipped',
      },
    ], nowMs);
    expect(tl.segments).toHaveLength(2);
    expect(tl.segments[0]?.id).toBe(1);
    expect(tl.segments[0]?.stateTypeLabel).toBe('SOFT');
    expect(tl.segments[0]?.xPct).toBe(0);
    expect(tl.segments[1]?.id).toBe(2);
    expect(tl.segments[1]?.stateTypeLabel).toBe('HARD');
    // The current state goes on until now, and its duration says so.
    expect(tl.endMs).toBe(nowMs);
    expect(tl.segments[1]?.durationMs).toBe(3 * 3_600_000);
    expect(tl.segments[0]?.durationMs).toBe(600_000);
  });

  it('draws an event dated after now, from a server whose clock is ahead', () => {
    const occurred_at = '2026-12-30T10:00:05Z';
    const tl = buildStateHistoryTimeline(
      [{ id: 1, occurred_at, state: 'DOWN', state_type: 1, output: '' }],
      Date.parse('2026-12-30T10:00:00Z'),
    );
    expect(tl.endMs).toBe(Date.parse(occurred_at));
    expect(tl.segments[0]?.xPct).toBe(0);
    expect(tl.segments[0]?.widthPct).toBeGreaterThan(0);
  });
});

describe('computeHistogramChart & computeSlaTrendChart', () => {
  it('computes stacked histogram bar geometry without zero-height rects', () => {
    const chart = computeHistogramChart([
      {
        timestamp: '2026-12-30T10:00:00Z',
        label: '10:00',
        total: 4,
        counts: { CRITICAL: 3, WARNING: 1, OK: 0 },
      },
    ]);
    expect(chart.maxBucketTotal).toBe(4);
    expect(chart.viewBoxWidth).toBe(100);
    expect(chart.columns).toHaveLength(1);
    const bars = chart.columns[0]?.bars ?? [];
    expect(bars.map((b) => b.key)).toEqual(['CRITICAL', 'WARNING']);
    expect(bars[0]?.height).toBeCloseTo((3 / 4) * 116, 4);
    expect(bars[1]?.height).toBeCloseTo((1 / 4) * 116, 4);
  });

  it('computes SLA trend bar heights and severity colors clamped to [0, 100]', () => {
    const trend = computeSlaTrendChart([
      { day: '2027-03-01', pct: 98.5, unplanned: 500 },
      { day: '2027-03-02', pct: 99.5, unplanned: 100 },
      { day: '2027-03-03', pct: 100, unplanned: 0 },
    ]);
    expect(trend.viewBoxWidth).toBe(120);
    expect(trend.bars.map((b) => b.fill)).toEqual(['#f43f5e', '#f59e0b', '#10b981']);
    expect(trend.bars[2]?.height).toBe(78);
  });
});
