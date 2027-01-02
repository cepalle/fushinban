// SPDX-License-Identifier: AGPL-3.0-or-later

import type { DaemonInfo, DaemonRole, OverviewStats, StreamEvent } from '../api/types';
import { inspectObject, type InspectTarget } from '../components/inspector/inspectTarget';
import { type DisplayText, type Message, msg, phrase } from '../i18n/i18n';
import { assertNever } from '../utils/assertNever';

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

export type BrokStreamFilter = 'all' | 'checks' | 'state_changes' | 'alerts';

export const BROK_STREAM_FILTERS = [
  'all',
  'checks',
  'state_changes',
  'alerts',
] as const satisfies readonly BrokStreamFilter[];

export const BROK_STREAM_FILTER_LABELS: Readonly<Record<BrokStreamFilter, Message>> = {
  all: msg('All'),
  checks: msg('Checks'),
  state_changes: msg('State Changes'),
  alerts: msg('Alerts'),
};

export type BrokBadgeCategory = 'check' | 'state_change' | 'alert' | 'system';

export interface BrokTypeMeta {
  readonly label: DisplayText;
  readonly category: BrokBadgeCategory;
  readonly rawType: string;
}

function humanizeBrokType(raw: string): string {
  const cleaned = raw.trim();
  if (!cleaned) return 'Event';
  return cleaned
    .split(/[_\s]+/)
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1).toLowerCase())
    .join(' ');
}

/** Maps internal Scheduler/Broker brok frame names to human-readable operator badges & categories. */
export function classifyBrokEvent(rawType: string): BrokTypeMeta {
  const normalized = rawType.trim().toLowerCase();
  switch (normalized) {
    case 'update_service_status':
    case 'service_status':
    case 'initial_service_status':
    case 'service_check_result':
      return { label: phrase('Service Check'), category: 'check', rawType };
    case 'update_host_status':
    case 'host_status':
    case 'initial_host_status':
    case 'host_check_result':
      return { label: phrase('Host Check'), category: 'check', rawType };
    case 'perfdata':
      return { label: phrase('Perfdata'), category: 'check', rawType };
    case 'notification':
    case 'notification_sent':
    case 'alert':
      return { label: phrase('Alert'), category: 'alert', rawType };
    case 'state_change':
    case 'state_history':
    case 'host_state_change':
    case 'service_state_change':
    case 'problem_detected':
    case 'problem_resolved':
      return { label: phrase('State Change'), category: 'state_change', rawType };
    case 'acknowledgement':
    case 'acknowledge':
    case 'remove_acknowledgement':
      return { label: phrase('Acknowledgement'), category: 'state_change', rawType };
    case 'downtime':
    case 'contact_downtime':
    case 'downtime_start':
    case 'downtime_end':
    case 'schedule_downtime':
      return { label: phrase('Downtime'), category: 'system', rawType };
    case 'comment':
    case 'comment_delete':
    case 'add_comment':
      return { label: phrase('Comment'), category: 'system', rawType };
    case 'daemon_status':
    case 'program_status':
      return { label: phrase('Daemon Status'), category: 'system', rawType };
    case 'config_snapshot':
      return { label: phrase('Config Sync'), category: 'system', rawType };
    case 'initial_sync':
      return { label: phrase('Initial Sync'), category: 'system', rawType };
    default:
      return { label: humanizeBrokType(rawType), category: 'system', rawType };
  }
}

/** Whether a stream brok event matches the active LiveBrokStreamPanel kind filter chip. */
export function matchesBrokStreamFilter(
  ev: Pick<StreamEvent, 'type'>,
  filter: BrokStreamFilter,
): boolean {
  if (filter === 'all') return true;
  const { category } = classifyBrokEvent(ev.type);
  switch (filter) {
    case 'checks':
      return category === 'check';
    case 'state_changes':
      return category === 'state_change';
    case 'alerts':
      return category === 'alert';
    default:
      return assertNever(filter, 'BrokStreamFilter');
  }
}
