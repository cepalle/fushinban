// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ConfigTimePeriod, ConfigTimeRange } from '../../api/types';
import { type Message, msg, t } from '../../i18n/i18n';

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

const weekdayLabels: Record<string, Message> = {
  '0': msg('Sun'),
  '1': msg('Mon'),
  '2': msg('Tue'),
  '3': msg('Wed'),
  '4': msg('Thu'),
  '5': msg('Fri'),
  '6': msg('Sat'),
  sunday: msg('Sun'),
  monday: msg('Mon'),
  tuesday: msg('Tue'),
  wednesday: msg('Wed'),
  thursday: msg('Thu'),
  friday: msg('Fri'),
  saturday: msg('Sat'),
};

function formatMinute(m: number): string {
  const h = Math.floor(m / 60);
  const min = m % 60;
  return `${String(h).padStart(2, '0')}:${String(min).padStart(2, '0')}`;
}

function formatRanges(ranges: ConfigTimeRange[]): string {
  return ranges.map((r) => `${formatMinute(r.start_min)}-${formatMinute(r.end_min)}`).join(', ');
}

export function summarizeTimePeriod(
  tp: ConfigTimePeriod,
  translate: (message: Message) => string = t,
): string {
  const parts: string[] = [];
  if (tp.weekdays) {
    for (const [day, ranges] of Object.entries(tp.weekdays)) {
      if (ranges.length > 0) {
        const known = weekdayLabels[day.toLowerCase()];
        parts.push(`${known ? translate(known) : day} ${formatRanges(ranges)}`);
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
