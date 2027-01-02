// SPDX-License-Identifier: AGPL-3.0-or-later

import type { InfiniteData } from '@tanstack/react-query';
import { z } from 'zod';
import { AGGREGATE_QUERY_KEYS, queryKeys } from './queryKeys';
import { PerfMetricSchema } from './schemas';
import { RESYNC_QUERY_KEYS } from './sseMachine';
import type {
  HostStatus,
  PaginatedResponse,
  PerfMetric,
  ServiceStatus,
  StreamEvent,
} from './types';

export const streamEventFrameSchema = z.object({
  type: z.string().min(1),
  source: z.string().optional().default(''),
  timestamp: z.string().optional().default(''),
  data: z.record(z.string(), z.unknown()).nullable().optional(),
  long_output_sha256: z.string().optional(),
  long_output_changed: z.boolean().optional(),
});

const perfMetricArraySchema = z.array(PerfMetricSchema);

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function isStringArray(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((item) => typeof item === 'string');
}

function isNumberArray(value: unknown): value is number[] {
  return Array.isArray(value) && value.every((item) => typeof item === 'number');
}

function isStringRecord(value: unknown): value is Record<string, string> {
  if (!isRecord(value)) return false;
  return Object.values(value).every((v) => typeof v === 'string');
}

function isNullableString(value: unknown): value is string | null {
  return typeof value === 'string' || value === null;
}

function parseHostState(value: unknown): HostStatus['state'] | undefined {
  if (value === 0 || value === 1 || value === 2 || value === 3) {
    return value;
  }
  return undefined;
}

function parseServiceState(value: unknown): ServiceStatus['state'] | undefined {
  if (value === 0 || value === 1 || value === 2 || value === 3 || value === 4) {
    return value;
  }
  return undefined;
}

function parseStateType(value: unknown): HostStatus['state_type'] | undefined {
  if (value === 0 || value === 1) {
    return value;
  }
  return undefined;
}

function parsePerfdataArray(value: unknown): PerfMetric[] | undefined {
  const parsed = perfMetricArraySchema.safeParse(value);
  return parsed.success ? parsed.data : undefined;
}

export function parseStreamEventFrame(raw: string): StreamEvent | undefined {
  let decoded: unknown;
  try {
    decoded = JSON.parse(raw);
  } catch {
    return undefined;
  }
  const parsed = streamEventFrameSchema.safeParse(decoded);
  if (!parsed.success) {
    return undefined;
  }
  const { type, source, timestamp, data, long_output_sha256, long_output_changed } = parsed.data;
  const event: StreamEvent = {
    type,
    source,
    timestamp,
    data: data ?? {},
  };
  if (long_output_sha256 !== undefined) {
    event.long_output_sha256 = long_output_sha256;
  }
  if (long_output_changed !== undefined) {
    event.long_output_changed = long_output_changed;
  }
  return event;
}

export function getEventData(event: StreamEvent): Record<string, unknown> {
  const raw: unknown = event.data;
  return isRecord(raw) ? raw : {};
}

export function shouldOmitEmptyLongOutput(event: StreamEvent): boolean {
  return (
    event.long_output_changed === true ||
    (event.long_output_sha256 !== undefined && event.long_output_sha256.length > 0)
  );
}

export function isInfinitePaginated<T>(
  value: unknown,
): value is InfiniteData<PaginatedResponse<T>> {
  return isRecord(value) && Array.isArray(value.pages) && Array.isArray(value.pageParams);
}

export interface TransitionFields {
  state?: number;
  state_type?: number;
  acknowledged?: boolean;
  in_downtime?: boolean;
  is_problem?: boolean;
  is_impact?: boolean;
  flapping?: boolean;
}

export function readTransitionFields(value: unknown): TransitionFields | undefined {
  if (!isRecord(value)) return undefined;
  return {
    state: typeof value.state === 'number' ? value.state : undefined,
    state_type: typeof value.state_type === 'number' ? value.state_type : undefined,
    acknowledged: typeof value.acknowledged === 'boolean' ? value.acknowledged : undefined,
    in_downtime: typeof value.in_downtime === 'boolean' ? value.in_downtime : undefined,
    is_problem: typeof value.is_problem === 'boolean' ? value.is_problem : undefined,
    is_impact: typeof value.is_impact === 'boolean' ? value.is_impact : undefined,
    flapping: typeof value.flapping === 'boolean' ? value.flapping : undefined,
  };
}

export function hasTransition(prev: TransitionFields, patch: TransitionFields): boolean {
  return (
    (patch.state !== undefined && patch.state !== prev.state) ||
    (patch.state_type !== undefined && patch.state_type !== prev.state_type) ||
    (patch.acknowledged !== undefined && patch.acknowledged !== prev.acknowledged) ||
    (patch.in_downtime !== undefined && patch.in_downtime !== prev.in_downtime) ||
    (patch.is_problem !== undefined && patch.is_problem !== prev.is_problem) ||
    (patch.is_impact !== undefined && patch.is_impact !== prev.is_impact) ||
    (patch.flapping !== undefined && patch.flapping !== prev.flapping)
  );
}

export function isTimestampTransition(data: Record<string, unknown>): boolean {
  if (data.transitioned === false) return false;
  const lastCheck = typeof data.last_check === 'string' ? data.last_check : '';
  if (lastCheck.length === 0) return false;
  return (
    data.last_state_change === lastCheck ||
    data.last_hard_state_change === lastCheck ||
    data.problem_started_at === lastCheck
  );
}

type SharedStatusFields = Pick<
  HostStatus,
  | 'realm'
  | 'state_type'
  | 'attempt'
  | 'max_attempts'
  | 'output'
  | 'long_output'
  | 'perfdata'
  | 'perfdata_raw'
  | 'latency_ms'
  | 'execution_time_ms'
  | 'last_check'
  | 'next_check'
  | 'last_state_change'
  | 'last_hard_state_change'
  | 'last_notification'
  | 'notification_number'
  | 'problem_started_at'
  | 'flapping'
  | 'percent_state_change'
  | 'state_history'
  | 'acknowledged'
  | 'in_downtime'
  | 'downtime_depth'
  | 'active_checks_enabled'
  | 'passive_checks_enabled'
  | 'notifications_enabled'
  | 'business_impact'
  | 'effective_business_impact'
  | 'is_problem'
  | 'is_impact'
  | 'source_problems'
  | 'impacts'
  | 'check_command'
  | 'event_handler'
  | 'event_handler_enabled'
  | 'active_modulations'
  | 'notes'
  | 'notes_url'
  | 'action_url'
  | 'icon_image'
  | 'icon_image_alt'
  | 'coords_2d'
  | 'scheduler_name'
  | 'custom_vars'
  | 'updated_at'
>;

function assignSharedStatusFields(
  target: Partial<SharedStatusFields>,
  data: Record<string, unknown>,
  omitEmptyLongOutput: boolean,
): void {
  if (typeof data.realm === 'string') target.realm = data.realm;
  const stateType = parseStateType(data.state_type);
  if (stateType !== undefined) target.state_type = stateType;
  if (typeof data.attempt === 'number') target.attempt = data.attempt;
  if (typeof data.max_attempts === 'number') target.max_attempts = data.max_attempts;
  if (typeof data.output === 'string') target.output = data.output;
  if (typeof data.long_output === 'string' && !(omitEmptyLongOutput && data.long_output === '')) {
    target.long_output = data.long_output;
  }
  const perfdata = parsePerfdataArray(data.perfdata);
  if (perfdata !== undefined) target.perfdata = perfdata;
  if (typeof data.perfdata_raw === 'string') target.perfdata_raw = data.perfdata_raw;
  if (typeof data.latency_ms === 'number') target.latency_ms = data.latency_ms;
  if (typeof data.execution_time_ms === 'number') target.execution_time_ms = data.execution_time_ms;
  if (isNullableString(data.last_check)) target.last_check = data.last_check;
  if (isNullableString(data.next_check)) target.next_check = data.next_check;
  if (isNullableString(data.last_state_change)) target.last_state_change = data.last_state_change;
  if (isNullableString(data.last_hard_state_change)) {
    target.last_hard_state_change = data.last_hard_state_change;
  }
  if (isNullableString(data.last_notification)) target.last_notification = data.last_notification;
  if (typeof data.notification_number === 'number') {
    target.notification_number = data.notification_number;
  }
  if (isNullableString(data.problem_started_at)) {
    target.problem_started_at = data.problem_started_at;
  }
  if (typeof data.flapping === 'boolean') target.flapping = data.flapping;
  if (typeof data.percent_state_change === 'number') {
    target.percent_state_change = data.percent_state_change;
  }
  if (isNumberArray(data.state_history)) target.state_history = data.state_history;
  if (typeof data.acknowledged === 'boolean') target.acknowledged = data.acknowledged;
  if (typeof data.in_downtime === 'boolean') target.in_downtime = data.in_downtime;
  if (typeof data.downtime_depth === 'number') target.downtime_depth = data.downtime_depth;
  if (typeof data.active_checks_enabled === 'boolean') {
    target.active_checks_enabled = data.active_checks_enabled;
  }
  if (typeof data.passive_checks_enabled === 'boolean') {
    target.passive_checks_enabled = data.passive_checks_enabled;
  }
  if (typeof data.notifications_enabled === 'boolean') {
    target.notifications_enabled = data.notifications_enabled;
  }
  if (typeof data.business_impact === 'number') target.business_impact = data.business_impact;
  if (typeof data.effective_business_impact === 'number') {
    target.effective_business_impact = data.effective_business_impact;
  }
  if (typeof data.is_problem === 'boolean') target.is_problem = data.is_problem;
  if (typeof data.is_impact === 'boolean') target.is_impact = data.is_impact;
  if (isStringArray(data.source_problems)) target.source_problems = data.source_problems;
  if (isStringArray(data.impacts)) target.impacts = data.impacts;
  if (typeof data.check_command === 'string') target.check_command = data.check_command;
  if (typeof data.event_handler === 'string') target.event_handler = data.event_handler;
  if (typeof data.event_handler_enabled === 'boolean') {
    target.event_handler_enabled = data.event_handler_enabled;
  }
  if (isStringArray(data.active_modulations)) target.active_modulations = data.active_modulations;
  if (typeof data.notes === 'string') target.notes = data.notes;
  if (typeof data.notes_url === 'string') target.notes_url = data.notes_url;
  if (typeof data.action_url === 'string') target.action_url = data.action_url;
  if (typeof data.icon_image === 'string') target.icon_image = data.icon_image;
  if (typeof data.icon_image_alt === 'string') target.icon_image_alt = data.icon_image_alt;
  if (typeof data.coords_2d === 'string') target.coords_2d = data.coords_2d;
  if (typeof data.scheduler_name === 'string') target.scheduler_name = data.scheduler_name;
  if (isStringRecord(data.custom_vars)) target.custom_vars = data.custom_vars;
  if (typeof data.updated_at === 'string') target.updated_at = data.updated_at;
}

export function extractHostStatusPatch(
  data: Record<string, unknown>,
  omitEmptyLongOutput: boolean,
): Partial<HostStatus> {
  const patch: Partial<HostStatus> = {};
  assignSharedStatusFields(patch, data, omitEmptyLongOutput);
  if (typeof data.name === 'string') patch.name = data.name;
  if (typeof data.alias === 'string') patch.alias = data.alias;
  if (typeof data.address === 'string') patch.address = data.address;
  if (isStringArray(data.host_groups)) patch.host_groups = data.host_groups;
  if (isStringArray(data.parents)) patch.parents = data.parents;
  const state = parseHostState(data.state);
  if (state !== undefined) patch.state = state;
  const lastHardState = parseHostState(data.last_hard_state);
  if (lastHardState !== undefined) patch.last_hard_state = lastHardState;
  return patch;
}

export function extractServiceStatusPatch(
  data: Record<string, unknown>,
  omitEmptyLongOutput: boolean,
): Partial<ServiceStatus> {
  const patch: Partial<ServiceStatus> = {};
  assignSharedStatusFields(patch, data, omitEmptyLongOutput);
  if (typeof data.host_name === 'string') patch.host_name = data.host_name;
  if (typeof data.description === 'string') patch.description = data.description;
  if (typeof data.display_name === 'string') patch.display_name = data.display_name;
  if (isStringArray(data.service_groups)) patch.service_groups = data.service_groups;
  const state = parseServiceState(data.state);
  if (state !== undefined) patch.state = state;
  const lastHardState = parseServiceState(data.last_hard_state);
  if (lastHardState !== undefined) patch.last_hard_state = lastHardState;
  if (typeof data.bp_rule === 'string') patch.bp_rule = data.bp_rule;
  if (typeof data.bp_explanation === 'string') patch.bp_explanation = data.bp_explanation;
  return patch;
}

export function extractItems<T>(
  val: PaginatedResponse<T> | InfiniteData<PaginatedResponse<T>> | T[] | undefined,
): T[] {
  if (val === undefined) return [];
  if (Array.isArray(val)) return val;
  if (isInfinitePaginated<T>(val)) {
    return val.pages.flatMap((page) => (Array.isArray(page.items) ? page.items : []));
  }
  return Array.isArray(val.items) ? val.items : [];
}

export function patchCollectionCache<T>(
  old: PaginatedResponse<T> | InfiniteData<PaginatedResponse<T>> | T[] | undefined,
  matches: (item: T) => boolean,
  patch: Partial<T>,
): PaginatedResponse<T> | InfiniteData<PaginatedResponse<T>> | T[] | undefined {
  if (old === undefined) return old;
  if (Array.isArray(old)) {
    if (old.findIndex(matches) === -1) return old;
    return old.map((item) => (matches(item) ? { ...item, ...patch } : item));
  }
  if (isInfinitePaginated<T>(old)) {
    let anyChanged = false;
    const nextPages: PaginatedResponse<T>[] = [];
    for (const page of old.pages) {
      if (!Array.isArray(page.items) || page.items.findIndex(matches) === -1) {
        nextPages.push(page);
        continue;
      }
      anyChanged = true;
      nextPages.push({
        ...page,
        items: page.items.map((item) => (matches(item) ? { ...item, ...patch } : item)),
      });
    }
    return anyChanged ? { ...old, pages: nextPages } : old;
  }
  if (!Array.isArray(old.items)) return old;
  if (old.items.findIndex(matches) === -1) return old;
  return {
    ...old,
    items: old.items.map((item) => (matches(item) ? { ...item, ...patch } : item)),
  };
}

export function patchDetailRecord<T>(
  old: Record<string, unknown> | undefined,
  detailField: 'host' | 'service',
  patch: Partial<T>,
): Record<string, unknown> | undefined {
  if (!isRecord(old)) return old;
  const cur = old[detailField];
  if (!isRecord(cur)) return old;
  return { ...old, [detailField]: { ...cur, ...patch } };
}

export function patchHostDetailServices(
  old: ({ services?: ServiceStatus[] } & Record<string, unknown>) | undefined,
  desc: string,
  patch: Partial<ServiceStatus>,
): ({ services?: ServiceStatus[] } & Record<string, unknown>) | undefined {
  if (old === undefined || !Array.isArray(old.services)) return old;
  if (old.services.findIndex((s) => s.description === desc) === -1) return old;
  return {
    ...old,
    services: old.services.map((s) => (s.description === desc ? { ...s, ...patch } : s)),
  };
}

export const ENTERPRISE_TRANSITION_KEYS: readonly (readonly string[])[] = [
  ...AGGREGATE_QUERY_KEYS,
  queryKeys.eventConsole,
  queryKeys.portalWeather,
  queryKeys.portalProblems,
  queryKeys.portalEvents,
  queryKeys.portalSla,
];

export interface ComputeInvalidationKeysOptions {
  readonly transitioned?: boolean;
  readonly foundInCache?: boolean;
}

/**
 * Pure query-key router for SSE frames, consuming centralized `queryKeys` and keeping
 * `initial_sync` permanently aligned with `RESYNC_QUERY_KEYS`.
 */
export function computeInvalidationKeys(
  event: StreamEvent,
  opts?: ComputeInvalidationKeysOptions,
): string[][] {
  const data = getEventData(event);
  switch (event.type) {
    case 'host_status': {
      const hostName = typeof data.name === 'string' ? data.name : '';
      const longChanged = event.long_output_changed === true;
      const foundInCache = opts?.foundInCache ?? false;
      const transitioned =
        data.transitioned === true ||
        opts?.transitioned === true ||
        (hostName.length > 0 && !foundInCache && isTimestampTransition(data));

      const keys: string[][] = transitioned
        ? [
            [...queryKeys.overview],
            [...queryKeys.problems],
            [...queryKeys.hosts],
            [...queryKeys.history],
            [...queryKeys.impactGraph],
            ...ENTERPRISE_TRANSITION_KEYS.map((k) => [...k]),
          ]
        : [];
      if (longChanged && hostName.length > 0) {
        keys.push([...queryKeys.host(hostName)]);
      }
      return keys;
    }

    case 'service_status': {
      const hostName = typeof data.host_name === 'string' ? data.host_name : '';
      const desc = typeof data.description === 'string' ? data.description : '';
      const longChanged = event.long_output_changed === true;
      const foundInCache = opts?.foundInCache ?? false;
      const transitioned =
        data.transitioned === true ||
        opts?.transitioned === true ||
        (hostName.length > 0 && desc.length > 0 && !foundInCache && isTimestampTransition(data));

      const keys: string[][] = transitioned
        ? [
            [...queryKeys.overview],
            [...queryKeys.problems],
            [...queryKeys.services],
            [...queryKeys.history],
            [...queryKeys.impactGraph],
            ...ENTERPRISE_TRANSITION_KEYS.map((k) => [...k]),
          ]
        : [];
      if (longChanged && hostName.length > 0 && desc.length > 0) {
        keys.push([...queryKeys.service(hostName, desc)]);
      }
      return keys;
    }

    case 'state_history':
      return [
        [...queryKeys.overview],
        [...queryKeys.problems],
        [...queryKeys.history],
        ...ENTERPRISE_TRANSITION_KEYS.map((k) => [...k]),
      ];

    case 'notification':
      return [[...queryKeys.history], [...queryKeys.eventConsole], [...queryKeys.portalEvents]];

    case 'perfdata':
      return [[...queryKeys.perfdata()], [...queryKeys.portalPerfdataBatch]];

    case 'downtime':
    case 'acknowledgement': {
      const keys: string[][] = [
        [...(event.type === 'downtime' ? queryKeys.downtimes : queryKeys.acknowledgements)],
        [...queryKeys.overview],
        [...queryKeys.problems],
        [...queryKeys.hosts],
        [...queryKeys.services],
        [...queryKeys.history],
        ...ENTERPRISE_TRANSITION_KEYS.map((k) => [...k]),
      ];
      const hostName = typeof data.host_name === 'string' ? data.host_name : '';
      const svcDesc = typeof data.service_desc === 'string' ? data.service_desc : '';
      if (hostName.length > 0) {
        keys.push([...queryKeys.host(hostName)]);
        if (svcDesc.length > 0) {
          keys.push([...queryKeys.service(hostName, svcDesc)]);
        }
      } else {
        keys.push([...queryKeys.host()], [...queryKeys.service()]);
      }
      return keys;
    }

    case 'comment':
    case 'comment_delete': {
      const keys: string[][] = [
        [...queryKeys.comments],
        [...queryKeys.overview],
        [...queryKeys.problems],
        [...queryKeys.history],
      ];
      const hostName = typeof data.host_name === 'string' ? data.host_name : '';
      const svcDesc = typeof data.service_desc === 'string' ? data.service_desc : '';
      if (hostName.length > 0) {
        keys.push([...queryKeys.host(hostName)]);
        if (svcDesc.length > 0) {
          keys.push([...queryKeys.service(hostName, svcDesc)]);
        }
      } else {
        // BrokCommentDelete carries only comment ID; refresh any mounted detail view.
        keys.push([...queryKeys.host()], [...queryKeys.service()]);
      }
      return keys;
    }

    case 'contact_downtime':
      return [[...queryKeys.contactDowntimes]];

    case 'daemon_status':
      return [[...queryKeys.overview], [...queryKeys.topology]];

    case 'config_snapshot':
      return [
        [...queryKeys.config],
        [...queryKeys.filterValues],
        [...queryKeys.topology],
        [...queryKeys.impactGraph],
        ...AGGREGATE_QUERY_KEYS.map((k) => [...k]),
        [...queryKeys.portalWeather],
      ];

    case 'initial_sync':
      // The whole state of a Scheduler, sent after a configuration change. It stands for the events
      // that were waiting, such as a downtime just scheduled: they do not come on their own.
      return RESYNC_QUERY_KEYS.map((k) => [...k]);

    default:
      return [];
  }
}
