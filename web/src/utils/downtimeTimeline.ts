// SPDX-License-Identifier: AGPL-3.0-or-later

import type { Downtime } from '../api/types';
import { assertNever } from './assertNever';
import { classifyDowntimeStatus, type DowntimeDisplayStatus } from './commandBuilder';
import { objectLabel } from './objectLink';

export const TIMELINE_WINDOWS = ['24h', '7d'] as const;
export type TimelineWindowId = (typeof TIMELINE_WINDOWS)[number];

export const DOWNTIME_STATUS_FILTERS = [
  'all',
  'active',
  'scheduled',
  'ended',
  'cancelled',
] as const;
export type DowntimeStatusFilter = (typeof DOWNTIME_STATUS_FILTERS)[number];

export interface DowntimeStatusCounts {
  readonly all: number;
  readonly active: number;
  readonly scheduled: number;
  readonly ended: number;
  readonly cancelled: number;
}

export interface TimelineTick {
  readonly pct: number;
  readonly timestampMs: number;
}

export interface TimelineBar {
  readonly id: string;
  readonly downtime: Downtime;
  readonly status: DowntimeDisplayStatus;
  readonly label: string;
  readonly startMs: number;
  readonly endMs: number;
  readonly startPct: number;
  readonly widthPct: number;
  readonly lane: number;
  readonly clippedLeft: boolean;
  readonly clippedRight: boolean;
  readonly durationMs: number;
}

export interface TimelineLayout {
  readonly windowId: TimelineWindowId;
  readonly windowStartMs: number;
  readonly windowEndMs: number;
  readonly nowPct: number;
  readonly ticks: readonly TimelineTick[];
  readonly bars: readonly TimelineBar[];
  readonly laneCount: number;
  readonly omittedCount: number;
}

export type AckExpiryState =
  | { readonly kind: 'active'; readonly remainingMs: number }
  | { readonly kind: 'expired' }
  | null;

const HOUR_MS = 60 * 60_000;
const DAY_MS = 24 * HOUR_MS;
const MIN_BAR_WIDTH_PCT = 1.5;
const LANE_GAP_PCT = 0.6;

/** Counts downtimes by lifecycle status relative to `nowMs`. */
export function computeDowntimeStatusCounts(
  downtimes: readonly Downtime[],
  nowMs: number,
): DowntimeStatusCounts {
  let active = 0;
  let scheduled = 0;
  let ended = 0;
  let cancelled = 0;
  for (const dt of downtimes) {
    const status = classifyDowntimeStatus(dt, nowMs);
    switch (status) {
      case 'ACTIVE':
        active += 1;
        break;
      case 'SCHEDULED':
        scheduled += 1;
        break;
      case 'ENDED':
        ended += 1;
        break;
      case 'CANCELLED':
        cancelled += 1;
        break;
      default:
        assertNever(status, 'DowntimeDisplayStatus');
    }
  }
  return {
    all: downtimes.length,
    active,
    scheduled,
    ended,
    cancelled,
  };
}

/** Filters a downtime list by lifecycle status pill relative to `nowMs`. */
export function filterDowntimesByStatus(
  downtimes: readonly Downtime[],
  filter: DowntimeStatusFilter,
  nowMs: number,
): readonly Downtime[] {
  if (filter === 'all') return downtimes;
  return downtimes.filter((dt) => {
    const status = classifyDowntimeStatus(dt, nowMs);
    switch (filter) {
      case 'active':
        return status === 'ACTIVE';
      case 'scheduled':
        return status === 'SCHEDULED';
      case 'ended':
        return status === 'ENDED';
      case 'cancelled':
        return status === 'CANCELLED';
      default:
        return assertNever(filter, 'DowntimeStatusFilter');
    }
  });
}

function windowBounds(
  windowId: TimelineWindowId,
  nowMs: number,
): { readonly startMs: number; readonly endMs: number } {
  switch (windowId) {
    case '24h':
      return { startMs: nowMs - 4 * HOUR_MS, endMs: nowMs + 20 * HOUR_MS };
    case '7d':
      return { startMs: nowMs - DAY_MS, endMs: nowMs + 6 * DAY_MS };
    default:
      return assertNever(windowId, 'TimelineWindowId');
  }
}

/**
 * Computes normalized SVG Gantt coordinates, greedy non-overlapping lane assignments, axis ticks,
 * and `"Now"` marker position for a `24h` or `7d` maintenance timeline window.
 * Pure: requires explicit `nowMs` (zero ambient `Date.now()`).
 */
export function buildDowntimeTimeline(
  downtimes: readonly Downtime[],
  windowId: TimelineWindowId,
  nowMs: number,
): TimelineLayout {
  const { startMs: windowStartMs, endMs: windowEndMs } = windowBounds(windowId, nowMs);
  const spanMs = Math.max(1, windowEndMs - windowStartMs);
  const nowPct = Math.max(0, Math.min(100, ((nowMs - windowStartMs) / spanMs) * 100));

  const tickCount = 5;
  const ticks: TimelineTick[] = [];
  for (let i = 0; i < tickCount; i += 1) {
    const pct = (i / (tickCount - 1)) * 100;
    ticks.push({
      pct,
      timestampMs: windowStartMs + (spanMs * i) / (tickCount - 1),
    });
  }

  interface Candidate {
    readonly dt: Downtime;
    readonly status: DowntimeDisplayStatus;
    readonly startMs: number;
    readonly endMs: number;
    readonly clampedStartPct: number;
    readonly widthPct: number;
    readonly clippedLeft: boolean;
    readonly clippedRight: boolean;
  }

  const candidates: Candidate[] = [];
  let omittedCount = 0;

  for (const dt of downtimes) {
    const startMs = Date.parse(dt.start_time);
    const endMs = Date.parse(dt.end_time);
    if (!Number.isFinite(startMs) || !Number.isFinite(endMs) || endMs <= startMs) {
      omittedCount += 1;
      continue;
    }
    if (endMs <= windowStartMs || startMs >= windowEndMs) {
      omittedCount += 1;
      continue;
    }

    const clippedLeft = startMs < windowStartMs;
    const clippedRight = endMs > windowEndMs;
    const clampedStart = Math.max(startMs, windowStartMs);
    const clampedEnd = Math.min(endMs, windowEndMs);

    const rawStartPct = ((clampedStart - windowStartMs) / spanMs) * 100;
    const rawWidthPct = ((clampedEnd - clampedStart) / spanMs) * 100;
    const widthPct = Math.min(100 - rawStartPct, Math.max(MIN_BAR_WIDTH_PCT, rawWidthPct));
    const clampedStartPct = Math.max(0, Math.min(100 - widthPct, rawStartPct));

    candidates.push({
      dt,
      status: classifyDowntimeStatus(dt, nowMs),
      startMs,
      endMs,
      clampedStartPct,
      widthPct,
      clippedLeft,
      clippedRight,
    });
  }

  candidates.sort(
    (a, b) => a.startMs - b.startMs || a.endMs - b.endMs || a.dt.id.localeCompare(b.dt.id),
  );

  // Greedy interval packing into non-overlapping lanes.
  const laneEnds: number[] = [];
  const bars: TimelineBar[] = [];
  for (const c of candidates) {
    let assignedLane = -1;
    for (let lane = 0; lane < laneEnds.length; lane += 1) {
      const prevEnd = laneEnds[lane];
      if (prevEnd !== undefined && prevEnd + LANE_GAP_PCT <= c.clampedStartPct) {
        assignedLane = lane;
        laneEnds[lane] = c.clampedStartPct + c.widthPct;
        break;
      }
    }
    if (assignedLane < 0) {
      assignedLane = laneEnds.length;
      laneEnds.push(c.clampedStartPct + c.widthPct);
    }

    bars.push({
      id: c.dt.id,
      downtime: c.dt,
      status: c.status,
      label: objectLabel(c.dt.host_name, c.dt.service_desc),
      startMs: c.startMs,
      endMs: c.endMs,
      startPct: c.clampedStartPct,
      widthPct: c.widthPct,
      lane: assignedLane,
      clippedLeft: c.clippedLeft,
      clippedRight: c.clippedRight,
      durationMs: Math.max(0, c.endMs - c.startMs),
    });
  }

  return {
    windowId,
    windowStartMs,
    windowEndMs,
    nowPct,
    ticks,
    bars,
    laneCount: laneEnds.length,
    omittedCount,
  };
}

/** Whether a downtime can still be cancelled (only ACTIVE or SCHEDULED; never ENDED or CANCELLED). */
export function isDowntimeCancellable(
  dt: { readonly cancelled: boolean; readonly active: boolean; readonly end_time: string },
  nowMs: number,
): boolean {
  const status = classifyDowntimeStatus(dt, nowMs);
  return status === 'ACTIVE' || status === 'SCHEDULED';
}

/** Formats a timeline axis tick timestamp without dropping minutes on 7-day horizons. */
export function formatTimelineTickLabel(
  timestampMs: number,
  windowId: TimelineWindowId,
): string {
  const d = new Date(timestampMs);
  const pad = (n: number) => String(n).padStart(2, '0');
  const hhmm = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
  if (windowId === '24h') {
    return hhmm;
  }
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${hhmm}`;
}

/** Classifies an acknowledgement's optional `expires_at` timestamp relative to `nowMs`. */
export function classifyAckExpiry(
  expiresAt: string | null | undefined,
  nowMs: number,
): AckExpiryState {
  if (!expiresAt) return null;
  const expMs = Date.parse(expiresAt);
  if (!Number.isFinite(expMs) || expMs <= 0 || !Number.isFinite(nowMs)) return null;
  const remainingMs = expMs - nowMs;
  if (remainingMs <= 0) return { kind: 'expired' };
  return { kind: 'active', remainingMs };
}
