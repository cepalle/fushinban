// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ConfigTimePeriod, ConfigTimeRange } from '../../api/types';

export type BrowserTab =
  | 'hosts'
  | 'services'
  | 'host_groups'
  | 'service_groups'
  | 'commands'
  | 'time_periods'
  | 'contacts'
  | 'notification_ways'
  | 'triggers'
  | 'modulations'
  | 'discovery_rules'
  | 'realms'
  | 'deps_escalations';

export interface ModulationRow {
  id: string;
  kind: 'Check' | 'Result' | 'Business Impact' | 'Macro';
  name: string;
  period: string;
  detail: string;
}

export const MODULATION_KIND_STYLES: Record<ModulationRow['kind'], string> = {
  Check: 'border-sky-500/30 bg-sky-500/10 text-sky-700 dark:text-sky-300',
  Result: 'border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-300',
  'Business Impact': 'border-rose-500/30 bg-rose-500/10 text-rose-700 dark:text-rose-300',
  Macro: 'border-indigo-500/30 bg-indigo-500/10 text-indigo-700 dark:text-indigo-300',
};

const weekdayLabels: Record<string, string> = {
  '0': 'Sun',
  '1': 'Mon',
  '2': 'Tue',
  '3': 'Wed',
  '4': 'Thu',
  '5': 'Fri',
  '6': 'Sat',
  sunday: 'Sun',
  monday: 'Mon',
  tuesday: 'Tue',
  wednesday: 'Wed',
  thursday: 'Thu',
  friday: 'Fri',
  saturday: 'Sat',
};

function formatMinute(m: number): string {
  const h = Math.floor(m / 60);
  const min = m % 60;
  return `${String(h).padStart(2, '0')}:${String(min).padStart(2, '0')}`;
}

function formatRanges(ranges: ConfigTimeRange[]): string {
  return ranges.map((r) => `${formatMinute(r.start_min)}-${formatMinute(r.end_min)}`).join(', ');
}

export function summarizeTimePeriod(tp: ConfigTimePeriod): string {
  const parts: string[] = [];
  if (tp.weekdays) {
    for (const [day, ranges] of Object.entries(tp.weekdays)) {
      if (ranges.length > 0) {
        const label = weekdayLabels[day.toLowerCase()] ?? day;
        parts.push(`${label} ${formatRanges(ranges)}`);
      }
    }
  }
  return parts.length > 0 ? parts.join(' · ') : '—';
}

export function matchesSearch(
  query: string,
  fields: Array<string | number | string[] | number[] | Record<string, string> | undefined>,
): boolean {
  if (!query) return true;
  const q = query.toLowerCase();
  for (const field of fields) {
    if (field === undefined) continue;
    if (typeof field === 'string' && field.toLowerCase().includes(q)) return true;
    if (typeof field === 'number' && String(field).includes(q)) return true;
    if (Array.isArray(field)) {
      if (field.some((item) => String(item).toLowerCase().includes(q))) return true;
    } else if (typeof field === 'object') {
      for (const [k, v] of Object.entries(field)) {
        if (k.toLowerCase().includes(q) || v.toLowerCase().includes(q)) return true;
      }
    }
  }
  return false;
}
