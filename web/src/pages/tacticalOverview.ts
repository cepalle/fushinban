// SPDX-License-Identifier: AGPL-3.0-or-later

import type { DaemonInfo, DaemonRole, OverviewStats, StreamEvent } from '../api/types';
import { inspectObject, type InspectTarget } from '../components/inspector/inspectTarget';

export type KpiAccent = 'healthy' | 'warning' | 'critical' | 'neutral';

export type DaemonRoleHealth = 'healthy' | 'degraded' | 'down' | 'unknown';

export interface DaemonRolePill {
  readonly role: DaemonRole;
  readonly label: string;
  readonly health: DaemonRoleHealth;
  readonly healthyCount: number;
  readonly totalCount: number;
}

const CANONICAL_ROLES: ReadonlyArray<{ readonly role: DaemonRole; readonly label: string }> = [
  { role: 'arbiter', label: 'Arbiter' },
  { role: 'scheduler', label: 'Sched' },
  { role: 'poller', label: 'Poll' },
  { role: 'reactionner', label: 'React' },
  { role: 'broker', label: 'Broker' },
  { role: 'receiver', label: 'Recv' },
];

export function summarizeDaemonRoles(
  daemons: readonly DaemonInfo[] | undefined,
): readonly DaemonRolePill[] {
  return CANONICAL_ROLES.map(({ role, label }) => {
    if (daemons === undefined) {
      return { role, label, health: 'unknown', healthyCount: 0, totalCount: 0 };
    }
    const matching = daemons.filter((d) => d.role === role);
    const totalCount = matching.length;
    const healthyCount = matching.filter((d) => d.healthy).length;
    let health: DaemonRoleHealth;
    if (totalCount === 0) {
      health = 'unknown';
    } else if (healthyCount === totalCount) {
      health = 'healthy';
    } else if (healthyCount > 0) {
      health = 'degraded';
    } else {
      health = 'down';
    }
    return { role, label, health, healthyCount, totalCount };
  });
}

export function hostKpiAccent(ov: OverviewStats): KpiAccent {
  if (ov.total_hosts === 0) return 'neutral';
  if ((ov.hosts_by_state.DOWN ?? 0) > 0) return 'critical';
  if ((ov.hosts_by_state.UNREACHABLE ?? 0) > 0) return 'warning';
  return 'healthy';
}

export function serviceKpiAccent(ov: OverviewStats): KpiAccent {
  if (ov.total_services === 0) return 'neutral';
  if ((ov.services_by_state.CRITICAL ?? 0) > 0) return 'critical';
  if ((ov.services_by_state.WARNING ?? 0) > 0 || (ov.services_by_state.UNKNOWN ?? 0) > 0) {
    return 'warning';
  }
  return 'healthy';
}

export function problemKpiAccent(ov: OverviewStats): KpiAccent {
  if (ov.unhandled_problems > 0) return 'critical';
  if (ov.root_problems > 0) return 'warning';
  return 'healthy';
}

export function daemonKpiAccent(ov: OverviewStats): KpiAccent {
  if (ov.daemons_total === 0) return 'neutral';
  if (ov.daemons_healthy === 0) return 'critical';
  if (ov.daemons_healthy < ov.daemons_total) return 'warning';
  return 'healthy';
}

function readStringField(data: unknown, key: string): string | undefined {
  if (typeof data !== 'object' || data === null) return undefined;
  const value: unknown = Reflect.get(data, key);
  return typeof value === 'string' && value.trim().length > 0 ? value.trim() : undefined;
}

export interface BrokDisplayTarget {
  readonly label: string;
  readonly inspectTarget: InspectTarget | null;
}

/** Extracts an inspectable host/service target from an incoming SSE brok frame when present. */
export function extractBrokTarget(ev: StreamEvent): BrokDisplayTarget {
  const hostName = readStringField(ev.data, 'host_name') ?? readStringField(ev.data, 'name');
  const serviceDesc =
    readStringField(ev.data, 'service_description') ?? readStringField(ev.data, 'description');
  if (hostName) {
    return {
      label: serviceDesc ? `${hostName} / ${serviceDesc}` : hostName,
      inspectTarget: inspectObject(hostName, serviceDesc),
    };
  }
  return {
    label: ev.source || ev.type,
    inspectTarget: null,
  };
}
