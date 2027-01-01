// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { PerfdataPoint } from '../api/types';
import {
  DEFAULT_PERFDATA_PAD,
  DEFAULT_PERFDATA_WIDTH,
  aggregateDailySlaTrend,
  computePerfdataPlot,
  findNearestPointIndex,
  finiteMinMax,
  formatAxisTick,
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
