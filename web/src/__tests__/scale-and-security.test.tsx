// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { QueryClient, QueryClientProvider, type InfiniteData } from '@tanstack/react-query';
import { ApiError, api, clearSession } from '../api/client';
import { exploreApi } from '../api/explore';
import { cancelPendingCommandSettle } from '../api/queryKeys';
import { computeBackoffMs, liveStreamStore, patchCacheFromStreamEvent } from '../api/sse';
import type { AuthUser, HostStatus, ImpactGraphData, PaginatedResponse, ServiceStatus } from '../api/types';
import { ErrorBoundary } from '../components/ErrorBoundary';
import { ProblemsPage } from '../pages/ProblemsPage';
import { HostsPage } from '../pages/HostsPage';
import { ImpactGraph } from '../components/ImpactGraph';
import { computeZoomAroundPointer, screenToWorldCoords } from '../components/impactGraphMath';
import { TopologyPage } from '../pages/TopologyPage';
import { ConfigFileEditor } from '../components/ConfigFileEditor';
import { LoginPage } from '../pages/LoginPage';
import { PerfdataChart } from '../components/PerfdataChart';
import { HostDetailPage } from '../pages/HostDetailPage';
import { CommandModal } from '../components/CommandModals';
import { Layout } from '../components/Layout';

const adminUser: AuthUser = {
  id: 1,
  username: 'admin',
  role: 'admin',
  display_name: 'Cluster Admin',
};

function renderWithProviders(
  ui: React.ReactElement,
  initialEntries: string[] = ['/'],
  qc?: QueryClient,
) {
  const client =
    qc ??
    new QueryClient({
      defaultOptions: {
        queries: { retry: false },
      },
    });
  return {
    qc: client,
    ...render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={initialEntries}>{ui}</MemoryRouter>
      </QueryClientProvider>,
    ),
  };
}

class MockEventSource {
  static instances: MockEventSource[] = [];
  url: string;
  withCredentials: boolean;
  closed = false;
  onerror: ((ev: Event) => void) | null = null;
  private listeners = new Map<string, Set<(ev: Event) => void>>();

  constructor(url: string, init?: EventSourceInit) {
    this.url = url;
    this.withCredentials = Boolean(init?.withCredentials);
    MockEventSource.instances.push(this);
  }

  addEventListener(type: string, cb: (ev: Event) => void): void {
    let set = this.listeners.get(type);
    if (!set) {
      set = new Set();
      this.listeners.set(type, set);
    }
    set.add(cb);
  }

  emit(type: string, data: string, lastEventId = ''): void {
    const ev = new MessageEvent(type, { data, lastEventId });
    const set = this.listeners.get(type);
    if (set) {
      for (const cb of set) cb(ev);
    }
  }

  triggerError(): void {
    this.onerror?.(new Event('error'));
  }

  close(): void {
    this.closed = true;
  }
}

function makeHost(i: number, overrides: Partial<HostStatus> = {}): HostStatus {
  return {
    name: `host-${String(i).padStart(4, '0')}`,
    alias: `Host ${i}`,
    address: `10.0.${Math.floor(i / 250)}.${(i % 250) + 1}`,
    realm: 'EU',
    state: 0,
    state_type: 1,
    attempt: 1,
    max_attempts: 3,
    output: 'PING OK',
    latency_ms: 0.5,
    execution_time_ms: 2.3,
    flapping: false,
    percent_state_change: 0,
    acknowledged: false,
    in_downtime: false,
    active_checks_enabled: true,
    passive_checks_enabled: true,
    notifications_enabled: true,
    business_impact: 3,
    effective_business_impact: 3,
    is_problem: false,
    is_impact: false,
    updated_at: '2026-12-28T12:00:00Z',
    ...overrides,
  };
}

function makeService(host: string, desc: string, overrides: Partial<ServiceStatus> = {}): ServiceStatus {
  return {
    host_name: host,
    description: desc,
    display_name: desc,
    realm: 'EU',
    state: 0,
    state_type: 1,
    attempt: 1,
    max_attempts: 3,
    output: 'HTTP OK',
    latency_ms: 0.4,
    execution_time_ms: 5.1,
    flapping: false,
    percent_state_change: 0,
    acknowledged: false,
    in_downtime: false,
    active_checks_enabled: true,
    passive_checks_enabled: true,
    notifications_enabled: true,
    business_impact: 3,
    effective_business_impact: 3,
    is_problem: false,
    is_impact: false,
    updated_at: '2026-12-28T12:00:00Z',
    ...overrides,
  };
}

beforeEach(() => {
  MockEventSource.instances = [];
  liveStreamStore.resetForTests();
});

afterEach(() => {
  liveStreamStore.resetForTests();
  cancelPendingCommandSettle();
  vi.useRealTimers();
  vi.restoreAllMocks();
  clearSession();
});

describe('SSE store, cache patching, ticket auth, 401 stop, and backoff', () => {
  it('computes exponential backoff with jitter bounded between 1s and 30s', () => {
    expect(computeBackoffMs(0, () => 0.5)).toBe(1000);
    expect(computeBackoffMs(1, () => 0.5)).toBe(2000);
    expect(computeBackoffMs(2, () => 0.5)).toBe(4000);
    expect(computeBackoffMs(6, () => 0.5)).toBe(30_000);
    expect(computeBackoffMs(10, () => 1)).toBe(30_000);
    expect(computeBackoffMs(0, () => 0)).toBeGreaterThanOrEqual(1000);
  });

  it('patches host_status and service_status in place, invalidating lists/history/graph only on transitions', () => {
    const qc = new QueryClient();
    const hostPage: PaginatedResponse<HostStatus> = {
      items: [makeHost(1, { name: 'web-01', state: 0, output: 'PING OK' })],
      total: 1,
      limit: 100,
    };
    const svcPage: PaginatedResponse<ServiceStatus> = {
      items: [makeService('web-01', 'HTTP', { state: 0, output: 'HTTP 200' })],
      total: 1,
      limit: 100,
    };
    qc.setQueryData(['hosts', { limit: 100 }], hostPage);
    qc.setQueryData(['services', { limit: 100 }], svcPage);

    // Steady-state heartbeat (no state/state_type/ack/downtime/is_problem/is_impact/flapping change)
    // must NOT trigger aggregate refetches.
    const steadyKeys = patchCacheFromStreamEvent(qc, {
      type: 'host_status',
      source: 'sched-1',
      timestamp: '2026-12-28T12:00:30Z',
      data: { name: 'web-01', state: 0, output: 'PING OK 1.2ms' },
    });
    expect(steadyKeys).toEqual([]);

    const expectedHostTransitionKeys = [
      ['overview'],
      ['problems'],
      ['hosts'],
      ['history'],
      ['impact-graph'],
      ['weather'],
      ['explore'],
      ['problem-groups'],
      ['diagnosis'],
      ['event-console'],
      ['portal-problems'],
      ['portal-events'],
      ['portal-sla'],
    ];
    const expectedServiceTransitionKeys = [
      ['overview'],
      ['problems'],
      ['services'],
      ['history'],
      ['impact-graph'],
      ['weather'],
      ['explore'],
      ['problem-groups'],
      ['diagnosis'],
      ['event-console'],
      ['portal-problems'],
      ['portal-events'],
      ['portal-sla'],
    ];

    // Flapping / state_type / is_impact changes count as transitions
    expect(
      patchCacheFromStreamEvent(qc, {
        type: 'host_status',
        source: 'sched-1',
        timestamp: '2026-12-28T12:00:45Z',
        data: { name: 'web-01', flapping: true },
      }),
    ).toEqual(expectedHostTransitionKeys);

    // Real state transition invalidates hosts/history/impact-graph via coalesced debounce
    const hostKeys = patchCacheFromStreamEvent(qc, {
      type: 'host_status',
      source: 'sched-1',
      timestamp: '2026-12-28T12:01:00Z',
      data: { name: 'web-01', state: 1, output: 'PING CRITICAL', is_problem: true },
    });
    expect(hostKeys).toEqual(expectedHostTransitionKeys);

    const updatedHosts = qc.getQueryData<PaginatedResponse<HostStatus>>(['hosts', { limit: 100 }]);
    expect(updatedHosts?.items[0]?.state).toBe(1);
    expect(updatedHosts?.items[0]?.output).toBe('PING CRITICAL');
    expect(updatedHosts?.items[0]?.is_problem).toBe(true);

    // InfiniteData<PaginatedResponse<T>> patching updates items on "Load More" pages
    const infHosts: InfiniteData<PaginatedResponse<HostStatus>> = {
      pages: [
        { items: [makeHost(1, { name: 'page1-host', state: 0 })], total: 2, limit: 1, next_cursor: 'p2' },
        { items: [makeHost(2, { name: 'page2-host', state: 0 })], total: 2, limit: 1 },
      ],
      pageParams: ['', 'p2'],
    };
    const infSvcs: InfiniteData<PaginatedResponse<ServiceStatus>> = {
      pages: [
        { items: [makeService('page1-host', 'SSH', { state: 0 })], total: 2, limit: 1, next_cursor: 'p2' },
        { items: [makeService('page2-host', 'HTTP', { state: 0 })], total: 2, limit: 1 },
      ],
      pageParams: ['', 'p2'],
    };
    qc.setQueryData(['hosts', { infinite: true }], infHosts);
    qc.setQueryData(['services', { infinite: true }], infSvcs);

    const infHostKeys = patchCacheFromStreamEvent(qc, {
      type: 'host_status',
      source: 'sched-1',
      timestamp: '2026-12-28T12:01:02Z',
      data: { name: 'page2-host', state: 1, output: 'DOWN on page 2' },
    });
    expect(infHostKeys).toEqual(expectedHostTransitionKeys);
    const patchedInfHosts = qc.getQueryData<InfiniteData<PaginatedResponse<HostStatus>>>([
      'hosts',
      { infinite: true },
    ]);
    expect(patchedInfHosts?.pages[1]?.items[0]?.state).toBe(1);
    expect(patchedInfHosts?.pages[1]?.items[0]?.output).toBe('DOWN on page 2');

    // Routine unchanged check on page 2 returns []
    expect(
      patchCacheFromStreamEvent(qc, {
        type: 'host_status',
        source: 'sched-1',
        timestamp: '2026-12-28T12:01:03Z',
        data: { name: 'page2-host', state: 1, output: 'Still DOWN' },
      }),
    ).toEqual([]);

    const infSvcKeys = patchCacheFromStreamEvent(qc, {
      type: 'service_status',
      source: 'sched-1',
      timestamp: '2026-12-28T12:01:04Z',
      data: { host_name: 'page2-host', description: 'HTTP', state_type: 0, output: 'SOFT warn' },
    });
    expect(infSvcKeys).toEqual(expectedServiceTransitionKeys);
    const patchedInfSvcs = qc.getQueryData<InfiniteData<PaginatedResponse<ServiceStatus>>>([
      'services',
      { infinite: true },
    ]);
    expect(patchedInfSvcs?.pages[1]?.items[0]?.state_type).toBe(0);
    expect(patchedInfSvcs?.pages[1]?.items[0]?.output).toBe('SOFT warn');

    // Explicit transitioned: true flag also triggers invalidation
    expect(
      patchCacheFromStreamEvent(qc, {
        type: 'service_status',
        source: 'sched-1',
        timestamp: '2026-12-28T12:01:04Z',
        data: { host_name: 'unknown-host', description: 'Ping', transitioned: true },
      }),
    ).toEqual(expectedServiceTransitionKeys);

    const svcKeys = patchCacheFromStreamEvent(qc, {
      type: 'service_status',
      source: 'sched-1',
      timestamp: '2026-12-28T12:01:05Z',
      data: { host_name: 'web-01', description: 'HTTP', state: 2, output: 'HTTP 503' },
    });
    expect(svcKeys).toEqual(expectedServiceTransitionKeys);

    const updatedSvcs = qc.getQueryData<PaginatedResponse<ServiceStatus>>(['services', { limit: 100 }]);
    expect(updatedSvcs?.items[0]?.state).toBe(2);
    expect(updatedSvcs?.items[0]?.output).toBe('HTTP 503');

    // perfdata frame coalesce-invalidates ['perfdata'] and ['portal-perfdata-batch']
    expect(
      patchCacheFromStreamEvent(qc, {
        type: 'perfdata',
        source: 'sched-1',
        timestamp: '2026-12-28T12:01:06Z',
        data: {},
      }),
    ).toEqual([['perfdata'], ['portal-perfdata-batch']]);
  });

  it('guards createStreamTicket with monotonic connectEpoch and clears duplicate reconnect timers', async () => {
    vi.useFakeTimers();
    const origES = globalThis.EventSource;
    Object.defineProperty(globalThis, 'EventSource', {
      value: MockEventSource,
      configurable: true,
      writable: true,
    });

    try {
      const qc = new QueryClient();
      let resolveFirstTicket!: (v: { ticket: string }) => void;
      const firstTicketPromise = new Promise<{ ticket: string }>((res) => {
        resolveFirstTicket = res;
      });
      const ticketSpy = vi
        .spyOn(api, 'createStreamTicket')
        .mockResolvedValue({ ticket: 'reconnect-ticket' })
        .mockReturnValueOnce(firstTicketPromise)
        .mockResolvedValueOnce({ ticket: 'fresh-ticket' });

      // Start -> stop -> start while first ticket request is still in-flight
      liveStreamStore.start(qc);
      liveStreamStore.stop();
      liveStreamStore.start(qc);
      await vi.advanceTimersByTimeAsync(0);

      expect(ticketSpy).toHaveBeenCalledTimes(2);
      expect(MockEventSource.instances).toHaveLength(1);
      const activeES = MockEventSource.instances[0];
      if (!activeES) throw new Error('Expected active EventSource instance');
      expect(activeES.url).toBe('/api/v1/stream?ticket=fresh-ticket');

      // Resolving the stale ticket from epoch 1 must NOT replace or close activeES
      resolveFirstTicket({ ticket: 'stale-ticket' });
      await vi.advanceTimersByTimeAsync(0);
      expect(MockEventSource.instances).toHaveLength(1);
      expect(activeES.closed).toBe(false);

      // Multiple errors before timer fires must only schedule one reconnect attempt
      const callsBeforeErr = ticketSpy.mock.calls.length;
      const storePriv = liveStreamStore as unknown as { scheduleReconnect: () => void };
      storePriv.scheduleReconnect();
      storePriv.scheduleReconnect();
      await vi.advanceTimersByTimeAsync(35_000);
      expect(ticketSpy.mock.calls.length).toBe(callsBeforeErr + 1);
    } finally {
      Object.defineProperty(globalThis, 'EventSource', {
        value: origES,
        configurable: true,
        writable: true,
      });
    }
  });

  it('connects using single-use ticket, enforces 500ms debounce + 2000ms maxWait, jittered resync, and stops on 401/session_expired', async () => {
    vi.useFakeTimers();
    const origES = globalThis.EventSource;
    Object.defineProperty(globalThis, 'EventSource', {
      value: MockEventSource,
      configurable: true,
      writable: true,
    });

    try {
      const qc = new QueryClient();
      qc.setQueryData(['hosts', { state: 'DOWN' }], { items: [], total: 0, limit: 100 });
      const invalidateSpy = vi.spyOn(qc, 'invalidateQueries').mockResolvedValue(undefined);
      const ticketSpy = vi.spyOn(api, 'createStreamTicket').mockResolvedValue({
        ticket: 'single-use-xyz',
        expires_at: '2026-12-28T12:00:30Z',
      });

      liveStreamStore.start(qc);
      await vi.advanceTimersByTimeAsync(0);

      expect(ticketSpy).toHaveBeenCalledTimes(1);
      expect(MockEventSource.instances).toHaveLength(1);
      const es = MockEventSource.instances[0];
      if (!es) throw new Error('Expected EventSource instance');
      expect(es.url).toBe('/api/v1/stream?ticket=single-use-xyz');
      expect(es.url).not.toContain('token=');
      expect(es.withCredentials).toBe(true);

      es.emit('connected', '{"status":"live"}');
      expect(liveStreamStore.getStatus()).toBe('live');

      // 500ms debounce coalesces a transition update
      es.emit(
        'update',
        JSON.stringify({
          type: 'host_status',
          source: 'sched-1',
          timestamp: '2026-12-28T12:01:00Z',
          data: { name: 'web-01', state: 1, transitioned: true },
        }),
        '42',
      );
      expect(liveStreamStore.getLastEventId()).toBe('42');
      await vi.advanceTimersByTimeAsync(400);
      expect(invalidateSpy).not.toHaveBeenCalled();

      await vi.advanceTimersByTimeAsync(150);
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['overview'], refetchType: 'active' });
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['problems'], refetchType: 'active' });
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['hosts'], refetchType: 'active' });
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['history'], refetchType: 'active' });
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['impact-graph'], refetchType: 'active' });

      // maxWait=2000ms prevents starvation when transitions arrive continuously every 300ms
      invalidateSpy.mockClear();
      for (let i = 0; i < 7; i += 1) {
        es.emit(
          'update',
          JSON.stringify({
            type: 'host_status',
            source: 'sched-1',
            timestamp: `2026-12-28T12:01:0${i}Z`,
            data: { name: `burst-${i}`, state: 1, transitioned: true },
          }),
          String(50 + i),
        );
        await vi.advanceTimersByTimeAsync(300);
      }
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['overview'], refetchType: 'active' });

      // event: resync clears lastEventId and invalidates behind 100-500ms jitter
      invalidateSpy.mockClear();
      vi.spyOn(Math, 'random').mockReturnValue(0.5);
      es.emit('resync', '{"reason":"slow_consumer"}');
      expect(liveStreamStore.getLastEventId()).toBe('');
      await vi.advanceTimersByTimeAsync(90);
      expect(invalidateSpy).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(450);
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['overview'], refetchType: 'active' });
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['impact-graph'], refetchType: 'active' });
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['global-search-hosts'], refetchType: 'active' });
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['global-search-services'], refetchType: 'active' });

      // session_expired terminates cleanly and fires fushinban:unauthorized without reconnecting
      const unauthHandler = vi.fn();
      window.addEventListener('fushinban:unauthorized', unauthHandler);
      es.emit('session_expired', '{"reason":"token_expired"}');
      expect(es.closed).toBe(true);
      expect(liveStreamStore.getStatus()).toBe('unauthorized');
      expect(unauthHandler).toHaveBeenCalledTimes(1);

      await vi.advanceTimersByTimeAsync(10_000);
      expect(MockEventSource.instances).toHaveLength(1);

      // Fresh start when ticket endpoint returns HTTP 401 stops immediately (no infinite reconnect loop)
      liveStreamStore.resetForTests();
      MockEventSource.instances = [];
      ticketSpy.mockRejectedValueOnce(new ApiError(401, 'unauthorized'));
      liveStreamStore.start(qc);
      await vi.advanceTimersByTimeAsync(0);

      expect(liveStreamStore.getStatus()).toBe('unauthorized');
      expect(MockEventSource.instances).toHaveLength(0);
      expect(unauthHandler).toHaveBeenCalledTimes(2);
      await vi.advanceTimersByTimeAsync(35_000);
      expect(ticketSpy).toHaveBeenCalledTimes(2);

      window.removeEventListener('fushinban:unauthorized', unauthHandler);
    } finally {
      Object.defineProperty(globalThis, 'EventSource', {
        value: origES,
        configurable: true,
        writable: true,
      });
    }
  });

  it('clears cached SSE events and lastEventId and notifies listeners on stop() and handleUnauthorized()', async () => {
    vi.useFakeTimers();
    const origES = globalThis.EventSource;
    Object.defineProperty(globalThis, 'EventSource', {
      value: MockEventSource,
      configurable: true,
      writable: true,
    });
    MockEventSource.instances = [];

    try {
      const qc = new QueryClient();
      vi.spyOn(api, 'createStreamTicket').mockResolvedValue({ ticket: 'tkt-logout' });
      const eventListener = vi.fn();
      const unsub = liveStreamStore.subscribeEvents(eventListener);

      liveStreamStore.start(qc);
      await vi.advanceTimersByTimeAsync(0);
      const es1 = MockEventSource.instances[0];
      if (!es1) throw new Error('Expected first EventSource instance');
      es1.emit(
        'update',
        JSON.stringify({
          type: 'host_status',
          source: 'sched-1',
          timestamp: '2026-12-28T12:10:00Z',
          data: { name: 'secret-host', state: 0 },
        }),
        '101',
      );
      expect(liveStreamStore.getEvents()).toHaveLength(1);
      expect(liveStreamStore.getLastEventId()).toBe('101');
      const callsAfterEmit = eventListener.mock.calls.length;

      // stop() simulates logout / unmount of last subscriber
      liveStreamStore.stop();
      expect(liveStreamStore.getEvents()).toHaveLength(0);
      expect(liveStreamStore.getLastEventId()).toBe('');
      expect(eventListener.mock.calls.length).toBeGreaterThan(callsAfterEmit);

      // Re-open and trigger session_expired (handleUnauthorized)
      liveStreamStore.start(qc);
      await vi.advanceTimersByTimeAsync(0);
      const es2 = MockEventSource.instances[1];
      if (!es2) throw new Error('Expected second EventSource instance');
      es2.emit(
        'update',
        JSON.stringify({
          type: 'service_status',
          source: 'sched-1',
          timestamp: '2026-12-28T12:11:00Z',
          data: { host_name: 'web-01', description: 'HTTP', state: 2 },
        }),
        '202',
      );
      expect(liveStreamStore.getEvents()).toHaveLength(1);
      expect(liveStreamStore.getLastEventId()).toBe('202');
      const callsBeforeUnauth = eventListener.mock.calls.length;

      es2.emit('session_expired', '{"reason":"expired"}');
      expect(liveStreamStore.getEvents()).toHaveLength(0);
      expect(liveStreamStore.getLastEventId()).toBe('');
      expect(eventListener.mock.calls.length).toBeGreaterThan(callsBeforeUnauth);

      unsub();
    } finally {
      Object.defineProperty(globalThis, 'EventSource', {
        value: origES,
        configurable: true,
        writable: true,
      });
    }
  });

  it('strips event-only transitioned metadata from cached HostStatus/ServiceStatus and checks host.services transitions', () => {
    const qc = new QueryClient();
    qc.setQueryData(['host', 'web-01'], {
      host: { name: 'web-01', state: 0, state_type: 1, acknowledged: false, in_downtime: false, is_problem: false, is_impact: false, flapping: false },
      services: [{ host_name: 'web-01', description: 'HTTP', state: 0, state_type: 1, acknowledged: false, in_downtime: false, is_problem: false, is_impact: false, flapping: false }],
    });

    const hostKeys = patchCacheFromStreamEvent(qc, {
      type: 'host_status',
      source: 'sched-1',
      timestamp: '2026-12-28T12:12:00Z',
      data: { name: 'web-01', state: 0, output: 'OK', transitioned: true },
    });
    expect(hostKeys).toContainEqual(['overview']);
    const hostEntry = qc.getQueryData<{ host: Record<string, unknown> }>(['host', 'web-01']);
    expect(hostEntry?.host).not.toHaveProperty('transitioned');

    // Service not in ['services'] list, only inside ['host', 'web-01'].services -> still detects transition
    const svcKeys = patchCacheFromStreamEvent(qc, {
      type: 'service_status',
      source: 'sched-1',
      timestamp: '2026-12-28T12:12:05Z',
      data: { host_name: 'web-01', description: 'HTTP', state: 2, output: 'CRIT', transitioned: false },
    });
    expect(svcKeys).toContainEqual(['problems']);
    const hostEntryAfter = qc.getQueryData<{ services: Array<Record<string, unknown>> }>(['host', 'web-01']);
    expect(hostEntryAfter?.services[0]?.state).toBe(2);
    expect(hostEntryAfter?.services[0]).not.toHaveProperty('transitioned');
  });
});

describe('ErrorBoundary & ProblemsPage HTTP 500 non-false-green guard', () => {
  it('catches render errors in ErrorBoundary and recovers when Try Again is clicked', () => {
    let shouldThrow = true;
    const Bomb: React.FC = () => {
      if (shouldThrow) throw new Error('Simulated render crash');
      return <div>Recovered view</div>;
    };
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => undefined);

    render(
      <ErrorBoundary title="Route Crashed">
        <Bomb />
      </ErrorBoundary>,
    );

    expect(screen.getByRole('alert')).toBeInTheDocument();
    expect(screen.getByText('Route Crashed')).toBeInTheDocument();
    expect(screen.getByText('Simulated render crash')).toBeInTheDocument();

    shouldThrow = false;
    fireEvent.click(screen.getByRole('button', { name: /Try Again/i }));
    expect(screen.getByText('Recovered view')).toBeInTheDocument();
    errSpy.mockRestore();
  });

  it('measures dynamic problem cards and toggles expand/collapse cleanly', async () => {
    vi.spyOn(exploreApi, 'problems').mockResolvedValue({
      items: [
        {
          object_type: 'host',
          host_name: 'core-gw',
          state: 'DOWN',
          state_type: 1,
          output: 'PING CRITICAL',
          business_impact: 5,
          effective_business_impact: 5,
          acknowledged: false,
          in_downtime: false,
          flapping: false,
          impacts: ['web-01', 'web-02', 'db-01'],
          realm: 'All',
        },
      ],
      total: 1,
      limit: 100,
    });

    renderWithProviders(<ProblemsPage user={adminUser} />, ['/problems?group=none']);
    await waitFor(() => {
      expect(screen.getByText('Suppressed Downstream Impacts (3)')).toBeInTheDocument();
    });

    const toggle = screen.getByRole('button', { name: /Collapse impacts for core-gw/i });
    expect(screen.getByRole('link', { name: 'web-01' })).toBeInTheDocument();
    fireEvent.click(toggle);
    // How many they are stays on screen; only their names fold.
    expect(screen.queryByRole('link', { name: 'web-01' })).not.toBeInTheDocument();
    expect(screen.getByText('Suppressed Downstream Impacts (3)')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /Expand impacts for core-gw/i })).toBeInTheDocument();
  });

  it.each([
    ['grouped', '/problems'],
    ['one by one', '/problems?group=none'],
  ])('shows a prominent error alert on HTTP 500 instead of a false-green message, %s', async (_, path) => {
    const failure = new ApiError(500, 'database connection refused', undefined, {
      status: 500,
      detail: 'database connection refused',
      code: 'internal_error',
      request_id: 'req-500-abc',
    });
    vi.spyOn(exploreApi, 'problemGroups').mockRejectedValue(failure);
    vi.spyOn(exploreApi, 'problems').mockRejectedValue(failure);

    renderWithProviders(<ProblemsPage user={adminUser} />, [path]);

    await waitFor(() => {
      expect(screen.getByTestId('query-error-banner')).toBeInTheDocument();
    });
    expect(screen.getByText(/database connection refused/i)).toBeInTheDocument();
    expect(screen.getByText(/req=req-500-abc/i)).toBeInTheDocument();
    expect(screen.queryByText(/Zero root problems detected/i)).not.toBeInTheDocument();
  });
});

describe('HostsPage pagination, virtualization & 250ms debounced search', () => {
  it('paginates via envelope, virtualizes large lists, and debounces search queries', async () => {
    const page1Hosts = Array.from({ length: 120 }, (_, i) => makeHost(i + 1));
    const page2Hosts = [makeHost(121), makeHost(122)];

    const hostsSpy = vi.spyOn(api, 'hostsPage').mockImplementation((params) => {
      if (params?.cursor === 'cur-page-2') {
        return Promise.resolve({ items: page2Hosts, total: 122, limit: 100 });
      }
      if (params?.q === 'web-edge') {
        return Promise.resolve({
          items: [makeHost(1, { name: 'web-edge-01' })],
          total: 1,
          limit: 100,
        });
      }
      return Promise.resolve({
        items: page1Hosts,
        total: 122,
        limit: 100,
        next_cursor: 'cur-page-2',
      });
    });

    renderWithProviders(<HostsPage />);

    await waitFor(() => {
      expect(screen.getByText('122 total')).toBeInTheDocument();
    });

    // Virtualization: 120 items loaded, only visible window (~15-30 rows) mounted in DOM
    const renderedDataRows = document.querySelectorAll('tbody tr[data-index]');
    expect(renderedDataRows.length).toBeGreaterThan(5);
    expect(renderedDataRows.length).toBeLessThan(60);

    // Cursor pagination Next -> Prev
    fireEvent.click(screen.getByRole('button', { name: 'Next page' }));
    await waitFor(() => {
      expect(screen.getByText('host-0121')).toBeInTheDocument();
    });
    expect(hostsSpy).toHaveBeenCalledWith(expect.objectContaining({ cursor: 'cur-page-2' }));

    fireEvent.click(screen.getByRole('button', { name: 'Previous page' }));
    await waitFor(() => {
      expect(screen.getByText('host-0001')).toBeInTheDocument();
    });

    // 250ms debounced search: rapid keystrokes only trigger one debounced request
    const callsBeforeSearch = hostsSpy.mock.calls.length;
    const searchInput = screen.getByLabelText('Filter hosts');
    fireEvent.change(searchInput, { target: { value: 'w' } });
    fireEvent.change(searchInput, { target: { value: 'web' } });
    fireEvent.change(searchInput, { target: { value: 'web-edge' } });

    // Immediately after typing, no search call has fired yet
    expect(hostsSpy.mock.calls.length).toBe(callsBeforeSearch);

    await waitFor(
      () => {
        expect(screen.getByText('web-edge-01')).toBeInTheDocument();
      },
      { timeout: 1500 },
    );
    expect(hostsSpy.mock.calls.length).toBe(callsBeforeSearch + 1);
    expect(hostsSpy).toHaveBeenLastCalledWith(expect.objectContaining({ q: 'web-edge' }));
  });
});

describe('ImpactGraph canvas renderer & TopologyPage conditional query', () => {
  const sampleGraph: ImpactGraphData = {
    nodes: [
      {
        id: 'host:core-gw',
        object_type: 'host',
        host_name: 'core-gw',
        label: 'core-gw',
        state: 'DOWN',
        is_problem: true,
        is_impact: false,
        is_bp_rule: false,
        business_impact: 5,
        effective_business_impact: 5,
        realm: 'All',
      },
      {
        id: 'host:web-01',
        object_type: 'host',
        host_name: 'web-01',
        label: 'web-01',
        state: 'UNREACHABLE',
        is_problem: false,
        is_impact: true,
        is_bp_rule: false,
        business_impact: 4,
        effective_business_impact: 4,
        realm: 'EU',
      },
    ],
    edges: [{ from: 'host:core-gw', to: 'host:web-01', kind: 'parent' }],
    truncated: true,
    total_nodes: 840,
  };

  it('renders HTML5 canvas, truncation banner, zoom controls, and accessible keyboard-navigable node list', () => {
    const onFilterChange = vi.fn();
    renderWithProviders(
      <ImpactGraph
        data={sampleGraph}
        filter={{ root: '', radius: 2, maxNodes: 250 }}
        onFilterChange={onFilterChange}
      />,
    );

    const canvas = screen.getByTestId('impact-graph-canvas');
    expect(canvas.tagName).toBe('CANVAS');
    expect(screen.getByTestId('impact-graph-truncated')).toHaveTextContent('840');

    // Zoom control updates zoom readout
    fireEvent.click(screen.getByRole('button', { name: 'Zoom in' }));
    expect(screen.getByText('115%')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Reset graph view' }));
    expect(screen.getByText('100%')).toBeInTheDocument();

    // Accessible node list fallback toggle exposes keyboard-focusable links
    fireEvent.click(screen.getByRole('button', { name: /Accessible Node List/i }));
    const listRegion = screen.getByTestId('impact-graph-accessible-list');
    expect(within(listRegion).getByRole('link', { name: /core-gw/i })).toHaveAttribute(
      'href',
      '/hosts/core-gw',
    );
    expect(within(listRegion).getByRole('link', { name: /web-01/i })).toHaveAttribute(
      'href',
      '/hosts/web-01',
    );
  });

  it('computes narrow-screen hitTest scaling and zooms around pointer via native non-passive wheel listener', () => {
    // Narrow viewport (CSS width 490px vs backing canvasWidth 980px -> scaleX = 2)
    const coords = screenToWorldCoords(
      110,
      60,
      { left: 10, top: 10, width: 490, height: 210 },
      980,
      420,
      { x: 0, y: 0 },
      1,
    );
    expect(coords.canvasX).toBe(200);
    expect(coords.canvasY).toBe(100);
    expect(coords.worldX).toBe(200);
    expect(coords.worldY).toBe(100);

    // Zooming in around (200, 100) keeps that world point pinned under the cursor
    const zoomed = computeZoomAroundPointer(200, 100, 1, { x: 0, y: 0 }, -100);
    expect(zoomed.zoom).toBe(1.12);
    expect((200 - zoomed.pan.x) / zoomed.zoom).toBeCloseTo(200, 4);
    expect((100 - zoomed.pan.y) / zoomed.zoom).toBeCloseTo(100, 4);

    renderWithProviders(<ImpactGraph data={sampleGraph} />);
    const canvas = screen.getByTestId('impact-graph-canvas');
    const wheelEv = new WheelEvent('wheel', { deltaY: -120, clientX: 200, clientY: 100, cancelable: true });
    act(() => {
      canvas.dispatchEvent(wheelEv);
    });
    expect(wheelEv.defaultPrevented).toBe(true);
    expect(screen.getByText('112%')).toBeInTheDocument();
  });

  it('gates TopologyPage impactGraph fetch strictly on Impact DAG tab', async () => {
    vi.spyOn(api, 'topology').mockResolvedValue({
      config_hash: 'abc123',
      source: 'demo',
      realms: [{ name: 'All', default: true }],
      daemons: [],
    });
    const graphSpy = vi.spyOn(api, 'impactGraph').mockResolvedValue(sampleGraph);

    renderWithProviders(<TopologyPage />);

    await waitFor(() => {
      expect(screen.getByText('abc123')).toBeInTheDocument();
    });
    // Viewing 6 Daemons tab must NOT fetch impact-graph!
    expect(graphSpy).not.toHaveBeenCalled();

    // Switching to Impact DAG tab fetches with default max_nodes=250
    fireEvent.click(screen.getByRole('tab', { name: /Impact DAG/i }));
    await waitFor(() => {
      expect(screen.getByTestId('impact-graph-canvas')).toBeInTheDocument();
    });
    expect(graphSpy).toHaveBeenCalledWith(expect.objectContaining({ radius: 2, max_nodes: 250 }));
  });
});

describe('ConfigFileEditor RFC 7807 422 ProblemDetails & optimistic locking', () => {
  it('parses real RFC 7807 422 errors[] and sends expected_sha256 for optimistic locking', async () => {
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({
      files: [{ path: 'hosts.cfg', sha256: 'sha-orig-12345678', size: 32, updated_at: '2026-12-28T12:00:00Z' }],
    });
    vi.spyOn(api, 'getConfigFile').mockResolvedValue({
      path: 'hosts.cfg',
      content: 'define host {\n  host_name web-01\n}',
      sha256: 'sha-orig-12345678',
      size: 32,
      updated_at: '2026-12-28T12:00:00Z',
    });
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);

    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          type: 'https://cepalle.github.io/fushinban/problems/validation_failed',
          title: 'Unprocessable Entity',
          status: 422,
          detail: 'invalid host directive',
          code: 'validation_failed',
          request_id: 'req-422-1',
          errors: [
            { severity: 'error', object: 'host:web-01', file: 'hosts.cfg', line: 2, message: 'missing address' },
          ],
        }),
        { status: 422, headers: { 'Content-Type': 'application/problem+json' } },
      ),
    );

    renderWithProviders(<ConfigFileEditor user={adminUser} />);

    await waitFor(() => {
      expect(screen.getByLabelText('Config file content')).toHaveValue('define host {\n  host_name web-01\n}');
    });

    fireEvent.click(screen.getByRole('button', { name: 'Save & Hot Reload' }));

    await waitFor(() => {
      expect(screen.getByText(/invalid host directive/i)).toBeInTheDocument();
      expect(screen.getByText(/\[host:web-01\] hosts\.cfg:2: missing address/i)).toBeInTheDocument();
    });

    const saveCall = fetchMock.mock.calls.find(([url, init]) => url === '/api/v1/config/file' && init?.method === 'PUT');
    expect(saveCall).toBeDefined();
    const rawBody = saveCall?.[1]?.body;
    expect(typeof rawBody).toBe('string');
    if (typeof rawBody !== 'string') throw new Error('Expected JSON string request body');
    const sentBody: unknown = JSON.parse(rawBody);
    expect(sentBody).toEqual(expect.objectContaining({ expected_sha256: 'sha-orig-12345678' }));
  });

  it('renders admin-required message for non-admin users and sends expected_sha256 on delete', async () => {
    const viewer: AuthUser = { id: 2, username: 'viewer', role: 'viewer', display_name: 'Viewer' };
    const { unmount } = renderWithProviders(<ConfigFileEditor user={viewer} />);
    expect(
      screen.getByText(
        'Administrator or delegated config editor access required to inspect or edit config files.',
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText('No editable .cfg files found.')).not.toBeInTheDocument();
    unmount();

    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({
      files: [{ path: 'custom.cfg', sha256: 'sha-del-9999', size: 12, updated_at: '2026-12-28T12:00:00Z' }],
    });
    vi.spyOn(api, 'getConfigFile').mockResolvedValue({
      path: 'custom.cfg',
      content: '# custom',
      sha256: 'sha-del-9999',
      size: 12,
      updated_at: '2026-12-28T12:00:00Z',
    });
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);
    const delSpy = vi.spyOn(api, 'deleteConfigFile').mockResolvedValue({ ok: true });

    renderWithProviders(<ConfigFileEditor user={adminUser} />);
    await waitFor(() => {
      expect(screen.getByLabelText('Config file content')).toHaveValue('# custom');
    });
    fireEvent.click(screen.getByRole('button', { name: /Delete File/i }));
    fireEvent.click(screen.getByRole('button', { name: /Confirm Delete/i }));

    await waitFor(() => {
      expect(delSpy).toHaveBeenCalledWith('custom.cfg', 'sha-del-9999');
    });
  });

  it('ignores stale out-of-order responses in loadFile()', async () => {
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({
      files: [
        { path: 'a.cfg', sha256: 'sha-a', size: 5, updated_at: '2026-12-28T12:00:00Z' },
        { path: 'b.cfg', sha256: 'sha-b', size: 5, updated_at: '2026-12-28T12:00:00Z' },
      ],
    });
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);

    let resolveA!: (v: { path: string; content: string; sha256: string; size: number; updated_at: string }) => void;
    const promiseA = new Promise<{ path: string; content: string; sha256: string; size: number; updated_at: string }>((res) => {
      resolveA = res;
    });
    vi.spyOn(api, 'getConfigFile').mockImplementation((p) => {
      if (p === 'a.cfg') return promiseA;
      return Promise.resolve({
        path: 'b.cfg',
        content: '# file B',
        sha256: 'sha-b',
        size: 8,
        updated_at: '2026-12-28T12:00:00Z',
      });
    });

    renderWithProviders(<ConfigFileEditor user={adminUser} />);
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /b\.cfg/i })).toBeInTheDocument();
    });
    fireEvent.click(screen.getByRole('button', { name: /b\.cfg/i }));
    await waitFor(() => {
      expect(screen.getByLabelText('Config file content')).toHaveValue('# file B');
    });

    resolveA({
      path: 'a.cfg',
      content: '# stale file A',
      sha256: 'sha-a',
      size: 14,
      updated_at: '2026-12-28T12:00:00Z',
    });
    await waitFor(() => {
      expect(screen.getByLabelText('Config file content')).toHaveValue('# file B');
    });
  });
});

describe('PerfdataChart useId + rollup bands, LoginPage, CommandModals a11y, HostDetail ranges, Layout storage_backend', () => {
  it('renders PerfdataChart with special-char metric name using safe gradient ID and hourly min/max band', () => {
    const { container } = render(
      <PerfdataChart
        metric="cpu / load % (1m)"
        points={[
          { time: '2026-12-28T00:00:00Z', host_name: 'web-01', metric: 'cpu / load % (1m)', value: 45, min: 30, max: 62, uom: '%' },
          { time: '2026-12-28T01:00:00Z', host_name: 'web-01', metric: 'cpu / load % (1m)', value: 52, min: 40, max: 78, uom: '%' },
        ]}
      />,
    );
    const grad = container.querySelector('linearGradient');
    expect(grad).not.toBeNull();
    expect(grad?.id).toMatch(/^perfgrad-[a-zA-Z0-9_-]+$/);
    expect(grad?.id).not.toContain('/');
    expect(grad?.id).not.toContain('%');
    expect(screen.getByTestId('perfdata-minmax-band')).toBeInTheDocument();
  });

  it('handles null min/max without crashing on hover, uses single overlay rect, and preserves high-baseline Y bounds', () => {
    const { container } = render(
      <PerfdataChart
        metric="mem_pct"
        points={[
          { time: '2026-12-28T00:00:00Z', host_name: 'web-01', metric: 'mem_pct', value: 94, min: null, max: null, uom: '%' },
          { time: '2026-12-28T01:00:00Z', host_name: 'web-01', metric: 'mem_pct', value: 96, min: null, max: null, uom: '%' },
          { time: '2026-12-28T02:00:00Z', host_name: 'web-01', metric: 'mem_pct', value: 98, min: null, max: null, uom: '%' },
        ]}
      />,
    );

    // Single overlay rect replaces per-point transparent rects
    const overlay = screen.getByTestId('perfdata-hover-overlay');
    expect(container.querySelectorAll('rect')).toHaveLength(1);
    expect(screen.queryByTestId('perfdata-minmax-band')).not.toBeInTheDocument();

    // Adaptive Y bounds: high-baseline 94..98 series should not clamp min tick down to 0
    const yTickTexts = Array.from(container.querySelectorAll('text[text-anchor="end"]'))
      .map((el) => el.textContent.trim())
      .filter((t) => /^\d+(\.\d+)?$/.test(t))
      .map(Number);
    expect(yTickTexts.length).toBeGreaterThan(0);
    expect(Math.min(...yTickTexts)).toBeGreaterThan(90);

    // Hovering with null min/max must not crash
    const svg = container.querySelector('svg');
    if (!svg) throw new Error('Expected chart SVG element');
    vi.spyOn(svg, 'getBoundingClientRect').mockReturnValue({
      left: 0,
      top: 0,
      width: 760,
      height: 220,
      right: 760,
      bottom: 220,
      x: 0,
      y: 0,
      toJSON: () => ({}),
    });
    fireEvent.mouseMove(overlay, { clientX: 380, clientY: 100 });
    expect(screen.getAllByText('96.00%').length).toBeGreaterThanOrEqual(1);
  });

  it('LoginPage never pre-fills credentials by default', async () => {
    const oidcSpy = vi
      .spyOn(api, 'oidcConfig')
      .mockResolvedValue({ enabled: false, provider_name: 'SSO', login_url: '' });
    renderWithProviders(<LoginPage onLogin={vi.fn()} />, ['/login']);
    expect(screen.getByLabelText('Username')).toHaveValue('');
    expect(screen.getByLabelText('Password')).toHaveValue('');
    await waitFor(() => {
      expect(oidcSpy).toHaveBeenCalledTimes(1);
    });
  });

  it('CommandModal exposes accessible dialog attributes and closes on Escape', () => {
    const onClose = vi.fn();
    renderWithProviders(
      <CommandModal
        kind="comment"
        objectType="host"
        hostName="web-01"
        onClose={onClose}
        onSuccess={vi.fn()}
      />,
    );

    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveAttribute('aria-modal', 'true');
    expect(dialog).toHaveAttribute('aria-labelledby');
    expect(screen.getByRole('button', { name: 'Close modal' })).toBeInTheDocument();

    fireEvent.keyDown(document, { key: 'Escape' });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('HostDetailPage exposes 7d/30d/90d rollup ranges and Layout displays overview.storage_backend', async () => {
    vi.spyOn(api, 'overview').mockResolvedValue({
      hosts_by_state: { UP: 1 },
      services_by_state: { OK: 1 },
      total_hosts: 1,
      total_services: 1,
      unhandled_problems: 0,
      root_problems: 0,
      impacted_nodes: 0,
      bp_rule_services: 0,
      daemons_total: 6,
      daemons_healthy: 6,
      storage_backend: 'In-Memory Store',
      top_impacts: [],
    });
    vi.spyOn(api, 'hostDetail').mockResolvedValue({
      host: makeHost(1, { name: 'web-01' }),
      services: [],
      acknowledgements: [],
      downtimes: [],
      comments: [],
      history: [],
      host_history: [],
      metrics: ['rta'],
    });
    const perfSpy = vi.spyOn(api, 'perfdata').mockResolvedValue({
      metric: 'rta',
      metrics: ['rta'],
      points: [{ time: '2026-12-28T10:00:00Z', host_name: 'web-01', metric: 'rta', value: 1.2, uom: 'ms' }],
    });

    renderWithProviders(
      <Routes>
        <Route element={<Layout user={adminUser} streamStatus="live" onLogout={vi.fn()} />}>
          <Route path="/hosts/:name" element={<HostDetailPage user={adminUser} />} />
        </Route>
      </Routes>,
      ['/hosts/web-01'],
    );

    await waitFor(() => {
      expect(screen.getByTestId('storage-backend-label')).toHaveTextContent('In-Memory Store');
    });

    for (const r of ['15m', '1h', '6h', '24h', '7d', '30d', '90d']) {
      expect(screen.getByRole('button', { name: r })).toBeInTheDocument();
    }

    act(() => {
      fireEvent.click(screen.getByRole('button', { name: '30d' }));
    });
    await waitFor(() => {
      expect(perfSpy).toHaveBeenCalledWith('web-01', '', 'rta', '30d');
    });
  });

  it('HostDetailPage resets selectedMetric when route param name changes', async () => {
    const { Link } = await import('react-router-dom');
    vi.spyOn(api, 'hostDetail').mockImplementation((name) =>
      Promise.resolve({
        host: makeHost(1, { name }),
        services: [],
        acknowledgements: [],
        downtimes: [],
        comments: [],
        history: [],
        host_history: [],
        metrics: name === 'web-01' ? ['rta', 'cpu_pct'] : ['pg_conn'],
      }),
    );
    const perfSpy = vi.spyOn(api, 'perfdata').mockResolvedValue({
      metric: 'rta',
      metrics: ['rta'],
      points: [{ time: '2026-12-28T10:00:00Z', host_name: 'web-01', metric: 'rta', value: 1.2, uom: 'ms' }],
    });

    renderWithProviders(
      <>
        <Link to="/hosts/db-01">Switch to db-01</Link>
        <Routes>
          <Route path="/hosts/:name" element={<HostDetailPage user={adminUser} />} />
        </Routes>
      </>,
      ['/hosts/web-01'],
    );

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'cpu_pct' })).toBeInTheDocument();
    });
    fireEvent.click(screen.getByRole('button', { name: 'cpu_pct' }));
    await waitFor(() => {
      expect(perfSpy).toHaveBeenCalledWith('web-01', '', 'cpu_pct', '1h');
    });

    // Navigate while HostDetailPage remains mounted: selectedMetric must reset to pg_conn
    fireEvent.click(screen.getByRole('link', { name: 'Switch to db-01' }));
    await waitFor(() => {
      expect(perfSpy).toHaveBeenCalledWith('db-01', '', 'pg_conn', '1h');
    });
  });
});
