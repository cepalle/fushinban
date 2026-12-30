// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useSyncExternalStore } from 'react';
import { useQueryClient, type InfiniteData, type QueryClient } from '@tanstack/react-query';
import { ApiError, api, clearSession } from './client';
import { queryKeys } from './queryKeys';
import {
  hostStateName,
  serviceStateName,
  type HostStatus,
  type PaginatedResponse,
  type ServiceStatus,
  type StreamEvent,
} from './types';

export type StreamStatus = 'connecting' | 'live' | 'reconnecting' | 'disconnected' | 'unauthorized';

const MAX_RECENT_EVENTS = 40;
const UPDATE_BATCH_MS = 150;
const COALESCE_DEBOUNCE_MS = 500;
const COALESCE_MAX_WAIT_MS = 2000;
const RESYNC_JITTER_MIN_MS = 100;
const RESYNC_JITTER_MAX_MS = 500;
const BASE_BACKOFF_MS = 1000;
const MAX_BACKOFF_MS = 30_000;
const RESYNC_QUERY_KEYS: ReadonlyArray<readonly string[]> = [
  queryKeys.overview,
  queryKeys.problems,
  queryKeys.hosts,
  queryKeys.services,
  queryKeys.history,
  ['impact-graph'],
];

/**
 * Exponential backoff (1s -> 30s) with +/-25% jitter to avoid thundering-herd reconnects.
 */
export function computeBackoffMs(attempt: number, rng: () => number = Math.random): number {
  const safeAttempt = Math.max(0, Math.min(attempt, 10));
  const base = Math.min(MAX_BACKOFF_MS, BASE_BACKOFF_MS * 2 ** safeAttempt);
  const jitterFactor = 0.75 + rng() * 0.5; // [0.75, 1.25]
  return Math.max(BASE_BACKOFF_MS, Math.min(MAX_BACKOFF_MS, Math.round(base * jitterFactor)));
}

function isPaginatedWithItems<T>(value: unknown): value is PaginatedResponse<T> {
  return (
    typeof value === 'object' &&
    value !== null &&
    'items' in value &&
    Array.isArray((value as PaginatedResponse<T>).items)
  );
}

function isInfinitePaginated<T>(value: unknown): value is InfiniteData<PaginatedResponse<T>> {
  return (
    typeof value === 'object' &&
    value !== null &&
    'pages' in value &&
    Array.isArray((value as InfiniteData<PaginatedResponse<T>>).pages) &&
    'pageParams' in value &&
    Array.isArray((value as InfiniteData<PaginatedResponse<T>>).pageParams)
  );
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

function extractItems<T>(
  val: PaginatedResponse<T> | InfiniteData<PaginatedResponse<T>> | T[] | undefined,
  isPaginated: (v: unknown) => v is PaginatedResponse<T>,
): T[] {
  if (!val) return [];
  if (Array.isArray(val)) return val;
  if (isInfinitePaginated<T>(val)) {
    return val.pages.flatMap((p) => (Array.isArray(p?.items) ? p.items : []));
  }
  return isPaginated(val) ? val.items : [];
}

function patchCollectionCache<T>(
  old: PaginatedResponse<T> | InfiniteData<PaginatedResponse<T>> | T[] | undefined,
  isPaginated: (v: unknown) => v is PaginatedResponse<T>,
  matches: (item: T) => boolean,
  patch: Partial<T>,
): PaginatedResponse<T> | InfiniteData<PaginatedResponse<T>> | T[] | undefined {
  if (!old) return old;
  if (Array.isArray(old)) {
    if (old.findIndex(matches) === -1) return old;
    return old.map((item) => (matches(item) ? { ...item, ...patch } : item));
  }
  if (isInfinitePaginated<T>(old)) {
    let anyChanged = false;
    const nextPages = old.pages.map((page) => {
      if (!page || !Array.isArray(page.items)) return page;
      if (page.items.findIndex(matches) === -1) return page;
      anyChanged = true;
      return {
        ...page,
        items: page.items.map((item) => (matches(item) ? { ...item, ...patch } : item)),
      };
    });
    return anyChanged ? { ...old, pages: nextPages } : old;
  }
  if (isPaginated(old)) {
    if (old.items.findIndex(matches) === -1) return old;
    return {
      ...old,
      items: old.items.map((item) => (matches(item) ? { ...item, ...patch } : item)),
    };
  }
  return old;
}

function queryMatchesStatusFilter<T extends TransitionFields>(
  params: unknown,
  patch: Partial<T>,
  stateNameFor: (code: number) => string,
): boolean {
  if (typeof params !== 'object' || params === null) return false;
  const f = params as { state?: string; problem?: boolean; unhandled?: boolean };
  if (f.state && patch.state !== undefined) {
    if (stateNameFor(patch.state).toUpperCase() === f.state.toUpperCase()) return true;
  }
  if (f.problem && patch.is_problem) return true;
  if (f.unhandled && patch.is_problem && !patch.acknowledged && !patch.in_downtime) return true;
  return false;
}

function patchStatusCache<T extends TransitionFields>(
  queryClient: QueryClient,
  opts: {
    listKey: 'hosts' | 'services';
    detailKey: string[];
    detailField: 'host' | 'service';
    matches: (item: T) => boolean;
    patch: Partial<T>;
    stateNameFor: (code: number) => string;
  },
): boolean {
  let transitioned = false;
  let foundInAnyList = false;
  let matchesFilteredMissing = false;

  for (const [key, val] of queryClient.getQueriesData<
    PaginatedResponse<T> | InfiniteData<PaginatedResponse<T>> | T[]
  >({ queryKey: [opts.listKey] })) {
    const items = extractItems(val, isPaginatedWithItems<T>);
    const existing = items.find(opts.matches);
    if (existing) {
      foundInAnyList = true;
      if (hasTransition(existing, opts.patch)) {
        transitioned = true;
      }
    } else if (queryMatchesStatusFilter(key[1], opts.patch, opts.stateNameFor)) {
      matchesFilteredMissing = true;
    }
  }

  const detailCached = queryClient.getQueryData<Record<string, unknown>>(opts.detailKey);
  const existingDetail = detailCached?.[opts.detailField] as TransitionFields | undefined;
  if (existingDetail && hasTransition(existingDetail, opts.patch)) {
    transitioned = true;
  }
  if (!foundInAnyList && matchesFilteredMissing) {
    transitioned = true;
  }

  queryClient.setQueriesData<
    PaginatedResponse<T> | InfiniteData<PaginatedResponse<T>> | T[]
  >({ queryKey: [opts.listKey] }, (old) =>
    patchCollectionCache(old, isPaginatedWithItems<T>, opts.matches, opts.patch),
  );
  queryClient.setQueryData<Record<string, unknown>>(opts.detailKey, (old) => {
    if (!old) return old;
    const cur = old[opts.detailField];
    if (typeof cur !== 'object' || cur === null) return old;
    return { ...old, [opts.detailField]: { ...cur, ...opts.patch } };
  });

  return transitioned;
}

/**
 * Applies targeted in-place TanStack Query cache updates for host_status & service_status
 * frames and reports aggregate query keys that should be coalesced via trailing debounce.
 * State/ack/downtime transitions also coalesce-invalidate filtered list, history, and graph views.
 */
export function patchCacheFromStreamEvent(
  queryClient: QueryClient,
  event: StreamEvent,
): string[][] {
  const data = event.data ?? {};
  switch (event.type) {
    case 'host_status': {
      const hostName = typeof data.name === 'string' ? data.name : '';
      const { transitioned: rawTransitioned, ...statusPatch } = data;
      const longChanged = event.long_output_changed === true;
      if ((longChanged || event.long_output_sha256) && (statusPatch.long_output === '' || statusPatch.long_output === undefined)) {
        delete statusPatch.long_output;
      }
      let transitioned = rawTransitioned === true;
      if (hostName) {
        const patch = statusPatch as Partial<HostStatus>;
        if (
          patchStatusCache<HostStatus>(queryClient, {
            listKey: 'hosts',
            detailKey: ['host', hostName],
            detailField: 'host',
            matches: (h) => h.name === hostName,
            patch,
            stateNameFor: hostStateName,
          })
        ) {
          transitioned = true;
        }
      }
      const keys: string[][] = transitioned
        ? [['overview'], ['problems'], ['hosts'], ['history'], ['impact-graph']]
        : [];
      if (longChanged && hostName) {
        keys.push(['host', hostName]);
      }
      return keys;
    }

    case 'service_status': {
      const hostName = typeof data.host_name === 'string' ? data.host_name : '';
      const desc = typeof data.description === 'string' ? data.description : '';
      const { transitioned: rawTransitioned, ...statusPatch } = data;
      const longChanged = event.long_output_changed === true;
      if ((longChanged || event.long_output_sha256) && (statusPatch.long_output === '' || statusPatch.long_output === undefined)) {
        delete statusPatch.long_output;
      }
      let transitioned = rawTransitioned === true;
      if (hostName && desc) {
        const patch = statusPatch as Partial<ServiceStatus>;
        if (
          patchStatusCache<ServiceStatus>(queryClient, {
            listKey: 'services',
            detailKey: ['service', hostName, desc],
            detailField: 'service',
            matches: (s) => s.host_name === hostName && s.description === desc,
            patch,
            stateNameFor: serviceStateName,
          })
        ) {
          transitioned = true;
        }

        const hostDetailCached = queryClient.getQueryData<
          { services?: ServiceStatus[] } & Record<string, unknown>
        >(['host', hostName]);
        const existingHostSvc = Array.isArray(hostDetailCached?.services)
          ? hostDetailCached.services.find((s) => s.description === desc)
          : undefined;
        if (existingHostSvc && hasTransition(existingHostSvc, patch)) {
          transitioned = true;
        }

        queryClient.setQueryData<{ services?: ServiceStatus[] } & Record<string, unknown>>(
          ['host', hostName],
          (old) => {
            if (!old || !Array.isArray(old.services)) return old;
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
        ? [['overview'], ['problems'], ['services'], ['history'], ['impact-graph']]
        : [];
      if (longChanged && hostName && desc) {
        keys.push(['service', hostName, desc]);
      }
      return keys;
    }

    case 'perfdata':
      return [['perfdata']];

    case 'downtime':
    case 'acknowledgement': {
      const keys: string[][] = [['overview'], ['problems'], ['hosts'], ['services'], ['history']];
      const hostName = typeof data.host_name === 'string' ? data.host_name : '';
      const svcDesc = typeof data.service_desc === 'string' ? data.service_desc : '';
      if (hostName) {
        keys.push(['host', hostName]);
        if (svcDesc) {
          keys.push(['service', hostName, svcDesc]);
        }
      } else {
        keys.push(['host'], ['service']);
      }
      return keys;
    }

    case 'comment':
    case 'comment_delete': {
      const keys: string[][] = [['overview'], ['problems'], ['history']];
      const hostName = typeof data.host_name === 'string' ? data.host_name : '';
      const svcDesc = typeof data.service_desc === 'string' ? data.service_desc : '';
      if (hostName) {
        keys.push(['host', hostName]);
        if (svcDesc) {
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
      return [['config'], ['topology'], ['impact-graph']];

    case 'initial_sync':
      return [['overview'], ['problems'], ['hosts'], ['services'], ['history'], ['impact-graph']];

    default:
      return [];
  }
}

type Listener = () => void;

class LiveStreamStore {
  private status: StreamStatus = 'disconnected';
  private events: StreamEvent[] = [];
  private statusListeners = new Set<Listener>();
  private eventListeners = new Set<Listener>();

  private source: EventSource | null = null;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private updateBatchTimer: ReturnType<typeof setTimeout> | null = null;
  private debounceTimer: ReturnType<typeof setTimeout> | null = null;
  private maxWaitTimer: ReturnType<typeof setTimeout> | null = null;
  private resyncTimer: ReturnType<typeof setTimeout> | null = null;
  private pendingKeys = new Map<string, string[]>();
  private pendingUpdates: StreamEvent[] = [];
  private lastEventId = '';
  private attempt = 0;
  private closed = true;
  private connectEpoch = 0;
  private usingCookieFallback = false;
  private queryClient: QueryClient | null = null;
  private activeSubscribers = 0;

  getStatus = (): StreamStatus => this.status;
  getEvents = (): StreamEvent[] => this.events;
  getLastEventId = (): string => this.lastEventId;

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

  private setStatus(next: StreamStatus): void {
    if (this.status === next) return;
    this.status = next;
    for (const listener of this.statusListeners) {
      listener();
    }
  }

  private flushPendingUpdates(): void {
    if (this.updateBatchTimer !== null) {
      clearTimeout(this.updateBatchTimer);
      this.updateBatchTimer = null;
    }
    if (this.pendingUpdates.length === 0) return;
    const rawBatch = this.pendingUpdates;
    this.pendingUpdates = [];

    const coalesced = new Map<string, StreamEvent>();
    const ordered: StreamEvent[] = [];
    for (const ev of rawBatch) {
      const data = ev.data ?? {};
      let dedupKey = '';
      if (ev.type === 'host_status' && typeof data.name === 'string' && data.name) {
        dedupKey = `h:${data.name}`;
      } else if (
        ev.type === 'service_status' &&
        typeof data.host_name === 'string' &&
        typeof data.description === 'string' &&
        data.host_name &&
        data.description
      ) {
        dedupKey = `s:${data.host_name}\0${data.description}`;
      }
      if (!dedupKey) {
        ordered.push(ev);
        continue;
      }
      const prev = coalesced.get(dedupKey);
      if (!prev) {
        const copy: StreamEvent = { ...ev, data: { ...data } };
        coalesced.set(dedupKey, copy);
        ordered.push(copy);
      } else {
        const prevData = prev.data ?? {};
        const mergedTransitioned =
          prevData.transitioned === true || data.transitioned === true;
        prev.timestamp = ev.timestamp;
        prev.source = ev.source;
        prev.data = { ...prevData, ...data };
        if (mergedTransitioned) {
          prev.data.transitioned = true;
        }
        if (prev.long_output_changed === true || ev.long_output_changed === true) {
          prev.long_output_changed = true;
        }
        if (ev.long_output_sha256) {
          prev.long_output_sha256 = ev.long_output_sha256;
        }
      }
    }

    const recent: StreamEvent[] = [];
    const keysToCoalesce: string[][] = [];
    for (const ev of ordered) {
      if (ev.type !== 'perfdata') {
        recent.push(ev);
      }
      if (this.queryClient) {
        const ks = patchCacheFromStreamEvent(this.queryClient, ev);
        if (ks.length > 0) {
          keysToCoalesce.push(...ks);
        }
      }
    }
    if (recent.length > 0) {
      this.events = [...recent.reverse(), ...this.events].slice(0, MAX_RECENT_EVENTS);
      for (const listener of this.eventListeners) {
        listener();
      }
    }
    if (keysToCoalesce.length > 0) {
      this.scheduleCoalescedRefetch(keysToCoalesce);
    }
  }

  private enqueueUpdate(ev: StreamEvent): void {
    if (ev.type === 'initial_sync') {
      this.pendingUpdates.push(ev);
      this.flushPendingUpdates();
      return;
    }
    if (this.updateBatchTimer === null) {
      // Leading-edge apply keeps single events immediate while coalescing bursts over 150ms.
      this.pendingUpdates.push(ev);
      this.flushPendingUpdates();
      this.updateBatchTimer = setTimeout(() => {
        this.updateBatchTimer = null;
        if (this.pendingUpdates.length > 0) {
          this.flushPendingUpdates();
        }
      }, UPDATE_BATCH_MS);
      return;
    }
    this.pendingUpdates.push(ev);
  }

  private flushCoalescedRefetch(): void {
    if (this.debounceTimer !== null) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = null;
    }
    if (this.maxWaitTimer !== null) {
      clearTimeout(this.maxWaitTimer);
      this.maxWaitTimer = null;
    }
    const qc = this.queryClient;
    const toFlush = Array.from(this.pendingKeys.values());
    this.pendingKeys.clear();
    if (!qc) return;
    for (const queryKey of toFlush) {
      void qc.invalidateQueries({ queryKey, refetchType: 'active' });
    }
  }

  private scheduleCoalescedRefetch(keys: string[][]): void {
    if (keys.length === 0) return;
    for (const key of keys) {
      this.pendingKeys.set(JSON.stringify(key), key);
    }
    if (this.debounceTimer !== null) {
      clearTimeout(this.debounceTimer);
    }
    // Debounce 500ms with a 2000ms maxWait ceiling so continuous streams never starve refreshes.
    this.debounceTimer = setTimeout(() => {
      this.flushCoalescedRefetch();
    }, COALESCE_DEBOUNCE_MS);
    if (this.maxWaitTimer === null) {
      this.maxWaitTimer = setTimeout(() => {
        this.flushCoalescedRefetch();
      }, COALESCE_MAX_WAIT_MS);
    }
  }

  private scheduleResync(): void {
    if (this.resyncTimer !== null) return;
    const delay =
      RESYNC_JITTER_MIN_MS +
      Math.floor(Math.random() * (RESYNC_JITTER_MAX_MS - RESYNC_JITTER_MIN_MS + 1));
    this.resyncTimer = setTimeout(() => {
      this.resyncTimer = null;
      if (this.closed || !this.queryClient) return;
      for (const queryKey of RESYNC_QUERY_KEYS) {
        void this.queryClient.invalidateQueries({ queryKey, refetchType: 'active' });
      }
    }, delay);
  }

  private clearEvents(): void {
    this.events = [];
    this.lastEventId = '';
    for (const listener of this.eventListeners) {
      listener();
    }
  }

  private handleUnauthorized(): void {
    this.connectEpoch += 1;
    this.closed = true;
    this.clearTimers();
    this.closeSource();
    this.clearEvents();
    this.setStatus('unauthorized');
    clearSession();
    window.dispatchEvent(new Event('shinken:unauthorized'));
  }

  private clearTimers(): void {
    if (this.reconnectTimer !== null) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.updateBatchTimer !== null) {
      clearTimeout(this.updateBatchTimer);
      this.updateBatchTimer = null;
    }
    this.pendingUpdates = [];
    if (this.debounceTimer !== null) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = null;
    }
    if (this.maxWaitTimer !== null) {
      clearTimeout(this.maxWaitTimer);
      this.maxWaitTimer = null;
    }
    if (this.resyncTimer !== null) {
      clearTimeout(this.resyncTimer);
      this.resyncTimer = null;
    }
    this.pendingKeys.clear();
  }

  private closeSource(): void {
    if (this.source) {
      this.source.close();
      this.source = null;
    }
  }

  private scheduleReconnect(): void {
    if (this.closed) return;
    if (this.reconnectTimer !== null) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    this.setStatus('reconnecting');
    const delay = computeBackoffMs(this.attempt);
    this.attempt += 1;
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      void this.connect();
    }, delay);
  }

  private async buildStreamUrl(epoch: number): Promise<string | null> {
    this.usingCookieFallback = false;
    const qs = new URLSearchParams();
    if (this.lastEventId) {
      qs.set('last_event_id', this.lastEventId);
    }

    // Request a single-use short-lived SSE ticket (NEVER put raw JWTs in ?token=).
    // Also deterministically detects HTTP 401 before opening EventSource.
    try {
      const ticketRes = await api.createStreamTicket();
      if (this.closed || epoch !== this.connectEpoch) return null;
      if (ticketRes?.ticket) {
        qs.set('ticket', ticketRes.ticket);
      }
    } catch (err) {
      if (this.closed || epoch !== this.connectEpoch) return null;
      if (err instanceof ApiError && err.status === 401) {
        this.handleUnauthorized();
        return null;
      }
      // If ticket endpoint is unavailable (404/405/501), fall back to HttpOnly cookie auth directly.
      if (!(err instanceof ApiError && (err.status === 404 || err.status === 405 || err.status === 501))) {
        throw err;
      }
      this.usingCookieFallback = true;
    }

    const queryStr = qs.toString();
    return queryStr ? `/api/v1/stream?${queryStr}` : '/api/v1/stream';
  }

  private async connect(): Promise<void> {
    if (this.closed) return;
    if (typeof EventSource === 'undefined') {
      this.setStatus('disconnected');
      return;
    }

    const epoch = ++this.connectEpoch;
    let url: string | null;
    try {
      url = await this.buildStreamUrl(epoch);
    } catch {
      if (this.closed || epoch !== this.connectEpoch) return;
      this.scheduleReconnect();
      return;
    }
    if (!url || this.closed || epoch !== this.connectEpoch) return;

    this.closeSource();
    const source = new EventSource(url, { withCredentials: true });
    this.source = source;

    source.addEventListener('connected', () => {
      if (this.closed || this.source !== source || epoch !== this.connectEpoch) return;
      this.attempt = 0;
      this.setStatus('live');
    });

    source.addEventListener('update', (rawEv) => {
      if (this.closed || this.source !== source || epoch !== this.connectEpoch) return;
      const ev = rawEv as MessageEvent<string>;
      this.attempt = 0;
      this.setStatus('live');
      if (ev.lastEventId) {
        this.lastEventId = ev.lastEventId;
      }
      try {
        const parsed = JSON.parse(ev.data) as StreamEvent;
        this.enqueueUpdate(parsed);
      } catch {
        // ignore malformed JSON frame
      }
    });

    source.addEventListener('resync', () => {
      if (this.closed || this.source !== source || epoch !== this.connectEpoch) return;
      this.attempt = 0;
      this.lastEventId = '';
      this.setStatus('live');
      this.flushPendingUpdates();
      this.scheduleResync();
    });

    source.addEventListener('session_expired', () => {
      if (this.source !== source || epoch !== this.connectEpoch) return;
      this.handleUnauthorized();
    });

    source.onerror = () => {
      if (this.closed || this.source !== source || epoch !== this.connectEpoch) return;
      this.closeSource();
      if (this.usingCookieFallback) {
        void api
          .session()
          .then((res) => {
            if (this.closed || epoch !== this.connectEpoch) return;
            if (!res?.authenticated) {
              this.handleUnauthorized();
              return;
            }
            this.scheduleReconnect();
          })
          .catch((err) => {
            if (this.closed || epoch !== this.connectEpoch) return;
            if (err instanceof ApiError && err.status === 401) {
              this.handleUnauthorized();
              return;
            }
            this.scheduleReconnect();
          });
        return;
      }
      this.scheduleReconnect();
    };
  }

  start(queryClient: QueryClient): void {
    this.queryClient = queryClient;
    this.activeSubscribers += 1;
    if (!this.closed) return;
    this.closed = false;
    this.attempt = 0;
    this.setStatus('connecting');
    void this.connect();
  }

  stop(): void {
    this.activeSubscribers = Math.max(0, this.activeSubscribers - 1);
    if (this.activeSubscribers > 0) return;
    this.connectEpoch += 1;
    this.closed = true;
    this.usingCookieFallback = false;
    this.clearTimers();
    this.closeSource();
    this.clearEvents();
    this.setStatus('disconnected');
  }

  resetForTests(): void {
    this.activeSubscribers = 0;
    this.connectEpoch += 1;
    this.closed = true;
    this.usingCookieFallback = false;
    this.clearTimers();
    this.closeSource();
    this.status = 'disconnected';
    this.events = [];
    this.lastEventId = '';
    this.attempt = 0;
    this.queryClient = null;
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
