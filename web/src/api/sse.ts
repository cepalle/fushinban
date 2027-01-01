// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useSyncExternalStore } from 'react';
import {
  notifyManager,
  useQueryClient,
  type InfiniteData,
  type QueryClient,
} from '@tanstack/react-query';
import { z } from 'zod';
import { assertNever } from '../utils/assertNever';
import { ApiError, api, clearSession } from './client';
import { PerfMetricSchema } from './schemas';
import {
  computeBackoffMs,
  createInitialSseModel,
  updateSseModel,
  type SseEffect,
  type SseModel,
  type SseMsg,
  type SseTimerKind,
  type StreamStatus,
} from './sseMachine';
import type {
  HostStatus,
  PaginatedResponse,
  PerfMetric,
  ServiceStatus,
  StreamEvent,
} from './types';

export { computeBackoffMs, type StreamStatus };

const streamEventFrameSchema = z.object({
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

function parseStreamEventFrame(raw: string): StreamEvent | undefined {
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

function extractMessageFrame(ev: Event): { data: string; lastEventId: string } | undefined {
  if (ev instanceof MessageEvent) {
    const rawData: unknown = ev.data;
    return {
      data: typeof rawData === 'string' ? rawData : '',
      lastEventId: ev.lastEventId,
    };
  }
  return undefined;
}

function isInfinitePaginated<T>(value: unknown): value is InfiniteData<PaginatedResponse<T>> {
  return isRecord(value) && Array.isArray(value.pages) && Array.isArray(value.pageParams);
}

interface TransitionFields {
  state?: number;
  state_type?: number;
  acknowledged?: boolean;
  in_downtime?: boolean;
  is_problem?: boolean;
  is_impact?: boolean;
  flapping?: boolean;
}

function readTransitionFields(value: unknown): TransitionFields | undefined {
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

function hasTransition(prev: TransitionFields, patch: TransitionFields): boolean {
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

function extractHostStatusPatch(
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

function extractServiceStatusPatch(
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

function extractItems<T>(
  val: PaginatedResponse<T> | InfiniteData<PaginatedResponse<T>> | T[] | undefined,
): T[] {
  if (val === undefined) return [];
  if (Array.isArray(val)) return val;
  if (isInfinitePaginated<T>(val)) {
    return val.pages.flatMap((page) => (Array.isArray(page.items) ? page.items : []));
  }
  return Array.isArray(val.items) ? val.items : [];
}

function patchCollectionCache<T>(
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

function isTimestampTransition(data: Record<string, unknown>): boolean {
  if (data.transitioned === false) return false;
  const lastCheck = typeof data.last_check === 'string' ? data.last_check : '';
  if (lastCheck.length === 0) return false;
  return (
    data.last_state_change === lastCheck ||
    data.last_hard_state_change === lastCheck ||
    data.problem_started_at === lastCheck
  );
}

function patchStatusCache<T extends TransitionFields>(
  queryClient: QueryClient,
  opts: {
    listKey: 'hosts' | 'services';
    detailKey: string[];
    detailField: 'host' | 'service';
    matches: (item: T) => boolean;
    patch: Partial<T>;
  },
): { transitioned: boolean; foundInCache: boolean } {
  let transitioned = false;
  let foundInAnyList = false;

  for (const [, val] of queryClient.getQueriesData<
    PaginatedResponse<T> | InfiniteData<PaginatedResponse<T>> | T[]
  >({ queryKey: [opts.listKey] })) {
    const items = extractItems(val);
    const existing = items.find(opts.matches);
    if (existing !== undefined) {
      foundInAnyList = true;
      if (hasTransition(existing, opts.patch)) {
        transitioned = true;
      }
    }
  }

  const detailCached = queryClient.getQueryData(opts.detailKey);
  const existingDetail = isRecord(detailCached)
    ? readTransitionFields(detailCached[opts.detailField])
    : undefined;
  if (existingDetail !== undefined && hasTransition(existingDetail, opts.patch)) {
    transitioned = true;
  }

  queryClient.setQueriesData<
    PaginatedResponse<T> | InfiniteData<PaginatedResponse<T>> | T[]
  >({ queryKey: [opts.listKey] }, (old) => patchCollectionCache(old, opts.matches, opts.patch));

  queryClient.setQueryData<Record<string, unknown>>(opts.detailKey, (old) => {
    if (!isRecord(old)) return old;
    const cur = old[opts.detailField];
    if (!isRecord(cur)) return old;
    return { ...old, [opts.detailField]: { ...cur, ...opts.patch } };
  });

  return {
    transitioned,
    foundInCache: foundInAnyList || existingDetail !== undefined,
  };
}

function getEventData(event: StreamEvent): Record<string, unknown> {
  const raw: unknown = event.data;
  return isRecord(raw) ? raw : {};
}

const ENTERPRISE_TRANSITION_KEYS: readonly string[][] = [
  ['weather'],
  ['event-console'],
  ['portal-weather'],
  ['portal-problems'],
  ['portal-events'],
  ['portal-sla'],
];

/**
 * Applies targeted in-place TanStack Query cache updates for host_status & service_status
 * frames and reports aggregate query keys that should be coalesced via trailing debounce.
 * State/ack/downtime transitions also coalesce-invalidate filtered list, history, graph,
 * enterprise weather/event-console, and portal views.
 */
export function patchCacheFromStreamEvent(
  queryClient: QueryClient,
  event: StreamEvent,
): string[][] {
  const data = getEventData(event);
  switch (event.type) {
    case 'host_status': {
      const hostName = typeof data.name === 'string' ? data.name : '';
      const longChanged = event.long_output_changed === true;
      const omitEmptyLongOutput =
        longChanged ||
        (event.long_output_sha256 !== undefined && event.long_output_sha256.length > 0);
      let transitioned = data.transitioned === true;

      if (hostName.length > 0) {
        const patch = extractHostStatusPatch(data, omitEmptyLongOutput);
        const res = patchStatusCache<HostStatus>(queryClient, {
          listKey: 'hosts',
          detailKey: ['host', hostName],
          detailField: 'host',
          matches: (h) => h.name === hostName,
          patch,
        });
        if (res.transitioned || (!res.foundInCache && isTimestampTransition(data))) {
          transitioned = true;
        }
      }
      const keys: string[][] = transitioned
        ? [
            ['overview'],
            ['problems'],
            ['hosts'],
            ['history'],
            ['impact-graph'],
            ...ENTERPRISE_TRANSITION_KEYS.map((k) => [...k]),
          ]
        : [];
      if (longChanged && hostName.length > 0) {
        keys.push(['host', hostName]);
      }
      return keys;
    }

    case 'service_status': {
      const hostName = typeof data.host_name === 'string' ? data.host_name : '';
      const desc = typeof data.description === 'string' ? data.description : '';
      const longChanged = event.long_output_changed === true;
      const omitEmptyLongOutput =
        longChanged ||
        (event.long_output_sha256 !== undefined && event.long_output_sha256.length > 0);
      let transitioned = data.transitioned === true;

      if (hostName.length > 0 && desc.length > 0) {
        const patch = extractServiceStatusPatch(data, omitEmptyLongOutput);
        const res = patchStatusCache<ServiceStatus>(queryClient, {
          listKey: 'services',
          detailKey: ['service', hostName, desc],
          detailField: 'service',
          matches: (s) => s.host_name === hostName && s.description === desc,
          patch,
        });

        const hostDetailCached = queryClient.getQueryData<
          { services?: ServiceStatus[] } & Record<string, unknown>
        >(['host', hostName]);
        const existingHostSvc =
          hostDetailCached !== undefined && Array.isArray(hostDetailCached.services)
            ? hostDetailCached.services.find((s) => s.description === desc)
            : undefined;
        const foundInCache = res.foundInCache || existingHostSvc !== undefined;

        if (
          res.transitioned ||
          (existingHostSvc !== undefined && hasTransition(existingHostSvc, patch)) ||
          (!foundInCache && isTimestampTransition(data))
        ) {
          transitioned = true;
        }

        queryClient.setQueryData<{ services?: ServiceStatus[] } & Record<string, unknown>>(
          ['host', hostName],
          (old) => {
            if (old === undefined || !Array.isArray(old.services)) return old;
            if (old.services.findIndex((s) => s.description === desc) === -1) return old;
            return {
              ...old,
              services: old.services.map((s) =>
                s.description === desc ? { ...s, ...patch } : s,
              ),
            };
          },
        );
      }
      const keys: string[][] = transitioned
        ? [
            ['overview'],
            ['problems'],
            ['services'],
            ['history'],
            ['impact-graph'],
            ...ENTERPRISE_TRANSITION_KEYS.map((k) => [...k]),
          ]
        : [];
      if (longChanged && hostName.length > 0 && desc.length > 0) {
        keys.push(['service', hostName, desc]);
      }
      return keys;
    }

    case 'state_history':
      return [
        ['overview'],
        ['problems'],
        ['history'],
        ...ENTERPRISE_TRANSITION_KEYS.map((k) => [...k]),
      ];

    case 'notification':
      return [['history'], ['event-console'], ['portal-events']];

    case 'perfdata':
      return [['perfdata'], ['portal-perfdata-batch']];

    case 'downtime':
    case 'acknowledgement': {
      const keys: string[][] = [
        [event.type === 'downtime' ? 'downtimes' : 'acknowledgements'],
        ['overview'],
        ['problems'],
        ['hosts'],
        ['services'],
        ['history'],
        ...ENTERPRISE_TRANSITION_KEYS.map((k) => [...k]),
      ];
      const hostName = typeof data.host_name === 'string' ? data.host_name : '';
      const svcDesc = typeof data.service_desc === 'string' ? data.service_desc : '';
      if (hostName.length > 0) {
        keys.push(['host', hostName]);
        if (svcDesc.length > 0) {
          keys.push(['service', hostName, svcDesc]);
        }
      } else {
        keys.push(['host'], ['service']);
      }
      return keys;
    }

    case 'comment':
    case 'comment_delete': {
      const keys: string[][] = [['comments'], ['overview'], ['problems'], ['history']];
      const hostName = typeof data.host_name === 'string' ? data.host_name : '';
      const svcDesc = typeof data.service_desc === 'string' ? data.service_desc : '';
      if (hostName.length > 0) {
        keys.push(['host', hostName]);
        if (svcDesc.length > 0) {
          keys.push(['service', hostName, svcDesc]);
        }
      } else {
        // BrokCommentDelete carries only comment ID; refresh any mounted detail view.
        keys.push(['host'], ['service']);
      }
      return keys;
    }

    case 'contact_downtime':
      return [['contact-downtimes']];

    case 'daemon_status':
      return [['overview'], ['topology']];

    case 'config_snapshot':
      return [['config'], ['topology'], ['impact-graph'], ['weather'], ['portal-weather']];

    case 'initial_sync':
      // The whole state of a Scheduler, sent after a configuration change. It stands for the events
      // that were waiting, such as a downtime just scheduled: they do not come on their own.
      return [
        ['overview'],
        ['problems'],
        ['hosts'],
        ['host'],
        ['services'],
        ['service'],
        ['history'],
        ['impact-graph'],
        ['downtimes'],
        ['comments'],
        ['acknowledgements'],
        ['contact-downtimes'],
        ['weather'],
        ['event-console'],
        ['portal-weather'],
        ['portal-problems'],
        ['portal-events'],
        ['portal-perfdata-batch'],
        ['portal-sla'],
      ];

    default:
      return [];
  }
}

type Listener = () => void;

class LiveStreamStore {
  private model: SseModel = createInitialSseModel();
  private eventsSnapshot: StreamEvent[] = [];
  private statusListeners = new Set<Listener>();
  private eventListeners = new Set<Listener>();

  private source: EventSource | null = null;
  private timers: Record<SseTimerKind, ReturnType<typeof setTimeout> | null> = {
    batch: null,
    debounce: null,
    max_wait: null,
    resync: null,
    reconnect: null,
  };
  private queryClient: QueryClient | null = null;

  getStatus = (): StreamStatus => this.model.status;
  getEvents = (): StreamEvent[] => this.eventsSnapshot;
  getLastEventId = (): string => this.model.lastEventId;

  subscribeStatus = (listener: Listener): (() => void) => {
    this.statusListeners.add(listener);
    return () => {
      this.statusListeners.delete(listener);
    };
  };

  subscribeEvents = (listener: Listener): (() => void) => {
    this.eventListeners.add(listener);
    return () => {
      this.eventListeners.delete(listener);
    };
  };

  private dispatch(msg: SseMsg): void {
    const prevEvents = this.model.events;
    const { model, effects } = updateSseModel(this.model, msg);
    this.model = model;
    if (model.events !== prevEvents) {
      this.eventsSnapshot = [...model.events];
    }
    this.executeEffects(effects);
  }

  private executeEffects(effects: readonly SseEffect[]): void {
    for (const effect of effects) {
      switch (effect.type) {
        case 'request_ticket':
          this.runTicketRequest(effect.epoch);
          break;
        case 'open_source':
          this.openEventSource(effect.epoch, effect.url);
          break;
        case 'close_source':
          this.closeSource();
          break;
        case 'check_session':
          this.runSessionCheck(effect.epoch);
          break;
        case 'schedule_timer':
          this.scheduleTimer(effect.timer, effect.delayMs);
          break;
        case 'cancel_timer':
          this.cancelTimer(effect.timer);
          break;
        case 'clear_all_timers':
          this.clearAllTimers();
          break;
        case 'apply_stream_batch':
          this.applyStreamBatch(effect.events);
          break;
        case 'invalidate_queries':
          this.invalidateQueries(effect.queryKeys);
          break;
        case 'handle_unauthorized':
          clearSession();
          window.dispatchEvent(new Event('fushinban:unauthorized'));
          break;
        case 'notify_status':
          for (const listener of this.statusListeners) {
            listener();
          }
          break;
        case 'notify_events':
          for (const listener of this.eventListeners) {
            listener();
          }
          break;
        default:
          assertNever(effect, 'LiveStreamStore.executeEffects');
      }
    }
  }

  private scheduleTimer(timer: SseTimerKind, delayMs: number): void {
    this.cancelTimer(timer);
    this.timers[timer] = setTimeout(() => {
      this.timers[timer] = null;
      this.dispatchTimerFired(timer);
    }, delayMs);
  }

  private cancelTimer(timer: SseTimerKind): void {
    const existing = this.timers[timer];
    if (existing !== null) {
      clearTimeout(existing);
      this.timers[timer] = null;
    }
  }

  private clearAllTimers(): void {
    this.cancelTimer('batch');
    this.cancelTimer('debounce');
    this.cancelTimer('max_wait');
    this.cancelTimer('resync');
    this.cancelTimer('reconnect');
  }

  private dispatchTimerFired(timer: SseTimerKind): void {
    switch (timer) {
      case 'batch':
        this.dispatch({ type: 'batch_timer_fired' });
        break;
      case 'debounce':
        this.dispatch({ type: 'debounce_timer_fired' });
        break;
      case 'max_wait':
        this.dispatch({ type: 'max_wait_timer_fired' });
        break;
      case 'resync':
        this.dispatch({ type: 'resync_timer_fired' });
        break;
      case 'reconnect':
        this.dispatch({
          type: 'reconnect_timer_fired',
          eventSourceSupported: typeof EventSource !== 'undefined',
        });
        break;
      default:
        assertNever(timer, 'LiveStreamStore.dispatchTimerFired');
    }
  }

  private closeSource(): void {
    if (this.source !== null) {
      this.source.close();
      this.source = null;
    }
  }

  private runTicketRequest(epoch: number): void {
    void api
      .createStreamTicket()
      .then((ticketRes) => {
        this.dispatch({
          type: 'ticket_succeeded',
          epoch,
          ticket: ticketRes.ticket,
        });
      })
      .catch((err: unknown) => {
        if (err instanceof ApiError && err.status === 401) {
          this.dispatch({ type: 'ticket_unauthorized', epoch });
          return;
        }
        if (
          err instanceof ApiError &&
          (err.status === 404 || err.status === 405 || err.status === 501)
        ) {
          this.dispatch({ type: 'ticket_fallback_cookie', epoch });
          return;
        }
        this.dispatch({ type: 'ticket_failed', epoch });
      });
  }

  private runSessionCheck(epoch: number): void {
    void api
      .session()
      .then((res) => {
        if (!res.authenticated) {
          this.dispatch({ type: 'session_check_unauthorized', epoch });
          return;
        }
        this.dispatch({ type: 'session_check_authenticated', epoch });
      })
      .catch((err: unknown) => {
        if (err instanceof ApiError && err.status === 401) {
          this.dispatch({ type: 'session_check_unauthorized', epoch });
          return;
        }
        this.dispatch({ type: 'session_check_failed', epoch });
      });
  }

  private openEventSource(epoch: number, url: string): void {
    this.closeSource();
    if (typeof EventSource === 'undefined') {
      return;
    }

    const source = new EventSource(url, { withCredentials: true });
    this.source = source;

    source.addEventListener('connected', () => {
      if (this.source !== source) return;
      this.dispatch({ type: 'source_connected', epoch });
    });

    source.addEventListener('update', (rawEv) => {
      if (this.source !== source) return;
      const frame = extractMessageFrame(rawEv);
      // Skip Zod frame parsing during a pending resync circuit-breaker cooldown;
      // RESYNC_QUERY_KEYS will refresh all active views once the jittered timer fires.
      const event =
        frame !== undefined && !this.model.resyncTimerActive
          ? parseStreamEventFrame(frame.data)
          : undefined;
      this.dispatch({
        type: 'source_update',
        epoch,
        event,
        lastEventId: frame?.lastEventId,
      });
    });

    source.addEventListener('resync', () => {
      if (this.source !== source) return;
      this.dispatch({ type: 'source_resync', epoch });
    });

    source.addEventListener('session_expired', () => {
      if (this.source !== source) return;
      this.dispatch({ type: 'source_session_expired', epoch });
    });

    source.onerror = () => {
      if (this.source !== source) return;
      this.dispatch({ type: 'source_error', epoch });
    };
  }

  private applyStreamBatch(events: readonly StreamEvent[]): void {
    const qc = this.queryClient;
    if (qc === null) return;
    const keysToCoalesce: string[][] = [];
    notifyManager.batch(() => {
      for (const ev of events) {
        const ks = patchCacheFromStreamEvent(qc, ev);
        if (ks.length > 0) {
          keysToCoalesce.push(...ks);
        }
      }
    });
    if (keysToCoalesce.length > 0) {
      this.dispatch({ type: 'invalidation_keys_queued', keys: keysToCoalesce });
    }
  }

  private invalidateQueries(queryKeys: readonly (readonly string[])[]): void {
    const qc = this.queryClient;
    if (qc === null) return;
    for (const queryKey of queryKeys) {
      void qc.invalidateQueries({ queryKey, refetchType: 'active' });
    }
  }

  /** @internal Schedules a coalesced reconnect via the SSE state machine. */
  scheduleReconnect(): void {
    this.dispatch({ type: 'reconnect_requested' });
  }

  start(queryClient: QueryClient): void {
    this.queryClient = queryClient;
    this.dispatch({
      type: 'start',
      eventSourceSupported: typeof EventSource !== 'undefined',
    });
  }

  stop(): void {
    this.dispatch({ type: 'stop' });
  }

  resetForTests(): void {
    this.queryClient = null;
    this.dispatch({ type: 'reset' });
  }
}

export const liveStreamStore = new LiveStreamStore();

/**
 * Starts the singleton external SSE connection while enabled, without triggering React state
 * updates in the calling component (eliminating AppShell full-tree re-renders).
 */
export function useLiveStream(enabled: boolean): void {
  const queryClient = useQueryClient();
  useEffect(() => {
    if (!enabled) return;
    liveStreamStore.start(queryClient);
    return () => {
      liveStreamStore.stop();
    };
  }, [enabled, queryClient]);
}

/**
 * Subscribes strictly to SSE connection status changes via useSyncExternalStore.
 */
export function useStreamStatus(): StreamStatus {
  return useSyncExternalStore(liveStreamStore.subscribeStatus, liveStreamStore.getStatus);
}

/**
 * Subscribes strictly to the bounded live brok event ring via useSyncExternalStore.
 * Use only inside the Live Brok Stream widget so incoming events never re-render the app shell.
 */
export function useStreamEvents(): StreamEvent[] {
  return useSyncExternalStore(liveStreamStore.subscribeEvents, liveStreamStore.getEvents);
}

/**
 * Disables redundant polling while SSE is live (or uses an optional gentler live interval)
 * and falls back to polling (default 15s) when the live stream is disconnected or reconnecting.
 */
export function useFallbackRefetchInterval(
  fallbackMs = 15_000,
  liveMs: number | false = false,
): number | false {
  const status = useStreamStatus();
  return status === 'live' ? liveMs : fallbackMs;
}
