// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ProblemGroupBy, ProblemSearch } from '../../api/explore';
import { cleanSelection, type Selection } from '../../explore/selection';
import type { UrlFilterSchema, UrlFilterValues } from '../../hooks/useUrlSyncedFilters';
import { type Message, msg } from '../../i18n/i18n';

/** How the problems are put together; `none` lists them one by one. */
export const PROBLEM_GROUPINGS = [
  'symptom',
  'check',
  'host',
  'hostgroup',
  'servicegroup',
  'realm',
  'none',
] as const satisfies readonly (ProblemGroupBy | 'none')[];
export type ProblemGrouping = (typeof PROBLEM_GROUPINGS)[number];

export const GROUPING_LABELS: Readonly<Record<ProblemGrouping, Message>> = {
  symptom: msg('Symptom'),
  check: msg('Check'),
  host: msg('Host'),
  hostgroup: msg('Host group'),
  servicegroup: msg('Service group'),
  realm: msg('Realm'),
  none: msg('One by one'),
};

export const PROBLEM_STATES = ['DOWN', 'CRITICAL', 'WARNING', 'UNKNOWN', 'UNREACHABLE'] as const;

export const PROBLEMS_FILTER_SCHEMA = {
  group: { kind: 'enum', values: PROBLEM_GROUPINGS, defaultValue: 'symptom' },
  q: { kind: 'string' },
  realm: { kind: 'string' },
  hostgroup: { kind: 'string' },
  servicegroup: { kind: 'string' },
  business_impact: { kind: 'string' },
  check: { kind: 'string' },
  host: { kind: 'string' },
  symptom: { kind: 'string' },
  state: { kind: 'string' },
  unhandled: { kind: 'boolean' },
  handled: { kind: 'boolean' },
} as const satisfies UrlFilterSchema;

export type ProblemFilters = UrlFilterValues<typeof PROBLEMS_FILTER_SCHEMA>;

export function problemSelection(filters: ProblemFilters): Selection {
  const { realm, hostgroup, servicegroup, business_impact, check, host } = filters;
  return cleanSelection({ realm, hostgroup, servicegroup, business_impact, check, host });
}

export function problemSearchOf(filters: ProblemFilters): ProblemSearch {
  return {
    selection: problemSelection(filters),
    symptom: filters.symptom.trim(),
    state: filters.state.trim(),
    unhandled: filters.unhandled,
    handled: filters.handled,
    q: filters.q.trim(),
  };
}

/** Whether the filters leave something out: then no problem found does not mean no problem. */
export function isNarrowed(search: ProblemSearch): boolean {
  return Boolean(
    search.symptom ||
      search.state ||
      search.unhandled ||
      search.handled ||
      search.q ||
      Object.keys(search.selection ?? {}).length > 0,
  );
}
