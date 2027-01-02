// SPDX-License-Identifier: AGPL-3.0-or-later

import { assertNever } from '../utils/assertNever';
import { AGGREGATE_QUERY_KEYS, queryKeys } from './queryKeys';
import type { StreamEvent } from './types';

export type StreamStatus =
  | 'connecting'
  | 'live'
  | 'reconnecting'
  | 'disconnected'
  | 'unauthorized';

export type SseTimerKind =
  | 'batch'
  | 'debounce'
  | 'max_wait'
  | 'resync'
  | 'aggregates'
  | 'reconnect'
  | 'silence';

export const MAX_RECENT_EVENTS = 40;
export const MAX_PENDING_UPDATES = 500;
export const UPDATE_BATCH_MS = 150;
export const COALESCE_DEBOUNCE_MS = 500;
export const COALESCE_MAX_WAIT_MS = 2000;
export const RESYNC_JITTER_MIN_MS = 100;
export const RESYNC_JITTER_MAX_MS = 500;
/**
 * The Broker sends a heartbeat every 15 seconds. After three missed ones the connection is dead,
 * even if the browser reports no error: a proxy, or a network that dropped, can keep it open.
 */
export const SILENCE_TIMEOUT_MS = 45_000;
export const BASE_BACKOFF_MS = 1000;
export const MAX_BACKOFF_MS = 30_000;

export const RESYNC_QUERY_KEYS: readonly (readonly string[])[] = [
  queryKeys.overview,
  queryKeys.problems,
  queryKeys.hosts,
  queryKeys.host(),
  queryKeys.services,
  queryKeys.service(),
  queryKeys.history,
  queryKeys.impactGraph,
  queryKeys.topology,
  queryKeys.downtimes,
  queryKeys.comments,
  queryKeys.acknowledgements,
  queryKeys.contactDowntimes,
  queryKeys.config,
  queryKeys.filterValues,
  queryKeys.perfdata(),
  ...AGGREGATE_QUERY_KEYS,
  queryKeys.eventConsole,
  queryKeys.portalProblems,
  queryKeys.portalEvents,
  queryKeys.portalPerfdataBatch,
  queryKeys.portalSla,
  queryKeys.globalSearchHosts,
  queryKeys.globalSearchServices,
];

export interface PendingUpdateNode {
  readonly event: StreamEvent;
  readonly prev: PendingUpdateNode | null;
}

/**
 * Persistent O(1)-append queue for buffered SSE burst frames, avoiding O(N^2)
 * array copying across hot 150ms coalescing windows while preserving strict immutability.
 */
export interface PendingUpdateQueue {
  readonly length: number;
  readonly tail: PendingUpdateNode | null;
}

const EMPTY_PENDING_UPDATES: PendingUpdateQueue = {
  length: 0,
  tail: null,
};

function appendPendingUpdate(
  queue: PendingUpdateQueue,
  event: StreamEvent,
): PendingUpdateQueue {
  return {
    length: queue.length + 1,
    tail: { event, prev: queue.tail },
  };
}

function materializePendingUpdates(queue: PendingUpdateQueue): StreamEvent[] {
  if (queue.length === 0) return [];
  const out = new Array<StreamEvent>(queue.length);
  let idx = queue.length - 1;
  let node = queue.tail;
  while (node !== null && idx >= 0) {
    out[idx] = node.event;
    node = node.prev;
    idx -= 1;
  }
  return out;
}

export interface SseModel {
  readonly status: StreamStatus;
  readonly closed: boolean;
  readonly activeSubscribers: number;
  readonly connectEpoch: number;
  readonly attempt: number;
  readonly lastEventId: string;
  readonly usingCookieFallback: boolean;
  readonly events: readonly StreamEvent[];
  readonly pendingUpdates: PendingUpdateQueue;
  readonly pendingInvalidationKeys: ReadonlyMap<string, readonly string[]>;
  readonly batchTimerActive: boolean;
  readonly debounceTimerActive: boolean;
  readonly maxWaitTimerActive: boolean;
  readonly resyncTimerActive: boolean;
  readonly reconnectTimerActive: boolean;
  readonly silenceTimerActive: boolean;
}

export type SseMsg =
  | { readonly type: 'start'; readonly eventSourceSupported?: boolean }
  | { readonly type: 'stop' }
  | { readonly type: 'reset' }
  | { readonly type: 'ticket_succeeded'; readonly epoch: number; readonly ticket?: string }
  | { readonly type: 'ticket_unauthorized'; readonly epoch: number }
  | { readonly type: 'ticket_fallback_cookie'; readonly epoch: number }
  | { readonly type: 'ticket_failed'; readonly epoch: number }
  | { readonly type: 'source_connected'; readonly epoch: number }
  | { readonly type: 'source_heartbeat'; readonly epoch: number }
  | {
      readonly type: 'source_update';
      readonly epoch: number;
      readonly event?: StreamEvent;
      readonly lastEventId?: string;
    }
  | { readonly type: 'source_resync'; readonly epoch: number }
  | { readonly type: 'source_session_expired'; readonly epoch: number }
  | { readonly type: 'source_error'; readonly epoch: number }
  | { readonly type: 'session_check_authenticated'; readonly epoch: number }
  | { readonly type: 'session_check_unauthorized'; readonly epoch: number }
  | { readonly type: 'session_check_failed'; readonly epoch: number }
  | { readonly type: 'batch_timer_fired' }
  | { readonly type: 'debounce_timer_fired' }
  | { readonly type: 'max_wait_timer_fired' }
  | { readonly type: 'resync_timer_fired' }
  | { readonly type: 'aggregates_deferred'; readonly delayMs: number }
  | { readonly type: 'aggregates_timer_fired' }
  | { readonly type: 'silence_timer_fired' }
  | { readonly type: 'reconnect_timer_fired'; readonly eventSourceSupported?: boolean }
  | { readonly type: 'reconnect_requested' }
  | { readonly type: 'invalidation_keys_queued'; readonly keys: readonly (readonly string[])[] };

export type SseEffect =
  | { readonly type: 'request_ticket'; readonly epoch: number }
  | { readonly type: 'open_source'; readonly epoch: number; readonly url: string }
  | { readonly type: 'close_source' }
  | { readonly type: 'check_session'; readonly epoch: number }
  | { readonly type: 'schedule_timer'; readonly timer: SseTimerKind; readonly delayMs: number }
  | {
      readonly type: 'schedule_jittered_timer';
      readonly timer: SseTimerKind;
      readonly minMs: number;
      readonly maxMs: number;
    }
  | { readonly type: 'cancel_timer'; readonly timer: SseTimerKind }
  | { readonly type: 'clear_all_timers' }
  | { readonly type: 'set_drop_updates'; readonly drop: boolean }
  | { readonly type: 'apply_stream_batch'; readonly events: readonly StreamEvent[] }
  | { readonly type: 'invalidate_queries'; readonly queryKeys: readonly (readonly string[])[] }
  | { readonly type: 'invalidate_old_aggregates' }
  | { readonly type: 'handle_unauthorized' }
  | { readonly type: 'notify_status' }
  | { readonly type: 'notify_events' };

const ARM_SILENCE_TIMER: SseEffect = {
  type: 'schedule_timer',
  timer: 'silence',
  delayMs: SILENCE_TIMEOUT_MS,
};

export interface SseTransition {
  readonly model: SseModel;
  readonly effects: readonly SseEffect[];
}

export interface BackoffRange {
  readonly minMs: number;
  readonly maxMs: number;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function extractDataRecord(value: unknown): Record<string, unknown> {
  return isRecord(value) ? value : {};
}

/**
 * Deterministic +/-25% exponential backoff range (1s -> 30s) for a reconnect attempt.
 */
export function computeBackoffRange(attempt: number): BackoffRange {
  const safeAttempt = Math.max(0, Math.min(attempt, 10));
  const base = Math.min(MAX_BACKOFF_MS, BASE_BACKOFF_MS * 2 ** safeAttempt);
  return {
    minMs: Math.max(BASE_BACKOFF_MS, Math.min(MAX_BACKOFF_MS, Math.round(base * 0.75))),
    maxMs: Math.max(BASE_BACKOFF_MS, Math.min(MAX_BACKOFF_MS, Math.round(base * 1.25))),
  };
}

/**
 * Exponential backoff (1s -> 30s) with +/-25% jitter using an explicit RNG.
 */
export function computeBackoffMs(attempt: number, rng: () => number): number {
  const safeAttempt = Math.max(0, Math.min(attempt, 10));
  const base = Math.min(MAX_BACKOFF_MS, BASE_BACKOFF_MS * 2 ** safeAttempt);
  const jitterFactor = 0.75 + rng() * 0.5; // [0.75, 1.25]
  return Math.max(BASE_BACKOFF_MS, Math.min(MAX_BACKOFF_MS, Math.round(base * jitterFactor)));
}

/**
 * Bounded resync jitter delay [100ms, 500ms] using an explicit RNG.
 */
export function computeResyncDelayMs(rng: () => number): number {
  const span = RESYNC_JITTER_MAX_MS - RESYNC_JITTER_MIN_MS + 1;
  const raw = RESYNC_JITTER_MIN_MS + Math.floor(rng() * span);
  return Math.max(RESYNC_JITTER_MIN_MS, Math.min(RESYNC_JITTER_MAX_MS, raw));
}

/**
 * Pure HTTP status classifier for stream ticket requests.
 */
export function classifyTicketError(
  status?: number,
): 'ticket_unauthorized' | 'ticket_fallback_cookie' | 'ticket_failed' {
  if (status === 401) {
    return 'ticket_unauthorized';
  }
  if (status === 404 || status === 405 || status === 501) {
    return 'ticket_fallback_cookie';
  }
  return 'ticket_failed';
}

/**
 * Pure HTTP status classifier for cookie-fallback session checks.
 */
export function classifySessionError(
  status?: number,
): 'session_check_unauthorized' | 'session_check_failed' {
  if (status === 401) {
    return 'session_check_unauthorized';
  }
  return 'session_check_failed';
}

/**
 * Builds the SSE endpoint path with optional last_event_id and single-use ticket query params.
 */
export function buildStreamUrlPath(lastEventId: string, ticket?: string): string {
  const params: string[] = [];
  if (lastEventId.length > 0) {
    params.push(`last_event_id=${encodeURIComponent(lastEventId)}`);
  }
  if (ticket !== undefined && ticket.length > 0) {
    params.push(`ticket=${encodeURIComponent(ticket)}`);
  }
  return params.length > 0 ? `/api/v1/stream?${params.join('&')}` : '/api/v1/stream';
}

/**
 * Coalesces a burst of StreamEvents while preserving chronological first-seen order:
 * - Deduplicates `host_status` by `data.name`
 * - Deduplicates `service_status` by `data.host_name` + `data.description`
 * - Merges `data` shallowly while preserving sticky `transitioned: true`,
 *   `long_output_changed: true`, and latest non-empty `long_output_sha256`.
 */
export function coalesceStreamBatch(rawBatch: readonly StreamEvent[]): StreamEvent[] {
  const indexByKey = new Map<string, number>();
  const ordered: StreamEvent[] = [];

  for (const ev of rawBatch) {
    const data = extractDataRecord(ev.data);
    let dedupKey = '';
    if (ev.type === 'host_status' && typeof data.name === 'string' && data.name.length > 0) {
      dedupKey = `h:${data.name}`;
    } else if (
      ev.type === 'service_status' &&
      typeof data.host_name === 'string' &&
      typeof data.description === 'string' &&
      data.host_name.length > 0 &&
      data.description.length > 0
    ) {
      dedupKey = `s:${data.host_name}\0${data.description}`;
    }

    if (dedupKey.length === 0) {
      ordered.push(ev);
      continue;
    }

    const existingIdx = indexByKey.get(dedupKey);
    if (existingIdx === undefined) {
      indexByKey.set(dedupKey, ordered.length);
      ordered.push({ ...ev, data: { ...data } });
      continue;
    }

    const prev = ordered[existingIdx];
    if (prev === undefined) {
      continue;
    }
    const prevData = extractDataRecord(prev.data);
    const mergedTransitioned = prevData.transitioned === true || data.transitioned === true;
    const mergedData: Record<string, unknown> = { ...prevData, ...data };
    if (mergedTransitioned) {
      mergedData.transitioned = true;
    }

    const merged: StreamEvent = {
      ...prev,
      timestamp: ev.timestamp,
      source: ev.source,
      data: mergedData,
    };
    if (prev.long_output_changed === true || ev.long_output_changed === true) {
      merged.long_output_changed = true;
    }
    if (ev.long_output_sha256 !== undefined && ev.long_output_sha256.length > 0) {
      merged.long_output_sha256 = ev.long_output_sha256;
    }
    ordered[existingIdx] = merged;
  }

  return ordered;
}

export function createInitialSseModel(): SseModel {
  return {
    status: 'disconnected',
    closed: true,
    activeSubscribers: 0,
    connectEpoch: 0,
    attempt: 0,
    lastEventId: '',
    usingCookieFallback: false,
    events: [],
    pendingUpdates: EMPTY_PENDING_UPDATES,
    pendingInvalidationKeys: new Map<string, readonly string[]>(),
    batchTimerActive: false,
    debounceTimerActive: false,
    maxWaitTimerActive: false,
    resyncTimerActive: false,
    reconnectTimerActive: false,
    silenceTimerActive: false,
  };
}

function prependRecentEvents(
  existing: readonly StreamEvent[],
  orderedBatch: readonly StreamEvent[],
): { readonly events: readonly StreamEvent[]; readonly changed: boolean } {
  const recent: StreamEvent[] = [];
  for (const ev of orderedBatch) {
    if (ev.type !== 'perfdata') {
      recent.push(ev);
    }
  }
  if (recent.length === 0) {
    return { events: existing, changed: false };
  }
  recent.reverse();
  return {
    events: [...recent, ...existing].slice(0, MAX_RECENT_EVENTS),
    changed: true,
  };
}

function applyUnauthorized(model: SseModel): SseTransition {
  const effects: SseEffect[] = [
    { type: 'clear_all_timers' },
    { type: 'close_source' },
  ];
  if (model.resyncTimerActive) {
    effects.push({ type: 'set_drop_updates', drop: false });
  }
  effects.push({ type: 'notify_events' });
  if (model.status !== 'unauthorized') {
    effects.push({ type: 'notify_status' });
  }
  effects.push({ type: 'handle_unauthorized' });

  return {
    model: {
      ...model,
      connectEpoch: model.connectEpoch + 1,
      closed: true,
      usingCookieFallback: false,
      status: 'unauthorized',
      events: [],
      lastEventId: '',
      pendingUpdates: EMPTY_PENDING_UPDATES,
      pendingInvalidationKeys: new Map<string, readonly string[]>(),
      batchTimerActive: false,
      debounceTimerActive: false,
      maxWaitTimerActive: false,
      resyncTimerActive: false,
      reconnectTimerActive: false,
      silenceTimerActive: false,
    },
    effects,
  };
}

function applyScheduleReconnect(
  model: SseModel,
  leadingEffects: readonly SseEffect[] = [],
): SseTransition {
  if (model.closed) {
    return { model, effects: leadingEffects };
  }
  const effects: SseEffect[] = [...leadingEffects];
  if (model.reconnectTimerActive) {
    effects.push({ type: 'cancel_timer', timer: 'reconnect' });
  }
  if (model.silenceTimerActive) {
    effects.push({ type: 'cancel_timer', timer: 'silence' });
  }
  const { minMs, maxMs } = computeBackoffRange(model.attempt);
  effects.push({ type: 'schedule_jittered_timer', timer: 'reconnect', minMs, maxMs });
  if (model.status !== 'reconnecting') {
    effects.push({ type: 'notify_status' });
  }

  return {
    model: {
      ...model,
      status: 'reconnecting',
      attempt: model.attempt + 1,
      reconnectTimerActive: true,
      silenceTimerActive: false,
    },
    effects,
  };
}

function applySourceLost(model: SseModel): SseTransition {
  if (!model.usingCookieFallback) {
    return applyScheduleReconnect(model, [{ type: 'close_source' }]);
  }
  const effects: SseEffect[] = [{ type: 'close_source' }];
  if (model.silenceTimerActive) {
    effects.push({ type: 'cancel_timer', timer: 'silence' });
  }
  effects.push({ type: 'check_session', epoch: model.connectEpoch });
  return { model: { ...model, silenceTimerActive: false }, effects };
}

function flushCoalescedInvalidations(
  model: SseModel,
  trigger: 'debounce' | 'max_wait',
): SseTransition {
  if (model.closed) {
    return { model, effects: [] };
  }
  const isActive =
    trigger === 'debounce' ? model.debounceTimerActive : model.maxWaitTimerActive;
  if (!isActive) {
    return { model, effects: [] };
  }

  const effects: SseEffect[] = [];
  if (trigger === 'debounce' && model.maxWaitTimerActive) {
    effects.push({ type: 'cancel_timer', timer: 'max_wait' });
  } else if (trigger === 'max_wait' && model.debounceTimerActive) {
    effects.push({ type: 'cancel_timer', timer: 'debounce' });
  }

  const queryKeys = Array.from(model.pendingInvalidationKeys.values());
  if (queryKeys.length > 0) {
    effects.push({ type: 'invalidate_queries', queryKeys });
  }

  return {
    model: {
      ...model,
      debounceTimerActive: false,
      maxWaitTimerActive: false,
      pendingInvalidationKeys: new Map<string, readonly string[]>(),
    },
    effects,
  };
}

/**
 * Pure, strictly deterministic Elm-style state machine transition function for the real-time SSE engine.
 */
export function updateSseModel(model: SseModel, msg: SseMsg): SseTransition {
  const next = transition(model, msg);
  return provesAlive(model, msg)
    ? {
        model: { ...next.model, silenceTimerActive: true },
        effects: [...next.effects, ARM_SILENCE_TIMER],
      }
    : next;
}

/**
 * Whether the connection in use just delivered something. Any event will do: a Broker of an
 * earlier version sends no heartbeat, but its updates show as well that it is there.
 */
function provesAlive(model: SseModel, msg: SseMsg): boolean {
  return (
    (msg.type === 'source_connected' ||
      msg.type === 'source_heartbeat' ||
      msg.type === 'source_update' ||
      msg.type === 'source_resync') &&
    !model.closed &&
    msg.epoch === model.connectEpoch
  );
}

function transition(model: SseModel, msg: SseMsg): SseTransition {
  switch (msg.type) {
    case 'start': {
      const nextSubscribers = model.activeSubscribers + 1;
      if (!model.closed) {
        return {
          model: { ...model, activeSubscribers: nextSubscribers },
          effects: [],
        };
      }
      if (msg.eventSourceSupported === false) {
        const effects: SseEffect[] =
          model.status !== 'disconnected' ? [{ type: 'notify_status' }] : [];
        return {
          model: {
            ...model,
            activeSubscribers: nextSubscribers,
            closed: false,
            attempt: 0,
            usingCookieFallback: false,
            status: 'disconnected',
          },
          effects,
        };
      }
      const nextEpoch = model.connectEpoch + 1;
      const effects: SseEffect[] = [];
      if (model.status !== 'connecting') {
        effects.push({ type: 'notify_status' });
      }
      effects.push({ type: 'request_ticket', epoch: nextEpoch });
      return {
        model: {
          ...model,
          activeSubscribers: nextSubscribers,
          closed: false,
          attempt: 0,
          connectEpoch: nextEpoch,
          usingCookieFallback: false,
          status: 'connecting',
        },
        effects,
      };
    }

    case 'stop': {
      const nextSubscribers = Math.max(0, model.activeSubscribers - 1);
      if (nextSubscribers > 0) {
        return {
          model: { ...model, activeSubscribers: nextSubscribers },
          effects: [],
        };
      }
      const effects: SseEffect[] = [
        { type: 'clear_all_timers' },
        { type: 'close_source' },
      ];
      if (model.resyncTimerActive) {
        effects.push({ type: 'set_drop_updates', drop: false });
      }
      effects.push({ type: 'notify_events' });
      if (model.status !== 'disconnected') {
        effects.push({ type: 'notify_status' });
      }
      return {
        model: {
          ...model,
          activeSubscribers: 0,
          connectEpoch: model.connectEpoch + 1,
          closed: true,
          usingCookieFallback: false,
          status: 'disconnected',
          events: [],
          lastEventId: '',
          pendingUpdates: EMPTY_PENDING_UPDATES,
          pendingInvalidationKeys: new Map<string, readonly string[]>(),
          batchTimerActive: false,
          debounceTimerActive: false,
          maxWaitTimerActive: false,
          resyncTimerActive: false,
          reconnectTimerActive: false,
          silenceTimerActive: false,
        },
        effects,
      };
    }

    case 'reset': {
      const effects: SseEffect[] = [{ type: 'clear_all_timers' }, { type: 'close_source' }];
      if (model.resyncTimerActive) {
        effects.push({ type: 'set_drop_updates', drop: false });
      }
      return {
        model: {
          ...createInitialSseModel(),
          connectEpoch: model.connectEpoch + 1,
        },
        effects,
      };
    }

    case 'ticket_succeeded': {
      if (model.closed || msg.epoch !== model.connectEpoch) {
        return { model, effects: [] };
      }
      const url = buildStreamUrlPath(model.lastEventId, msg.ticket);
      return {
        model: {
          ...model,
          usingCookieFallback: false,
          silenceTimerActive: true,
        },
        effects: [
          { type: 'close_source' },
          { type: 'open_source', epoch: msg.epoch, url },
          ARM_SILENCE_TIMER,
        ],
      };
    }

    case 'ticket_fallback_cookie': {
      if (model.closed || msg.epoch !== model.connectEpoch) {
        return { model, effects: [] };
      }
      const url = buildStreamUrlPath(model.lastEventId);
      return {
        model: {
          ...model,
          usingCookieFallback: true,
          silenceTimerActive: true,
        },
        effects: [
          { type: 'close_source' },
          { type: 'open_source', epoch: msg.epoch, url },
          ARM_SILENCE_TIMER,
        ],
      };
    }

    case 'ticket_unauthorized': {
      if (model.closed || msg.epoch !== model.connectEpoch) {
        return { model, effects: [] };
      }
      return applyUnauthorized(model);
    }

    case 'ticket_failed': {
      if (model.closed || msg.epoch !== model.connectEpoch) {
        return { model, effects: [] };
      }
      return applyScheduleReconnect(model);
    }

    case 'source_heartbeat':
    case 'source_connected': {
      if (model.closed || msg.epoch !== model.connectEpoch) {
        return { model, effects: [] };
      }
      return {
        model: { ...model, attempt: 0, status: 'live' },
        effects: model.status !== 'live' ? [{ type: 'notify_status' }] : [],
      };
    }

    case 'source_update': {
      if (model.closed || msg.epoch !== model.connectEpoch) {
        return { model, effects: [] };
      }
      const statusChanged = model.status !== 'live';
      const nextLastEventId =
        msg.lastEventId !== undefined && msg.lastEventId.length > 0
          ? msg.lastEventId
          : model.lastEventId;

      if (msg.event === undefined || model.resyncTimerActive) {
        return {
          model: {
            ...model,
            attempt: 0,
            status: 'live',
            lastEventId: nextLastEventId,
          },
          effects: statusChanged ? [{ type: 'notify_status' }] : [],
        };
      }

      if (msg.event.type === 'initial_sync') {
        const effects: SseEffect[] = [];
        if (model.batchTimerActive) {
          effects.push({ type: 'cancel_timer', timer: 'batch' });
        }
        const pending = materializePendingUpdates(model.pendingUpdates);
        pending.push(msg.event);
        const ordered = coalesceStreamBatch(pending);
        const nextRecent = prependRecentEvents(model.events, ordered);
        effects.push({ type: 'apply_stream_batch', events: ordered });
        if (statusChanged) {
          effects.push({ type: 'notify_status' });
        }
        if (nextRecent.changed) {
          effects.push({ type: 'notify_events' });
        }
        return {
          model: {
            ...model,
            attempt: 0,
            status: 'live',
            lastEventId: nextLastEventId,
            events: nextRecent.events,
            pendingUpdates: EMPTY_PENDING_UPDATES,
            batchTimerActive: false,
          },
          effects,
        };
      }

      if (!model.batchTimerActive) {
        // Leading-edge apply keeps single events immediate while coalescing bursts over 150ms.
        const pending = materializePendingUpdates(model.pendingUpdates);
        pending.push(msg.event);
        const ordered = coalesceStreamBatch(pending);
        const nextRecent = prependRecentEvents(model.events, ordered);
        const effects: SseEffect[] = [
          { type: 'schedule_timer', timer: 'batch', delayMs: UPDATE_BATCH_MS },
          { type: 'apply_stream_batch', events: ordered },
        ];
        if (statusChanged) {
          effects.push({ type: 'notify_status' });
        }
        if (nextRecent.changed) {
          effects.push({ type: 'notify_events' });
        }
        return {
          model: {
            ...model,
            attempt: 0,
            status: 'live',
            lastEventId: nextLastEventId,
            events: nextRecent.events,
            pendingUpdates: EMPTY_PENDING_UPDATES,
            batchTimerActive: true,
          },
          effects,
        };
      }

      // Burst backpressure circuit breaker: if a single 150ms window exceeds MAX_PENDING_UPDATES,
      // drop the buffered burst and schedule a single jittered resync instead of unbounded parsing.
      if (model.pendingUpdates.length >= MAX_PENDING_UPDATES) {
        const effects: SseEffect[] = [
          { type: 'cancel_timer', timer: 'batch' },
          { type: 'set_drop_updates', drop: true },
          {
            type: 'schedule_jittered_timer',
            timer: 'resync',
            minMs: RESYNC_JITTER_MIN_MS,
            maxMs: RESYNC_JITTER_MAX_MS,
          },
        ];
        if (statusChanged) {
          effects.push({ type: 'notify_status' });
        }
        return {
          model: {
            ...model,
            attempt: 0,
            status: 'live',
            lastEventId: nextLastEventId,
            pendingUpdates: EMPTY_PENDING_UPDATES,
            batchTimerActive: false,
            resyncTimerActive: true,
          },
          effects,
        };
      }

      return {
        model: {
          ...model,
          attempt: 0,
          status: 'live',
          lastEventId: nextLastEventId,
          pendingUpdates: appendPendingUpdate(model.pendingUpdates, msg.event),
        },
        effects: statusChanged ? [{ type: 'notify_status' }] : [],
      };
    }

    case 'source_resync': {
      if (model.closed || msg.epoch !== model.connectEpoch) {
        return { model, effects: [] };
      }
      const statusChanged = model.status !== 'live';
      const effects: SseEffect[] = [];

      if (model.batchTimerActive) {
        effects.push({ type: 'cancel_timer', timer: 'batch' });
      }

      let nextEvents = model.events;
      let eventsChanged = false;
      if (model.pendingUpdates.length > 0) {
        const ordered = coalesceStreamBatch(materializePendingUpdates(model.pendingUpdates));
        const recent = prependRecentEvents(model.events, ordered);
        nextEvents = recent.events;
        eventsChanged = recent.changed;
        effects.push({ type: 'apply_stream_batch', events: ordered });
      }

      let nextResyncTimerActive = model.resyncTimerActive;
      if (!model.resyncTimerActive) {
        nextResyncTimerActive = true;
        effects.push(
          { type: 'set_drop_updates', drop: true },
          {
            type: 'schedule_jittered_timer',
            timer: 'resync',
            minMs: RESYNC_JITTER_MIN_MS,
            maxMs: RESYNC_JITTER_MAX_MS,
          },
        );
      }

      if (statusChanged) {
        effects.push({ type: 'notify_status' });
      }
      if (eventsChanged) {
        effects.push({ type: 'notify_events' });
      }

      return {
        model: {
          ...model,
          attempt: 0,
          lastEventId: '',
          status: 'live',
          events: nextEvents,
          pendingUpdates: EMPTY_PENDING_UPDATES,
          batchTimerActive: false,
          resyncTimerActive: nextResyncTimerActive,
        },
        effects,
      };
    }

    case 'source_session_expired': {
      if (model.closed || msg.epoch !== model.connectEpoch) {
        return { model, effects: [] };
      }
      return applyUnauthorized(model);
    }

    case 'source_error': {
      if (model.closed || msg.epoch !== model.connectEpoch) {
        return { model, effects: [] };
      }
      return applySourceLost(model);
    }

    case 'silence_timer_fired': {
      if (model.closed || !model.silenceTimerActive) {
        return { model, effects: [] };
      }
      return applySourceLost({ ...model, silenceTimerActive: false });
    }

    case 'session_check_authenticated':
    case 'session_check_failed': {
      if (model.closed || msg.epoch !== model.connectEpoch) {
        return { model, effects: [] };
      }
      return applyScheduleReconnect(model);
    }

    case 'session_check_unauthorized': {
      if (model.closed || msg.epoch !== model.connectEpoch) {
        return { model, effects: [] };
      }
      return applyUnauthorized(model);
    }

    case 'batch_timer_fired': {
      if (model.closed || !model.batchTimerActive) {
        return { model, effects: [] };
      }
      if (model.pendingUpdates.length === 0) {
        return {
          model: { ...model, batchTimerActive: false },
          effects: [],
        };
      }
      const ordered = coalesceStreamBatch(materializePendingUpdates(model.pendingUpdates));
      const nextRecent = prependRecentEvents(model.events, ordered);
      const effects: SseEffect[] = [{ type: 'apply_stream_batch', events: ordered }];
      if (nextRecent.changed) {
        effects.push({ type: 'notify_events' });
      }
      return {
        model: {
          ...model,
          events: nextRecent.events,
          pendingUpdates: EMPTY_PENDING_UPDATES,
          batchTimerActive: false,
        },
        effects,
      };
    }

    case 'invalidation_keys_queued': {
      if (model.closed || msg.keys.length === 0) {
        return { model, effects: [] };
      }
      const nextKeys = new Map<string, readonly string[]>(model.pendingInvalidationKeys);
      for (const key of msg.keys) {
        nextKeys.set(JSON.stringify(key), key);
      }
      const effects: SseEffect[] = [];
      if (model.debounceTimerActive) {
        effects.push({ type: 'cancel_timer', timer: 'debounce' });
      }
      effects.push({
        type: 'schedule_timer',
        timer: 'debounce',
        delayMs: COALESCE_DEBOUNCE_MS,
      });
      if (!model.maxWaitTimerActive) {
        effects.push({
          type: 'schedule_timer',
          timer: 'max_wait',
          delayMs: COALESCE_MAX_WAIT_MS,
        });
      }
      return {
        model: {
          ...model,
          pendingInvalidationKeys: nextKeys,
          debounceTimerActive: true,
          maxWaitTimerActive: true,
        },
        effects,
      };
    }

    case 'debounce_timer_fired':
      return flushCoalescedInvalidations(model, 'debounce');

    case 'max_wait_timer_fired':
      return flushCoalescedInvalidations(model, 'max_wait');

    case 'resync_timer_fired': {
      if (model.closed || !model.resyncTimerActive) {
        return { model, effects: [] };
      }
      return {
        model: {
          ...model,
          resyncTimerActive: false,
        },
        effects: [
          { type: 'set_drop_updates', drop: false },
          { type: 'invalidate_queries', queryKeys: RESYNC_QUERY_KEYS },
        ],
      };
    }

    // What is computed from everything was read a moment ago: what an event has changed since shows
    // as soon as the earliest active aggregate is old enough to be read again, re-arming if younger
    // active queries still remain.
    case 'aggregates_deferred':
      return {
        model,
        effects:
          model.closed || msg.delayMs <= 0
            ? []
            : [{ type: 'schedule_timer', timer: 'aggregates', delayMs: msg.delayMs }],
      };

    case 'aggregates_timer_fired':
      return {
        model,
        effects: model.closed
          ? []
          : [{ type: 'invalidate_old_aggregates' }],
      };

    case 'reconnect_timer_fired': {
      if (model.closed || !model.reconnectTimerActive) {
        return { model, effects: [] };
      }
      if (msg.eventSourceSupported === false) {
        const effects: SseEffect[] =
          model.status !== 'disconnected' ? [{ type: 'notify_status' }] : [];
        return {
          model: {
            ...model,
            reconnectTimerActive: false,
            status: 'disconnected',
          },
          effects,
        };
      }
      const nextEpoch = model.connectEpoch + 1;
      return {
        model: {
          ...model,
          reconnectTimerActive: false,
          connectEpoch: nextEpoch,
          usingCookieFallback: false,
        },
        effects: [{ type: 'request_ticket', epoch: nextEpoch }],
      };
    }

    case 'reconnect_requested':
      return applyScheduleReconnect(model);

    default:
      return assertNever(msg, 'updateSseModel');
  }
}
