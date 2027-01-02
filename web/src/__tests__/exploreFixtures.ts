// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  Diagnosis,
  ExploreLevel,
  ExploreNode,
  ExploreObject,
  ExploreResponse,
  ProblemGroup,
  ProblemGroupsResponse,
} from '../api/explore';
import type { ProblemSummary } from '../api/types';

const AT = '2027-01-01T10:00:00Z';

export function exploreNode(key: string, patch: Partial<ExploreNode> = {}): ExploreNode {
  return {
    key,
    group_by: 'realm',
    weather: 'sun',
    worst_state: 'OK',
    health_pct: 100,
    hosts_total: 10,
    hosts_up: 10,
    hosts_down: 0,
    hosts_unreachable: 0,
    hosts_pending: 0,
    services_total: 100,
    services_ok: 100,
    services_warning: 0,
    services_critical: 0,
    services_unknown: 0,
    services_pending: 0,
    root_problems: 0,
    unhandled: 0,
    unhandled_critical: 0,
    unhandled_warning: 0,
    handled_problems: 0,
    impacts: 0,
    acknowledged: 0,
    in_downtime: 0,
    max_business_impact: 3,
    ...patch,
  };
}

export function exploreObject(host: string, service?: string, patch: Partial<ExploreObject> = {}): ExploreObject {
  return {
    host_name: host,
    ...(service ? { service_desc: service } : {}),
    realm: 'Paris',
    state: service ? 'CRITICAL' : 'DOWN',
    state_type: 1,
    output: 'it broke',
    since: AT,
    acknowledged: false,
    in_downtime: false,
    flapping: false,
    is_problem: true,
    is_impact: false,
    ...patch,
  };
}

export function exploreResponse(
  level: ExploreLevel,
  items: readonly ExploreNode[],
  patch: Partial<ExploreResponse> = {},
): ExploreResponse {
  return {
    group_by: level,
    total: items.length,
    summary: exploreNode('', { hosts_total: 6135, services_total: 83_700 }),
    items: [...items],
    limit: 60,
    offset: 0,
    generated_at: AT,
    ...patch,
  };
}

export function problemGroup(key: string, patch: Partial<ProblemGroup> = {}): ProblemGroup {
  return {
    key,
    group_by: 'symptom',
    service_desc: 'Disk /',
    state: 'CRITICAL',
    output: 'DISK CRITICAL - 97%',
    total: 21,
    unhandled: 21,
    acknowledged: 0,
    in_downtime: 0,
    hosts: 21,
    impacts: 0,
    max_business_impact: 4,
    first_started_at: AT,
    last_started_at: AT,
    common: { realms: [], host_groups: ['role-db'], service_groups: [] },
    samples: [
      { host_name: 'db-1', service_desc: 'Disk /' },
      { host_name: 'db-2', service_desc: 'Disk /' },
    ],
    ...patch,
  };
}

export function problemGroups(
  items: readonly ProblemGroup[],
  patch: Partial<ProblemGroupsResponse> = {},
): ProblemGroupsResponse {
  const problems = items.reduce((sum, group) => sum + group.total, 0);
  return {
    group_by: 'symptom',
    total: items.length,
    problems,
    unhandled: items.reduce((sum, group) => sum + group.unhandled, 0),
    states: problems > 0 ? { CRITICAL: problems } : {},
    items: [...items],
    limit: 50,
    offset: 0,
    generated_at: AT,
    ...patch,
  };
}

export function problem(host: string, service?: string, patch: Partial<ProblemSummary> = {}): ProblemSummary {
  return {
    object_type: service ? 'service' : 'host',
    host_name: host,
    ...(service ? { service_desc: service } : {}),
    state: service ? 'CRITICAL' : 'DOWN',
    state_type: 1,
    output: 'it broke',
    business_impact: 3,
    effective_business_impact: 3,
    acknowledged: false,
    in_downtime: false,
    flapping: false,
    impacts: [],
    realm: 'Paris',
    problem_started_at: AT,
    ...patch,
  };
}

const NONE = { total: 0, items: [] };

export function diagnosisOf(host: string, service?: string, patch: Partial<Diagnosis> = {}): Diagnosis {
  return {
    target: {
      ...exploreObject(host, service),
      attempt: 3,
      max_attempts: 3,
      effective_business_impact: 4,
      host_groups: ['role-db'],
      service_groups: [],
    },
    healthy: false,
    since: AT,
    findings: [],
    chain: [],
    measures: [],
    impacts: NONE,
    similar: { ...NONE, common: { realms: [], host_groups: [], service_groups: [] } },
    same_time: NONE,
    events: [],
    ...patch,
  };
}
