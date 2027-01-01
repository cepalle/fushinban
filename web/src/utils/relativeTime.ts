// SPDX-License-Identifier: AGPL-3.0-or-later

import { formatDurationMs } from './chartGeometry';
import { t } from '../i18n/i18n';

const MINUTE_MS = 60_000;

function parseInstant(value: string | number | null | undefined): number | null {
  if (value === null || value === undefined || value === '') return null;
  const ms = new Date(value).getTime();
  // Go writes an unset time as year 1.
  return Number.isNaN(ms) || ms <= 0 ? null : ms;
}

/**
 * Distance between an instant and now: "12m ago", "in 2h 15m". Under a minute, in either
 * direction, it is "just now": the clocks of the server and the browser may differ a little.
 * Null when there is no instant.
 */
export function relativeTimeLabel(
  value: string | number | null | undefined,
  nowMs: number,
): string | null {
  const ms = parseInstant(value);
  if (ms === null) return null;
  const elapsed = nowMs - ms;
  if (Math.abs(elapsed) < MINUTE_MS) return t('just now');
  return elapsed > 0
    ? t('{duration} ago', { duration: formatDurationMs(elapsed) })
    : t('in {duration}', { duration: formatDurationMs(-elapsed) });
}

/** How long a state has lasted: "for 2h 15m". Null when its start is not known. */
export function stateAgeLabel(
  since: string | number | null | undefined,
  nowMs: number,
): string | null {
  const ms = parseInstant(since);
  if (ms === null) return null;
  const elapsed = nowMs - ms;
  return t('for {duration}', { duration: elapsed < MINUTE_MS ? '<1m' : formatDurationMs(elapsed) });
}
