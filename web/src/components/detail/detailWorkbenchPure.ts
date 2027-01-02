// SPDX-License-Identifier: AGPL-3.0-or-later

import {
  serviceHasProblem,
  serviceStateName,
  type ServiceStatus,
  type StateHistoryEntry,
} from '../../api/types';
import type { UrlFilterSchema } from '../../hooks/useUrlSyncedFilters';
import type { PerfdataStateMarker } from '../../utils/chartGeometry';
import { worstFirst } from '../../utils/serviceOrder';
import { PERFDATA_RANGES } from './PerfdataPanel';

export type HostServiceFilter = 'all' | 'problems' | 'ok';

export const HOST_SERVICE_FILTERS: readonly HostServiceFilter[] = ['all', 'problems', 'ok'];

export interface HostServiceCounts {
  readonly all: number;
  readonly problems: number;
  readonly ok: number;
}

export interface FilteredLongOutput {
  readonly lines: readonly string[];
  readonly totalLines: number;
  readonly matchedLines: number;
  readonly text: string;
}

/**
 * Shared URL query-param schema for detail page chart deep links (`?metric=...&range=...`).
 * Preserves unmanaged query params such as `?inspect=...`.
 */
export const DETAIL_CHART_URL_SCHEMA = {
  metric: { kind: 'string', defaultValue: '' },
  range: { kind: 'enum', values: PERFDATA_RANGES, defaultValue: '1h' },
} as const satisfies UrlFilterSchema;

/**
 * Returns crisp left severity accent border classes (`border-l-4`) color-coded by
 * host or service state (rose for DOWN/CRITICAL, amber for WARNING, violet for
 * UNREACHABLE/UNKNOWN, emerald for UP/OK, slate for PENDING).
 */
export function severityBorderClass(state: string): string {
  switch (state.trim().toUpperCase()) {
    case 'DOWN':
    case 'CRITICAL':
      return 'border-l-4 border-l-rose-600 dark:border-l-rose-500';
    case 'WARNING':
      return 'border-l-4 border-l-amber-500 dark:border-l-amber-400';
    case 'UNREACHABLE':
    case 'UNKNOWN':
      return 'border-l-4 border-l-violet-500 dark:border-l-violet-400';
    case 'UP':
    case 'OK':
      return 'border-l-4 border-l-emerald-500 dark:border-l-emerald-400';
    default:
      return 'border-l-4 border-l-slate-400 dark:border-l-slate-600';
  }
}

/** Counts host services across the `All | Problems | OK` filter pills. */
export function countHostServices(services: readonly Pick<ServiceStatus, 'state'>[]): HostServiceCounts {
  let problems = 0;
  let ok = 0;
  for (const svc of services) {
    if (serviceHasProblem(svc.state)) problems += 1;
    else if (svc.state === 0) ok += 1;
  }
  return { all: services.length, problems, ok };
}

/**
 * Filters a host's services by state bucket (`all`, `problems`, `ok`) and case-insensitive
 * search across description, output, and state name, ordered worst-state first.
 */
export function filterHostServices<T extends Pick<ServiceStatus, 'state' | 'description' | 'output'>>(
  services: readonly T[],
  filter: HostServiceFilter,
  query: string,
): readonly T[] {
  const needle = query.trim().toLowerCase();
  const filtered = services.filter((svc) => {
    if (filter === 'problems' && !serviceHasProblem(svc.state)) return false;
    if (filter === 'ok' && svc.state !== 0) return false;
    if (needle) {
      const desc = svc.description.toLowerCase();
      const output = svc.output.toLowerCase();
      const stateName = serviceStateName(svc.state).toLowerCase();
      if (!desc.includes(needle) && !output.includes(needle) && !stateName.includes(needle)) {
        return false;
      }
    }
    return true;
  });
  return worstFirst(filtered);
}

/** Maps state history entries onto `PerfdataChart` vertical transition markers. */
export function historyToStateMarkers(
  history: readonly Pick<StateHistoryEntry, 'occurred_at' | 'state' | 'state_type' | 'output' | 'service_desc'>[],
): readonly PerfdataStateMarker[] {
  return history.map((entry) => ({
    at: entry.occurred_at,
    state: entry.state,
    stateType: entry.state_type === 1 ? 'HARD' : 'SOFT',
    output: entry.service_desc ? `${entry.service_desc}: ${entry.output}` : entry.output,
  }));
}

/** Builds a deep link to the Business Process Simulator pre-targeted to a BP service. */
export function buildBPSimulatorPath(host: string, service: string): string {
  const qs = new URLSearchParams();
  if (host) qs.set('host', host);
  if (service) qs.set('service', service);
  const query = qs.toString();
  return query ? `/business-indicators?${query}` : '/business-indicators';
}

/** Filters extended plugin output lines case-insensitively without mutating source text. */
export function filterLongOutputLines(longOutput: string, query: string): FilteredLongOutput {
  const allLines = longOutput.split('\n');
  const needle = query.trim().toLowerCase();
  if (!needle) {
    return {
      lines: allLines,
      totalLines: allLines.length,
      matchedLines: allLines.length,
      text: longOutput,
    };
  }
  const matched = allLines.filter((line) => line.toLowerCase().includes(needle));
  return {
    lines: matched,
    totalLines: allLines.length,
    matchedLines: matched.length,
    text: matched.join('\n'),
  };
}
