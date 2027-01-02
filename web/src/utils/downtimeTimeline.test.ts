// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { Downtime } from '../api/types';
import {
  buildDowntimeTimeline,
  classifyAckExpiry,
  computeDowntimeStatusCounts,
  filterDowntimesByStatus,
  formatTimelineTickLabel,
  isDowntimeCancellable,
} from './downtimeTimeline';

const NOW = Date.parse('2027-01-02T12:00:00Z');

function makeDowntime(overrides: Partial<Downtime> = {}): Downtime {
  return {
    id: 'dt-1',
    object_type: 'host',
    host_name: 'web-01',
    author: 'ops',
    comment: 'Kernel patch',
    start_time: '2027-01-02T11:00:00Z',
    end_time: '2027-01-02T15:00:00Z',
    active: true,
    cancelled: false,
    ...overrides,
  };
}

describe('downtimeTimeline pure calculations', () => {
  const sample: Downtime[] = [
    makeDowntime({ id: 'active-1', active: true, cancelled: false }),
    makeDowntime({
      id: 'sched-1',
      host_name: 'db-01',
      service_desc: 'PostgreSQL',
      start_time: '2027-01-02T16:00:00Z',
      end_time: '2027-01-02T20:00:00Z',
      active: false,
      cancelled: false,
    }),
    makeDowntime({
      id: 'ended-1',
      host_name: 'cache-01',
      start_time: '2027-01-02T09:00:00Z',
      end_time: '2027-01-02T10:00:00Z',
      active: false,
      cancelled: false,
    }),
    makeDowntime({
      id: 'cancel-1',
      host_name: 'edge-01',
      start_time: '2027-01-02T13:00:00Z',
      end_time: '2027-01-02T14:00:00Z',
      active: false,
      cancelled: true,
    }),
  ];

  it('computes accurate status counts and filters by lifecycle pill', () => {
    expect(computeDowntimeStatusCounts(sample, NOW)).toEqual({
      all: 4,
      active: 1,
      scheduled: 1,
      ended: 1,
      cancelled: 1,
    });

    expect(filterDowntimesByStatus(sample, 'all', NOW)).toHaveLength(4);
    expect(filterDowntimesByStatus(sample, 'active', NOW).map((d) => d.id)).toEqual(['active-1']);
    expect(filterDowntimesByStatus(sample, 'scheduled', NOW).map((d) => d.id)).toEqual(['sched-1']);
    expect(filterDowntimesByStatus(sample, 'ended', NOW).map((d) => d.id)).toEqual(['ended-1']);
    expect(filterDowntimesByStatus(sample, 'cancelled', NOW).map((d) => d.id)).toEqual(['cancel-1']);
  });

  it('computes normalized 24h & 7d bar coordinates, Now marker, clipping, and greedy lane packing', () => {
    const layout24h = buildDowntimeTimeline(sample, '24h', NOW);
    // 24h window: [NOW - 4h, NOW + 20h] => NOW is at 4/24 = 16.6667%
    expect(layout24h.nowPct).toBeCloseTo((4 / 24) * 100, 3);
    expect(layout24h.ticks).toHaveLength(5);
    expect(layout24h.bars).toHaveLength(4);
    expect(layout24h.omittedCount).toBe(0);

    // ended-1 (09-10), active-1 (11-15), sched-1 (16-20) do NOT overlap -> share lane 0!
    // cancel-1 (13-14) overlaps active-1 (11-15) -> moves to lane 1!
    const byId = new Map(layout24h.bars.map((b) => [b.id, b]));
    expect(byId.get('ended-1')?.lane).toBe(0);
    expect(byId.get('active-1')?.lane).toBe(0);
    expect(byId.get('sched-1')?.lane).toBe(0);
    expect(byId.get('cancel-1')?.lane).toBe(1);
    expect(layout24h.laneCount).toBe(2);

    // 7d window: [NOW - 1d, NOW + 6d] => NOW is at 1/7 = 14.2857%
    const farFuture = makeDowntime({
      id: 'far-1',
      start_time: '2027-01-06T00:00:00Z',
      end_time: '2027-01-12T00:00:00Z',
      active: false,
    });
    const outOfRange = makeDowntime({
      id: 'old-1',
      start_time: '2026-12-01T00:00:00Z',
      end_time: '2026-12-01T02:00:00Z',
      active: false,
    });
    const layout7d = buildDowntimeTimeline([farFuture, outOfRange], '7d', NOW);
    expect(layout7d.nowPct).toBeCloseTo((1 / 7) * 100, 3);
    expect(layout7d.omittedCount).toBe(1);
    expect(layout7d.bars).toHaveLength(1);
    expect(layout7d.bars[0]?.clippedRight).toBe(true);
    expect(layout7d.bars[0]?.clippedLeft).toBe(false);
  });

  it('classifies cancellable downtimes (excluding ended and cancelled) (M12)', () => {
    expect(
      sample.map((dt) => [dt.id, isDowntimeCancellable(dt, NOW)]),
    ).toEqual([
      ['active-1', true],
      ['sched-1', true],
      ['ended-1', false],
      ['cancel-1', false],
    ]);
  });

  it('formats 7-day timeline tick labels with actual HH:MM minutes instead of hardcoded :00 (L4)', () => {
    const ts = new Date(2027, 0, 2, 12, 37, 0).getTime();
    expect(formatTimelineTickLabel(ts, '24h')).toBe('12:37');
    expect(formatTimelineTickLabel(ts, '7d')).toBe('01-02 12:37');
  });

  it('classifies acknowledgement expiry cleanly', () => {
    expect(classifyAckExpiry(undefined, NOW)).toBeNull();
    expect(classifyAckExpiry(null, NOW)).toBeNull();
    expect(classifyAckExpiry('0001-01-01T00:00:00Z', NOW)).toBeNull();
    expect(classifyAckExpiry('2027-01-02T11:30:00Z', NOW)).toEqual({ kind: 'expired' });
    expect(classifyAckExpiry('2027-01-02T14:00:00Z', NOW)).toEqual({
      kind: 'active',
      remainingMs: 2 * 3600 * 1000,
    });
  });
});
