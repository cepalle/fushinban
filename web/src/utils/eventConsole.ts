// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ConsoleEvent } from '../api/enterprise';
import type { BulkCommandTarget } from '../api/types';
import { assertNever } from './assertNever';

export const EVENT_TIME_RANGES = ['', '1h', '6h', '24h', '7d'] as const;
export type EventTimeRange = (typeof EVENT_TIME_RANGES)[number];

const HOUR_MS = 60 * 60_000;

export function eventTimeRangeMs(range: Exclude<EventTimeRange, ''>): number {
  switch (range) {
    case '1h':
      return HOUR_MS;
    case '6h':
      return 6 * HOUR_MS;
    case '24h':
      return 24 * HOUR_MS;
    case '7d':
      return 7 * 24 * HOUR_MS;
    default:
      return assertNever(range, 'EventTimeRange');
  }
}

/**
 * Client-side time-window filter for Event Console rows based on `occurred_at`.
 * Active open root problems (`kind === 'problem'`) are NEVER hidden by the time range,
 * matching the server contract and pinned-problems banner.
 * Passing `nowMs` keeps the filter pure and deterministic for tests.
 */
export function filterEventsByTimeRange(
  events: readonly ConsoleEvent[],
  range: EventTimeRange,
  nowMs: number,
): readonly ConsoleEvent[] {
  if (range === '') return events;
  const cutoffMs = nowMs - eventTimeRangeMs(range);
  return events.filter((ev) => {
    if (ev.kind === 'problem') return true;
    const ts = Date.parse(ev.occurred_at);
    return Number.isFinite(ts) && ts >= cutoffMs;
  });
}

/** Only active problem events can be acknowledged or snoozed in Event Console bulk triage. */
export function isActionableEvent(ev: Pick<ConsoleEvent, 'kind'>): boolean {
  return ev.kind === 'problem';
}

const EXPANDABLE_MESSAGE_LENGTH = 80;

/** Whether an event message is long or multi-line enough to show an inline expand indicator. */
export function shouldOfferMessageExpand(message: string | undefined): boolean {
  if (!message) return false;
  return message.length > EXPANDABLE_MESSAGE_LENGTH || message.includes('\n');
}

/** Maps a ConsoleEvent to a Cycle 5 `POST /api/v1/commands/bulk` target object. */
export function toBulkCommandTarget(
  ev: Pick<ConsoleEvent, 'host_name' | 'service_desc'>,
): BulkCommandTarget {
  return ev.service_desc
    ? { host_name: ev.host_name, service_desc: ev.service_desc }
    : { host_name: ev.host_name };
}
