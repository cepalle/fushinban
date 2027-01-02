// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { PerfdataPoint } from '../api/types';
import {
  DEFAULT_PERFDATA_PAD,
  DEFAULT_PERFDATA_WIDTH,
  aggregateDailySlaTrend,
  buildStateHistoryTimeline,
  classifySlaPct,
  computeBrushTimeRange,
  computeHistogramChart,
  computePercentile,
  computePerfdataPlot,
  computeSeriesStats,
  computeSlaTrendChart,
  computeTimeTicks,
  computeTooltipPosition,
  findNearestPointIndex,
  finiteMinMax,
  formatAdaptiveAxisTime,
  formatAxisTick,
  formatDurationMs,
  formatErrorBudgetSeconds,
  isYScaleMode,
  nextTimelineIndex,
  outageHistoryPath,
  stateTimelineColor,
} from './chartGeometry';

describe('finiteMinMax & stats', () => {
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

  it('computes pure linear-interpolated percentiles and series stats without mutating inputs', () => {
    const input = [40, 10, Number.NaN, 30, 20, 50];
    const stats = computeSeriesStats(input);
    expect(input[0]).toBe(40); // original order untouched
    expect(stats).toEqual({
      min: 10,
      avg: 30,
      p95: 48,
      max: 50,
      last: 50,
      count: 5,
    });
    expect(computePercentile([], 0.95)).toBe(0);
    expect(computePercentile([42], 0.95)).toBe(42);
    expect(computePercentile([24.5, 31.2], 0.95)).toBeCloseTo(30.865, 3);
    expect(computeSeriesStats([Number.NaN]).count).toBe(0);
  });

  it('validates YScaleMode guard', () => {
    expect(isYScaleMode('auto')).toBe(true);
    expect(isYScaleMode('thresholds')).toBe(true);
    expect(isYScaleMode('zero')).toBe(true);
    expect(isYScaleMode('log')).toBe(false);
    expect(isYScaleMode(null)).toBe(false);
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
    expect(plot.min).toBe(50);
    expect(plot.last).toBe(50);
    expect(plot.avg).toBe(50);
    expect(plot.p95).toBe(50);
    expect(plot.max).toBe(50);
    expect(plot.uom).toBe('%');
    expect(plot.hasBand).toBe(false);
    expect(plot.bandPath).toBe('');
    expect(plot.yTicks).toHaveLength(5);
    expect(plot.xTicks).toHaveLength(1);
  });

  it('defaults to auto data-fit Y-scale with off-scale threshold badges so far-away thresholds never crush baselines', () => {
    const points: PerfdataPoint[] = [
      { time: '2026-12-28T10:00:00Z', host_name: 'web-01', metric: 'rta', value: 12, warn: 1000, crit: 5000, uom: 'ms' },
      { time: '2026-12-28T10:30:00Z', host_name: 'web-01', metric: 'rta', value: 18, warn: 1000, crit: 5000, uom: 'ms' },
      { time: '2026-12-28T11:00:00Z', host_name: 'web-01', metric: 'rta', value: 15, warn: 1000, crit: 5000, uom: 'ms' },
    ];

    const autoPlot = computePerfdataPlot(points);
    expect(autoPlot).not.toBeNull();
    if (!autoPlot) return;
    expect(autoPlot.yScaleMode).toBe('auto');
    expect(autoPlot.maxVal).toBeLessThan(25);
    expect(autoPlot.warnY).toBeNull();
    expect(autoPlot.critY).toBeNull();
    expect(autoPlot.thresholdBands).toEqual([]);
    expect(autoPlot.offScaleThresholds).toEqual([
      { kind: 'warn', value: 1000, direction: 'above' },
      { kind: 'crit', value: 5000, direction: 'above' },
    ]);
    expect(autoPlot.xTicks.length).toBeGreaterThanOrEqual(4);
    expect(autoPlot.xTicks.length).toBeLessThanOrEqual(6);

    const threshPlot = computePerfdataPlot(points, 760, 220, DEFAULT_PERFDATA_PAD, 'thresholds');
    expect(threshPlot).not.toBeNull();
    if (!threshPlot) return;
    expect(threshPlot.maxVal).toBeGreaterThanOrEqual(5000);
    expect(threshPlot.warnY).not.toBeNull();
    expect(threshPlot.critY).not.toBeNull();
    expect(threshPlot.offScaleThresholds).toEqual([]);
    expect(threshPlot.thresholdBands.map((b) => b.kind)).toEqual(['warn', 'crit']);

    const zeroPlot = computePerfdataPlot(
      [
        { time: '2026-12-28T10:00:00Z', host_name: 'web-01', metric: 'mem', value: 82, uom: '%' },
        { time: '2026-12-28T11:00:00Z', host_name: 'web-01', metric: 'mem', value: 88, uom: '%' },
      ],
      760,
      220,
      DEFAULT_PERFDATA_PAD,
      'zero',
    );
    expect(zeroPlot?.minVal).toBe(0);
    expect(zeroPlot?.maxVal).toBeGreaterThan(88);
  });

  it('handles inverted (low-is-bad) thresholds and below-range off-scale badges', () => {
    const points: PerfdataPoint[] = [
      { time: '2026-12-28T10:00:00Z', host_name: 'db-01', metric: 'free_pct', value: 78, warn: 20, crit: 10, uom: '%' },
      { time: '2026-12-28T11:00:00Z', host_name: 'db-01', metric: 'free_pct', value: 82, warn: 20, crit: 10, uom: '%' },
    ];
    const autoPlot = computePerfdataPlot(points);
    expect(autoPlot?.offScaleThresholds).toEqual([
      { kind: 'warn', value: 20, direction: 'below' },
      { kind: 'crit', value: 10, direction: 'below' },
    ]);

    const threshPlot = computePerfdataPlot(points, 760, 220, DEFAULT_PERFDATA_PAD, 'thresholds');
    expect(threshPlot?.warnY).not.toBeNull();
    expect(threshPlot?.critY).not.toBeNull();
    // For low-is-bad thresholds, critical (10) sits BELOW warning (20) on screen (larger SVG Y)
    expect(threshPlot?.critY ?? 0).toBeGreaterThan(threshPlot?.warnY ?? 0);
    expect(threshPlot?.thresholdBands.map((b) => b.kind)).toEqual(['warn', 'crit']);
  });

  it('preserves high-baseline detail, builds rollup min/max band, and places in-range warn/crit thresholds', () => {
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
    expect(plot.hasValidTimestamps).toBe(false);
    expect(plot.xTicks).toEqual([]);
    const [x0, x1, x2] = plot.xCoords;
    expect(x0).toBeCloseTo(DEFAULT_PERFDATA_PAD.left, 4);
    expect(x1).toBeCloseTo(DEFAULT_PERFDATA_PAD.left + plot.plotW / 2, 4);
    expect(x2).toBeCloseTo(DEFAULT_PERFDATA_PAD.left + plot.plotW, 4);
  });
});

describe('time ticks, tooltip placement, brush zoom & keyboard roving', () => {
  it('computes 4-6 span-adaptive time ticks and compact 2-tick mode', () => {
    const start = Date.UTC(2027, 0, 1, 10, 0, 0);
    const end = Date.UTC(2027, 0, 1, 11, 0, 0);
    const ticks = computeTimeTicks(start, end, 50, 600, 5);
    expect(ticks.length).toBeGreaterThanOrEqual(4);
    expect(ticks.length).toBeLessThanOrEqual(6);

    const compact = computeTimeTicks(start, end, 50, 260, 2);
    expect(compact).toHaveLength(2);
    expect(compact[0]?.textAnchor).toBe('start');
    expect(compact[1]?.textAnchor).toBe('end');

    expect(formatAdaptiveAxisTime(start, 5 * 60_000, 'strict-iso8601')).toBe('10:00:00Z');
    expect(formatAdaptiveAxisTime(start, 5 * 60_000, 'strict-iso8601', true)).toBe('10:00Z');
    expect(formatAdaptiveAxisTime(start, 6 * 3_600_000, 'strict-iso8601')).toBe('10:00Z');
    expect(formatAdaptiveAxisTime(start, 3 * 86_400_000, 'strict-iso8601')).toBe('01-01 10:00Z');
    expect(formatAdaptiveAxisTime(start, 3 * 86_400_000, 'strict-iso8601', true)).toBe('01-01');
    expect(formatAdaptiveAxisTime(start, 30 * 86_400_000, 'strict-iso8601')).toBe('2027-01-01');
  });

  it('auto-flips floating tooltip at 50% X', () => {
    expect(computeTooltipPosition(200, 100, 760, 220).flipLeft).toBe(false);
    expect(computeTooltipPosition(500, 100, 760, 220).flipLeft).toBe(true);
  });

  it('resolves pointer brush drag into RFC3339 {from, to} bounds and rejects tiny clicks', () => {
    const start = Date.UTC(2027, 0, 1, 10, 0, 0);
    const end = Date.UTC(2027, 0, 1, 11, 0, 0);
    // Tiny click (< 8px) -> null
    expect(computeBrushTimeRange(100, 104, start, end, 50, 600)).toBeNull();
    // Forward drag from 25% to 75% of plot -> 10:15..10:45
    expect(computeBrushTimeRange(200, 500, start, end, 50, 600)).toEqual({
      from: '2027-01-01T10:15:00.000Z',
      to: '2027-01-01T10:45:00.000Z',
    });
    // Reverse drag produces identical sorted range
    expect(computeBrushTimeRange(500, 200, start, end, 50, 600)).toEqual({
      from: '2027-01-01T10:15:00.000Z',
      to: '2027-01-01T10:45:00.000Z',
    });
  });

  it('steps roving keyboard indices cleanly', () => {
    expect(nextTimelineIndex(null, 'ArrowRight', 5)).toBe(0);
    expect(nextTimelineIndex(0, 'ArrowRight', 5)).toBe(1);
    expect(nextTimelineIndex(4, 'ArrowRight', 5)).toBe(4);
    expect(nextTimelineIndex(null, 'ArrowLeft', 5)).toBe(4);
    expect(nextTimelineIndex(2, 'ArrowLeft', 5)).toBe(1);
    expect(nextTimelineIndex(2, 'Home', 5)).toBe(0);
    expect(nextTimelineIndex(2, 'End', 5)).toBe(4);
    expect(nextTimelineIndex(2, 'Escape', 5)).toBeNull();
    expect(nextTimelineIndex(2, 'KeyA', 5)).toBeUndefined();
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
  it('formats durations, error budgets, outage links, and state colors', () => {
    expect(formatDurationMs(0)).toBe('<1s');
    expect(formatDurationMs(12_000)).toBe('12s');
    expect(formatDurationMs(5 * 60_000)).toBe('5m');
    expect(formatDurationMs(2 * 3600_000 + 15 * 60_000)).toBe('2h 15m');
    expect(formatDurationMs(3 * 86_400_000 + 4 * 3600_000)).toBe('3d 4h');
    expect(formatErrorBudgetSeconds(0)).toBe('0s');
    expect(formatErrorBudgetSeconds(1420)).toBe('23m');
    expect(formatErrorBudgetSeconds(43200)).toBe('12h 0m');
    expect(formatErrorBudgetSeconds(-300)).toBe('-5m');
    expect(formatErrorBudgetSeconds(Number.NaN)).toBe('—');
    expect(
      outageHistoryPath({
        host: 'pay-01',
        service: 'Checkout',
        from: '2027-03-01T00:00:00Z',
        to: '2027-03-31T00:00:00Z',
      }),
    ).toBe('/history?host=pay-01&service=Checkout&from=2027-03-01T00%3A00%3A00Z&to=2027-03-31T00%3A00%3A00Z');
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
  it('computes stacked histogram bar geometry with integer Y ticks and X ticks', () => {
    const chart = computeHistogramChart([
      {
        timestamp: '2026-12-30T10:00:00Z',
        label: '2026-12-30 10:00',
        total: 4,
        counts: { CRITICAL: 3, WARNING: 1, OK: 0 },
      },
      {
        timestamp: '2026-12-30T11:00:00Z',
        label: '2026-12-30 11:00',
        total: 2,
        counts: { CRITICAL: 2 },
      },
    ]);
    expect(chart.maxBucketTotal).toBe(4);
    expect(chart.yMax).toBeGreaterThanOrEqual(4);
    expect(chart.yTicks.length).toBeGreaterThanOrEqual(3);
    expect(chart.xTicks.map((x) => x.label)).toEqual(['12-30 10:00', '12-30 11:00']);
    expect(chart.columns).toHaveLength(2);
    const bars = chart.columns[0]?.bars ?? [];
    expect(bars.map((b) => b.key)).toEqual(['CRITICAL', 'WARNING']);
    expect(bars[0]?.count).toBe(3);
    expect(bars[1]?.count).toBe(1);
    expect(bars[0]?.height).toBeCloseTo((3 / chart.yMax) * chart.plotH, 4);
  });

  it('colors SLA trend bars strictly against the actual SLA target rather than hardcoded 99%/99.8%', () => {
    // High-9s target (99.95%): 99.90% MUST be breached (red), not green/amber!
    const strictTrend = computeSlaTrendChart(
      [
        { day: '2027-03-01', pct: 99.9, unplanned: 86 },
        { day: '2027-03-02', pct: 99.96, unplanned: 34 },
        { day: '2027-03-03', pct: 100, unplanned: 0 },
      ],
      { targetPct: 99.95, warningThresholdPct: 99.98 },
    );
    expect(strictTrend.targetPct).toBe(99.95);
    expect(strictTrend.bars.map((b) => b.status)).toEqual(['breached', 'warning', 'met']);
    expect(strictTrend.bars.map((b) => b.fill)).toEqual(['#f43f5e', '#f59e0b', '#10b981']);
    expect(strictTrend.yTicks).toHaveLength(5);
    expect(strictTrend.xTicks).toHaveLength(3);
    expect(strictTrend.targetY).toBeGreaterThanOrEqual(strictTrend.pad.top);
    expect(strictTrend.targetY).toBeLessThanOrEqual(strictTrend.pad.top + strictTrend.plotH);

    // Lower target (95%): 97% MUST be met (green), not red!
    const relaxedTrend = computeSlaTrendChart(
      [
        { day: '2027-03-01', pct: 94.5, unplanned: 4752 },
        { day: '2027-03-02', pct: 95.2, unplanned: 4147 },
        { day: '2027-03-03', pct: 97.0, unplanned: 2592 },
      ],
      { targetPct: 95 },
    );
    expect(relaxedTrend.bars.map((b) => b.status)).toEqual(['breached', 'warning', 'met']);
    expect(relaxedTrend.bars.map((b) => b.fill)).toEqual(['#f43f5e', '#f59e0b', '#10b981']);
    expect(classifySlaPct(99.94, 99.95, 99.98)).toBe('breached');
  });
});
