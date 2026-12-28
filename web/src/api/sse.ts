// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useSyncExternalStore } from 'react';
import { useQueryClient, type QueryClient } from '@tanstack/react-query';
import { ApiError, api, clearSession } from './client';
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
const COALESCE_DEBOUNCE_MS = 1500;
const BASE_BACKOFF_MS = 1000;
const MAX_BACKOFF_MS = 30_000;

/**
 * Exponential backoff (1s -> 30s) with +/-25% jitter to avoid thundering-herd reconnects.
 */
export function computeBackoffMs(attempt: number, rng: () => number = Math.random): number {
  const safeAttempt = Math.max(0, Math.min(attempt, 10));
  const base = Math.min(MAX_BACKOFF_MS, BASE_BACKOFF_MS * 2 ** safeAttempt);
  const jitterFactor = 0.75 + rng() * 0.5; // [0.75, 1.25]
  return Math.max(BASE_BACKOFF_MS, Math.min(MAX_BACKOFF_MS, Math.round(base * jitterFactor)));
}

function isPaginatedHosts(value: unknown): value is PaginatedResponse<HostStatus> {
  return (
    typeof value === 'object' &&
    value !== null &&
    'items' in value &&
    Array.isArray((value as PaginatedResponse<HostStatus>).items)
  );
}

function isPaginatedServices(value: unknown): value is PaginatedResponse<ServiceStatus> {
  return (
    typeof value === 'object' &&
    value !== null &&
    'items' in value &&
    Array.isArray((value as PaginatedResponse<ServiceStatus>).items)
  );
}

function hasTransition(
  prev: { state?: number; acknowledged?: boolean; in_downtime?: boolean },
  patch: { state?: number; acknowledged?: boolean; in_downtime?: boolean },
): boolean {
  return (
    (patch.state !== undefined && patch.state !== prev.state) ||
    (patch.acknowledged !== undefined && patch.acknowledged !== prev.acknowledged) ||
    (patch.in_downtime !== undefined && patch.in_downtime !== prev.in_downtime)
  );
}

function queryMatchesHostFilter(
  params: unknown,
  patch: Partial<HostStatus>,
): boolean {
  if (typeof params !== 'object' || params === null) return false;
  const f = params as { state?: string; problem?: boolean; unhandled?: boolean };
  if (f.state && patch.state !== undefined) {
    if (hostStateName(patch.state).toUpperCase() === f.state.toUpperCase()) return true;
  }
  if (f.problem && patch.is_problem) return true;
  if (f.unhandled && patch.is_problem && !patch.acknowledged && !patch.in_downtime) return true;
  return false;
}

function queryMatchesServiceFilter(
  params: unknown,
  patch: Partial<ServiceStatus>,
): boolean {
  if (typeof params !== 'object' || params === null) return false;
  const f = params as { state?: string; problem?: boolean; unhandled?: boolean };
  if (f.state && patch.state !== undefined) {
    if (serviceStateName(patch.state).toUpperCase() === f.state.toUpperCase()) return true;
  }
  if (f.problem && patch.is_problem) return true;
  if (f.unhandled && patch.is_problem && !patch.acknowledged && !patch.in_downtime) return true;
  return false;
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
      let transitioned = false;
      if (hostName) {
        const patch = data as Partial<HostStatus>;
        let foundInAnyList = false;
        let matchesFilteredMissing = false;
        for (const [key, val] of queryClient.getQueriesData<
          PaginatedResponse<HostStatus> | HostStatus[]
        >({ queryKey: ['hosts'] })) {
          const items = Array.isArray(val) ? val : isPaginatedHosts(val) ? val.items : [];
          const existing = items.find((h) => h.name === hostName);
          if (existing) {
            foundInAnyList = true;
            if (hasTransition(existing, patch)) {
              transitioned = true;
            }
          } else if (queryMatchesHostFilter(key[1], patch)) {
            matchesFilteredMissing = true;
          }
        }
        const detailCached = queryClient.getQueryData<{ host: HostStatus } & Record<string, unknown>>(
          ['host', hostName],
        );
        if (detailCached?.host && hasTransition(detailCached.host, patch)) {
          transitioned = true;
        }
        if (!foundInAnyList && matchesFilteredMissing) {
          transitioned = true;
        }

        queryClient.setQueriesData<PaginatedResponse<HostStatus> | HostStatus[]>(
          { queryKey: ['hosts'] },
          (old) => {
            if (!old) return old;
            if (Array.isArray(old)) {
              let changed = false;
              const next = old.map((h) => {
                if (h.name !== hostName) return h;
                changed = true;
                return { ...h, ...patch };
              });
              return changed ? next : old;
            }
            if (isPaginatedHosts(old)) {
              let changed = false;
              const nextItems = old.items.map((h) => {
                if (h.name !== hostName) return h;
                changed = true;
                return { ...h, ...patch };
              });
              return changed ? { ...old, items: nextItems } : old;
            }
            return old;
          },
        );
        queryClient.setQueryData<{ host: HostStatus } & Record<string, unknown>>(
          ['host', hostName],
          (old) => (old ? { ...old, host: { ...old.host, ...patch } } : old),
        );
      }
      return transitioned
        ? [['overview'], ['problems'], ['hosts'], ['history'], ['impact-graph']]
        : [['overview'], ['problems']];
    }

    case 'service_status': {
      const hostName = typeof data.host_name === 'string' ? data.host_name : '';
      const desc = typeof data.description === 'string' ? data.description : '';
      let transitioned = false;
      if (hostName && desc) {
        const patch = data as Partial<ServiceStatus>;
        let foundInAnyList = false;
        let matchesFilteredMissing = false;
        for (const [key, val] of queryClient.getQueriesData<
          PaginatedResponse<ServiceStatus> | ServiceStatus[]
        >({ queryKey: ['services'] })) {
          const items = Array.isArray(val) ? val : isPaginatedServices(val) ? val.items : [];
          const existing = items.find((s) => s.host_name === hostName && s.description === desc);
          if (existing) {
            foundInAnyList = true;
            if (hasTransition(existing, patch)) {
              transitioned = true;
            }
          } else if (queryMatchesServiceFilter(key[1], patch)) {
            matchesFilteredMissing = true;
          }
        }
        const detailCached = queryClient.getQueryData<
          { service: ServiceStatus } & Record<string, unknown>
        >(['service', hostName, desc]);
        if (detailCached?.service && hasTransition(detailCached.service, patch)) {
          transitioned = true;
        }
        if (!foundInAnyList && matchesFilteredMissing) {
          transitioned = true;
        }

        queryClient.setQueriesData<PaginatedResponse<ServiceStatus> | ServiceStatus[]>(
          { queryKey: ['services'] },
          (old) => {
            if (!old) return old;
            if (Array.isArray(old)) {
              let changed = false;
              const next = old.map((s) => {
                if (s.host_name !== hostName || s.description !== desc) return s;
                changed = true;
                return { ...s, ...patch };
              });
              return changed ? next : old;
            }
            if (isPaginatedServices(old)) {
              let changed = false;
              const nextItems = old.items.map((s) => {
                if (s.host_name !== hostName || s.description !== desc) return s;
                changed = true;
                return { ...s, ...patch };
              });
              return changed ? { ...old, items: nextItems } : old;
            }
            return old;
          },
        );
        queryClient.setQueryData<{ service: ServiceStatus } & Record<string, unknown>>(
          ['service', hostName, desc],
          (old) => (old ? { ...old, service: { ...old.service, ...patch } } : old),
        );
        queryClient.setQueryData<{ services?: ServiceStatus[] } & Record<string, unknown>>(
          ['host', hostName],
          (old) => {
            if (!old || !Array.isArray(old.services)) return old;
            let changed = false;
            const nextServices = old.services.map((s) => {
              if (s.description !== desc) return s;
              changed = true;
              return { ...s, ...patch };
            });
            return changed ? { ...old, services: nextServices } : old;
          },
        );
      }
      return transitioned
        ? [['overview'], ['problems'], ['services'], ['history'], ['impact-graph']]
        : [['overview'], ['problems']];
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
  private debounceTimer: ReturnType<typeof setTimeout> | null = null;
  private pendingKeys = new Map<string, string[]>();
  private lastEventId = '';
  private attempt = 0;
  private closed = true;
  private connectEpoch = 0;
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

  private pushEvent(ev: StreamEvent): void {
    this.events = [ev, ...this.events].slice(0, MAX_RECENT_EVENTS);
    for (const listener of this.eventListeners) {
      listener();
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
    // Trailing 1500ms debounce so burst updates coalesce into a single aggregate refresh.
    this.debounceTimer = setTimeout(() => {
      this.debounceTimer = null;
      const qc = this.queryClient;
      const toFlush = Array.from(this.pendingKeys.values());
      this.pendingKeys.clear();
      if (!qc) return;
      for (const queryKey of toFlush) {
        void qc.invalidateQueries({ queryKey, refetchType: 'active' });
      }
    }, COALESCE_DEBOUNCE_MS);
  }

  private handleUnauthorized(): void {
    this.connectEpoch += 1;
    this.closed = true;
    this.clearTimers();
    this.closeSource();
    this.setStatus('unauthorized');
    clearSession();
    window.dispatchEvent(new Event('shinken:unauthorized'));
  }

  private clearTimers(): void {
    if (this.reconnectTimer !== null) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.debounceTimer !== null) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = null;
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
        if (parsed.type !== 'perfdata') {
          this.pushEvent(parsed);
        }
        if (this.queryClient) {
          const keysToCoalesce = patchCacheFromStreamEvent(this.queryClient, parsed);
          this.scheduleCoalescedRefetch(keysToCoalesce);
        }
      } catch {
        // ignore malformed JSON frame
      }
    });

    source.addEventListener('resync', () => {
      if (this.closed || this.source !== source || epoch !== this.connectEpoch) return;
      this.attempt = 0;
      this.setStatus('live');
      if (this.queryClient) {
        for (const queryKey of [
          ['overview'],
          ['problems'],
          ['hosts'],
          ['services'],
          ['history'],
          ['impact-graph'],
        ]) {
          void this.queryClient.invalidateQueries({ queryKey, refetchType: 'active' });
        }
      }
    });

    source.addEventListener('session_expired', () => {
      if (this.source !== source || epoch !== this.connectEpoch) return;
      this.handleUnauthorized();
    });

    source.onerror = () => {
      if (this.closed || this.source !== source || epoch !== this.connectEpoch) return;
      this.closeSource();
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
    this.clearTimers();
    this.closeSource();
    this.setStatus('disconnected');
  }

  resetForTests(): void {
    this.activeSubscribers = 0;
    this.connectEpoch += 1;
    this.closed = true;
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
