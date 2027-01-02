// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { PerfdataBatchSeries } from '../../api/enterprise';
import {
  byUnit,
  computeMeasureStats,
  computeSeriesChart,
  formatBatchTargetsInput,
  formatTarget,
  measureLevel,
  niceTicks,
  parseBatchTargets,
  pointAt,
  readSeries,
  seriesInk,
  sparklinePath,
} from './measureSeries';

const FRAME = { width: 120, height: 120, left: 10, right: 10, top: 10, bottom: 10 };

function batch(
  host: string,
  values: readonly (readonly [minute: number, value: number])[],
  uom = '%',
  thresholds?: { warn?: number; crit?: number },
): PerfdataBatchSeries {
  return {
    host,
    metric: 'used',
    label: host,
    points: values.map(([minute, value]) => ({
      time: new Date(Date.UTC(2027, 0, 1, 10, minute)).toISOString(),
      host_name: host,
      metric: 'used',
      value,
      uom,
      ...(thresholds?.warn !== undefined ? { warn: thresholds.warn } : {}),
      ...(thresholds?.crit !== undefined ? { crit: thresholds.crit } : {}),
    })),
  };
}

describe('the measures of an element', () => {
  it('are read from lines, where a service may hold slashes, and from lists', () => {
    expect(parseBatchTargets('web-01/HTTP/time\nweb-02/HTTP, db-01\n//x')).toEqual([
      { host: 'web-01', service: 'HTTP', metric: 'time' },
      { host: 'web-02', service: 'HTTP', metric: undefined },
      { host: 'db-01', service: undefined, metric: undefined },
    ]);
    for (const target of [
      { host: 'db-01', service: 'Disk /var', metric: 'used' },
      { host: 'db-01', service: 'Disk /', metric: 'used' },
      { host: 'db-01', service: 'Disk /', metric: undefined },
    ]) {
      expect(parseBatchTargets(formatTarget(target))).toEqual([target]);
    }
    expect(parseBatchTargets([{ host: 'web-01', service: 'HTTP', label: 'Web' }, { host: '  ' }, 'db-01/PG/conn', null])).toEqual([
      { host: 'web-01', service: 'HTTP', metric: undefined, label: 'Web' },
      { host: 'db-01', service: 'PG', metric: 'conn' },
    ]);
  });

  it('are written back on lines', () => {
    expect(formatBatchTargetsInput([{ host: 'web-01', service: 'HTTP', metric: 'time' }, { host: 'sw', metric: 'rtt' }])).toBe(
      'web-01/HTTP/time\nsw//rtt',
    );
    expect(parseBatchTargets('sw//rtt')).toEqual([{ host: 'sw', service: undefined, metric: 'rtt' }]);
    expect(formatBatchTargetsInput(null)).toBe('');
  });
});

describe('curves', () => {
  it('leave out points that cannot be drawn and keep the colour of each measure', () => {
    const [silent, second] = readSeries([batch('a', [[0, Number.NaN]]), batch('b', [[0, 1], [5, 2]])]);
    expect(silent?.points).toEqual([]);
    expect(second?.ink).toBe(seriesInk(1));
    expect(second?.points).toHaveLength(2);
    expect(seriesInk(99)).not.toBe(seriesInk(0));
  });

  it('never share a chart between two units', () => {
    const groups = byUnit(readSeries([batch('a', [[0, 1]]), batch('b', [[0, 1]], 'ms'), batch('c', [[0, 1]]), batch('d', [])]));
    expect(groups.map((group) => group.map(({ host }) => host))).toEqual([['a', 'c'], ['b']]);
  });

  it('are placed between round values', () => {
    const chart = computeSeriesChart(readSeries([batch('a', [[0, 10], [10, 40]])]), FRAME);
    expect(chart?.ticks.map(({ value }) => value)).toEqual([0, 10, 20, 30, 40]);
    expect(chart?.lines[0]?.path).toBe('M10.0,85.0 L110.0,10.0');
    expect(chart?.timeAt(60)).toBe(Date.UTC(2027, 0, 1, 10, 5));
    expect(computeSeriesChart([], FRAME)).toBeNull();
  });

  it('computes single-series warn/crit thresholds, off-scale badges, and keeps narrow X ticks', () => {
    const single = readSeries([batch('a', [[0, 15], [30, 25]], 'ms', { warn: 80, crit: 120 })]);
    const narrowFrame = { width: 320, height: 180, left: 50, right: 10, top: 10, bottom: 20 };

    // Default data-fit keeps far-away thresholds off-scale without crushing baseline
    const dataFit = computeSeriesChart(single, narrowFrame);
    expect(dataFit).not.toBeNull();
    expect(dataFit?.warn).toBe(80);
    expect(dataFit?.crit).toBe(120);
    expect(dataFit?.warnY).toBeNull();
    expect(dataFit?.critY).toBeNull();
    expect(dataFit?.offScaleThresholds).toEqual([
      { kind: 'warn', value: 80, direction: 'above' },
      { kind: 'crit', value: 120, direction: 'above' },
    ]);
    // Narrow containers keep both start and end X ticks instead of dropping end timestamp
    expect(dataFit?.xTicks).toHaveLength(2);

    // includeThresholds pulls warn & crit onto the chart
    const withThresholds = computeSeriesChart(single, narrowFrame, { includeThresholds: true });
    expect(withThresholds?.warnY).not.toBeNull();
    expect(withThresholds?.critY).not.toBeNull();
    expect(withThresholds?.offScaleThresholds).toEqual([]);
    expect(withThresholds?.thresholdBands.map((b) => b.kind)).toEqual(['warn', 'crit']);

    // Multi-series omits single-series threshold lines
    const multi = readSeries([
      batch('a', [[0, 15], [30, 25]], 'ms', { warn: 20, crit: 30 }),
      batch('b', [[0, 18], [30, 22]], 'ms', { warn: 20, crit: 30 }),
    ]);
    const multiChart = computeSeriesChart(multi, narrowFrame);
    expect(multiChart?.warnY).toBeNull();
    expect(multiChart?.critY).toBeNull();
    expect(multiChart?.offScaleThresholds).toEqual([]);
  });

  it('computes pure summary stats (min, avg, p95, max, last) for measure series', () => {
    const [one] = readSeries([batch('a', [[0, 10], [1, 20], [2, 30], [3, 40], [4, 50]])]);
    if (!one) throw new Error('expected a series');
    expect(computeMeasureStats(one.points)).toEqual({
      min: 10,
      avg: 30,
      p95: 48,
      max: 50,
      last: 50,
      count: 5,
    });
  });

  it('draw a flat one, and one far from zero, within the chart', () => {
    for (const values of [[[0, 0], [1, 0]], [[0, 5], [1, 5]], [[0, -3], [1, -3]], [[0, 1000], [1, 1001]]] as const) {
      const chart = computeSeriesChart(readSeries([batch('a', values)]), FRAME);
      const ys = (chart?.lines[0]?.path ?? '').match(/,(-?[\d.]+)/g)?.map((y) => Number(y.slice(1))) ?? [];
      expect(ys).toHaveLength(2);
      for (const y of ys) {
        expect(y).toBeGreaterThanOrEqual(FRAME.top);
        expect(y).toBeLessThanOrEqual(FRAME.height - FRAME.bottom);
      }
    }
  });

  it('hold hundreds of thousands of points', () => {
    const points = Array.from({ length: 160_000 }, (_, i) => ({ time: i, value: i % 100 }));
    const [one] = readSeries([batch('a', [[0, 1]])]);
    if (!one) throw new Error('expected a curve');
    expect(computeSeriesChart([{ ...one, points }], FRAME)?.to).toBe(159_999);
  });

  it('count in tenths without drifting', () => {
    expect(niceTicks(0, 0.3)).toEqual([0, 0.1, 0.2, 0.3]);
    expect(niceTicks(7, 7)).toEqual([7]);
  });

  it('find the nearest point to a time', () => {
    const points = [0, 10, 20].map((time) => ({ time, value: time }));
    expect([-5, 4, 6, 14, 99].map((time) => pointAt(points, time)?.time)).toEqual([0, 0, 10, 10, 20]);
    expect(pointAt([], 5)).toBeUndefined();
  });

  it('need two points for a small one', () => {
    expect(sparklinePath([{ time: 0, value: 1 }], 100, 20)).toBe('');
    expect(sparklinePath([{ time: 0, value: 1 }, { time: 1, value: 1 }], 100, 20)).toBe('M1.0,10.0 L99.0,10.0');
  });
});

describe('a value and its thresholds', () => {
  it('knows which way is bad', () => {
    expect([measureLevel(97, 80, 95), measureLevel(85, 80, 95), measureLevel(10, 80, 95)]).toEqual(['critical', 'warning', 'ok']);
    // Free space: the critical threshold is the lower one.
    expect([measureLevel(3, 20, 5), measureLevel(15, 20, 5), measureLevel(60, 20, 5)]).toEqual(['critical', 'warning', 'ok']);
    expect(measureLevel(1e9)).toBe('ok');
  });
});
