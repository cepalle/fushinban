// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useSyncExternalStore } from 'react';
import {
  notifyManager,
  useQueryClient,
  type InfiniteData,
  type Query,
  type QueryClient,
} from '@tanstack/react-query';
import { assertNever } from '../utils/assertNever';
import { ApiError, api, clearSession } from './client';
import { AGGREGATE_MIN_AGE_MS, AGGREGATE_QUERY_KEYS, isAggregateKey, queryKeys } from './queryKeys';
import {
  classifySessionError,
  classifyTicketError,
  computeBackoffMs,
  createInitialSseModel,
  updateSseModel,
  type SseEffect,
  type SseModel,
  type SseMsg,
  type SseTimerKind,
  type StreamStatus,
} from './sseMachine';
import {
  computeInvalidationKeys,
  extractHostStatusPatch,
  extractItems,
  extractServiceStatusPatch,
  getEventData,
  hasTransition,
  parseStreamEventFrame,
  patchCollectionCache,
  patchDetailRecord,
  patchHostDetailServices,
  readTransitionFields,
  shouldOmitEmptyLongOutput,
  type TransitionFields,
} from './ssePatch';
import type { HostStatus, PaginatedResponse, ServiceStatus, StreamEvent } from './types';

export { computeBackoffMs, type StreamStatus };

const DASHBOARD_PAUSED_ROOTS = new Set<string>([
  queryKeys.explore[0],
  queryKeys.problemGroups[0],
  queryKeys.portalProblems[0],
  queryKeys.portalEvents[0],
  queryKeys.portalSla[0],
  queryKeys.portalPerfdataBatch[0],
]);

let dashboardPauseCount = 0;
const pausedQueryRoots = new Map<string, number>();

/**
 * Suppresses SSE-driven auto-invalidations for dashboard widget query roots while
 * a NOC dashboard is explicitly paused, without disabling manual "Refresh All" or
 * scope/range changes. Returns a release function.
 */
export function acquireDashboardPause(): () => void {
  dashboardPauseCount += 1;
  let released = false;
  return () => {
    if (released) return;
    released = true;
    dashboardPauseCount = Math.max(0, dashboardPauseCount - 1);
  };
}

/**
 * Suppresses SSE-driven auto-invalidations for a specific query root (e.g. `explore`
 * or `eventConsole`) while its view has live refresh paused. Returns a release function.
 */
export function acquireQueryRootPause(root: string): () => void {
  pausedQueryRoots.set(root, (pausedQueryRoots.get(root) ?? 0) + 1);
  let released = false;
  return () => {
    if (released) return;
    released = true;
    const next = (pausedQueryRoots.get(root) ?? 0) - 1;
    if (next <= 0) {
      pausedQueryRoots.delete(root);
    } else {
      pausedQueryRoots.set(root, next);
    }
  };
}

function isPausedDashboardKey(queryKey: readonly string[]): boolean {
  const root = queryKey[0];
  if (typeof root !== 'string') return false;
  if ((pausedQueryRoots.get(root) ?? 0) > 0) return true;
  if (dashboardPauseCount <= 0) return false;
  return DASHBOARD_PAUSED_ROOTS.has(root);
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

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function patchStatusCache<T extends TransitionFields>(
  queryClient: QueryClient,
  opts: {
    listKey: readonly string[];
    detailKey: readonly string[];
    detailField: 'host' | 'service';
    matches: (item: T) => boolean;
    patch: Partial<T>;
  },
): { transitioned: boolean; foundInCache: boolean } {
  let transitioned = false;
  let foundInAnyList = false;

  for (const [, val] of queryClient.getQueriesData<
    PaginatedResponse<T> | InfiniteData<PaginatedResponse<T>> | T[]
  >({ queryKey: opts.listKey })) {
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
  >({ queryKey: opts.listKey }, (old) => patchCollectionCache(old, opts.matches, opts.patch));

  queryClient.setQueryData<Record<string, unknown>>(opts.detailKey, (old) =>
    patchDetailRecord(old, opts.detailField, opts.patch),
  );

  return {
    transitioned,
    foundInCache: foundInAnyList || existingDetail !== undefined,
  };
}

/**
 * Applies targeted in-place TanStack Query cache updates for host_status & service_status
 * frames and reports aggregate query keys that should be coalesced via trailing debounce.
 * Pure patch extraction and invalidation routing live in `ssePatch.ts`.
 */
export function patchCacheFromStreamEvent(
  queryClient: QueryClient,
  event: StreamEvent,
): string[][] {
  const data = getEventData(event);
  if (event.type === 'host_status') {
    const hostName = typeof data.name === 'string' ? data.name : '';
    if (hostName.length === 0) {
      return computeInvalidationKeys(event);
    }
    const patch = extractHostStatusPatch(data, shouldOmitEmptyLongOutput(event));
    const res = patchStatusCache<HostStatus>(queryClient, {
      listKey: queryKeys.hosts,
      detailKey: queryKeys.host(hostName),
      detailField: 'host',
      matches: (h) => h.name === hostName,
      patch,
    });
    return computeInvalidationKeys(event, {
      transitioned: res.transitioned,
      foundInCache: res.foundInCache,
    });
  }

  if (event.type === 'service_status') {
    const hostName = typeof data.host_name === 'string' ? data.host_name : '';
    const desc = typeof data.description === 'string' ? data.description : '';
    if (hostName.length === 0 || desc.length === 0) {
      return computeInvalidationKeys(event);
    }
    const patch = extractServiceStatusPatch(data, shouldOmitEmptyLongOutput(event));
    const res = patchStatusCache<ServiceStatus>(queryClient, {
      listKey: queryKeys.services,
      detailKey: queryKeys.service(hostName, desc),
      detailField: 'service',
      matches: (s) => s.host_name === hostName && s.description === desc,
      patch,
    });

    const hostKey = queryKeys.host(hostName);
    const hostDetailCached = queryClient.getQueryData<
      { services?: ServiceStatus[] } & Record<string, unknown>
    >(hostKey);
    const existingHostSvc =
      hostDetailCached !== undefined && Array.isArray(hostDetailCached.services)
        ? hostDetailCached.services.find((s) => s.description === desc)
        : undefined;
    const foundInCache = res.foundInCache || existingHostSvc !== undefined;
    const transitioned =
      res.transitioned ||
      (existingHostSvc !== undefined && hasTransition(existingHostSvc, patch));

    queryClient.setQueryData<{ services?: ServiceStatus[] } & Record<string, unknown>>(
      hostKey,
      (old) => patchHostDetailServices(old, desc, patch),
    );

    return computeInvalidationKeys(event, { transitioned, foundInCache });
  }

  return computeInvalidationKeys(event);
}

type Listener = () => void;

class LiveStreamStore {
  private model: SseModel = createInitialSseModel();
  private eventsSnapshot: StreamEvent[] = [];
  private statusListeners = new Set<Listener>();
  private eventListeners = new Set<Listener>();

  private source: EventSource | null = null;
  private dropUpdates = false;
  private aggregatesDirtyAt = 0;
  private readonly refreshedAggregates = new Set<string>();
  private dispatchQueue: SseMsg[] = [];
  private dispatching = false;
  private timers: Record<SseTimerKind, ReturnType<typeof setTimeout> | null> = {
    batch: null,
    debounce: null,
    max_wait: null,
    resync: null,
    aggregates: null,
    reconnect: null,
    silence: null,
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

  /**
   * Non-re-entrant dispatch trampoline: messages dispatched while effects are executing
   * are enqueued and drained FIFO only after the current effect batch finishes completely.
   */
  private dispatch(msg: SseMsg): void {
    this.dispatchQueue.push(msg);
    if (this.dispatching) {
      return;
    }
    this.dispatching = true;
    try {
      while (this.dispatchQueue.length > 0) {
        const nextMsg = this.dispatchQueue.shift();
        if (nextMsg === undefined) continue;
        const prevEvents = this.model.events;
        const { model, effects } = updateSseModel(this.model, nextMsg);
        this.model = model;
        if (model.events !== prevEvents) {
          this.eventsSnapshot = [...model.events];
        }
        this.executeEffects(effects);
      }
    } catch (err) {
      this.dispatchQueue = [];
      throw err;
    } finally {
      this.dispatching = false;
    }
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
        case 'schedule_jittered_timer': {
          const span = Math.max(0, effect.maxMs - effect.minMs) + 1;
          const delayMs = Math.max(
            effect.minMs,
            Math.min(effect.maxMs, effect.minMs + Math.floor(Math.random() * span)),
          );
          this.scheduleTimer(effect.timer, delayMs);
          break;
        }
        case 'cancel_timer':
          this.cancelTimer(effect.timer);
          break;
        case 'clear_all_timers':
          this.clearAllTimers();
          break;
        case 'set_drop_updates':
          this.dropUpdates = effect.drop;
          break;
        case 'apply_stream_batch':
          this.applyStreamBatch(effect.events);
          break;
        case 'invalidate_queries':
          this.invalidateQueries(effect.queryKeys);
          break;
        case 'invalidate_old_aggregates': {
          const waitMs = this.invalidateOldAggregates(AGGREGATE_QUERY_KEYS, Date.now());
          if (waitMs > 0) {
            this.dispatch({ type: 'aggregates_deferred', delayMs: waitMs });
          } else {
            this.aggregatesDirtyAt = 0;
          }
          break;
        }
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
    this.aggregatesDirtyAt = 0;
    this.cancelTimer('batch');
    this.cancelTimer('debounce');
    this.cancelTimer('max_wait');
    this.cancelTimer('resync');
    this.cancelTimer('aggregates');
    this.cancelTimer('reconnect');
    this.cancelTimer('silence');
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
      case 'aggregates':
        this.dispatch({ type: 'aggregates_timer_fired' });
        break;
      case 'reconnect':
        this.dispatch({
          type: 'reconnect_timer_fired',
          eventSourceSupported: typeof EventSource !== 'undefined',
        });
        break;
      case 'silence':
        this.dispatch({ type: 'silence_timer_fired' });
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
        const status = err instanceof ApiError ? err.status : undefined;
        this.dispatch({ type: classifyTicketError(status), epoch });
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
        const status = err instanceof ApiError ? err.status : undefined;
        this.dispatch({ type: classifySessionError(status), epoch });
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

    source.addEventListener('heartbeat', () => {
      if (this.source !== source) return;
      this.dispatch({ type: 'source_heartbeat', epoch });
    });

    source.addEventListener('update', (rawEv) => {
      if (this.source !== source) return;
      const frame = extractMessageFrame(rawEv);
      // Skip Zod frame parsing while the state machine has armed update dropping during
      // a pending resync circuit-breaker cooldown.
      const event =
        frame !== undefined && !this.dropUpdates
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
    const now = Date.now();
    const aggregateKeys: (readonly string[])[] = [];
    for (const queryKey of queryKeys) {
      if (isPausedDashboardKey(queryKey)) continue;
      if (isAggregateKey(queryKey)) {
        aggregateKeys.push(queryKey);
      } else {
        void qc.invalidateQueries({ queryKey, refetchType: 'active' });
      }
    }
    if (aggregateKeys.length === 0) return;
    this.aggregatesDirtyAt = Math.max(this.aggregatesDirtyAt, now);
    this.refreshedAggregates.clear();
    const waitMs = this.invalidateOldAggregates(aggregateKeys, now);
    if (waitMs > 0) {
      this.dispatch({ type: 'aggregates_deferred', delayMs: waitMs });
    } else {
      this.aggregatesDirtyAt = 0;
      this.refreshedAggregates.clear();
    }
  }

  /**
   * Invalidates eligible aggregate queries that have reached AGGREGATE_MIN_AGE_MS and
   * returns the earliest positive remaining wait (ms) among younger active queries,
   * or 0 when no active aggregate query still awaits a deferred refresh.
   */
  private invalidateOldAggregates(
    queryKeys: readonly (readonly string[])[],
    now: number,
  ): number {
    const qc = this.queryClient;
    if (qc === null) return 0;
    const dirtyAt = this.aggregatesDirtyAt;
    const waitMs = (query: Query) => query.state.dataUpdatedAt + AGGREGATE_MIN_AGE_MS - now;
    // A fetch completing shortly after dirtyAt without being triggered by us may still hold an
    // older server snapshot; once we invalidate a query for the current dirty epoch we record its
    // hash so its fresh refetch is never invalidated a second time.
    const needsRefresh = (query: Query) =>
      !this.refreshedAggregates.has(query.queryHash) &&
      (dirtyAt === 0 || query.state.dataUpdatedAt <= dirtyAt + AGGREGATE_MIN_AGE_MS);
    let earliest = Number.POSITIVE_INFINITY;
    for (const queryKey of queryKeys) {
      if (isPausedDashboardKey(queryKey)) continue;
      for (const query of qc.getQueryCache().findAll({ queryKey, type: 'active' })) {
        if (query.state.isInvalidated || query.state.dataUpdatedAt <= 0 || !needsRefresh(query)) {
          continue;
        }
        const remaining = waitMs(query);
        if (remaining > 0 && remaining < earliest) {
          earliest = remaining;
        }
      }
      void qc.invalidateQueries({
        queryKey,
        refetchType: 'active',
        predicate: (query) => {
          if (waitMs(query) <= 0 && needsRefresh(query)) {
            this.refreshedAggregates.add(query.queryHash);
            return true;
          }
          return false;
        },
      });
    }
    return Number.isFinite(earliest) ? earliest : 0;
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
    this.dispatchQueue = [];
    this.dropUpdates = false;
    dashboardPauseCount = 0;
    pausedQueryRoots.clear();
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
