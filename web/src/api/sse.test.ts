// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { QueryClient, QueryObserver } from '@tanstack/react-query';
import { ApiError, api, clearSession } from './client';
import {
  AGGREGATE_MIN_AGE_MS,
  AGGREGATE_QUERY_KEYS,
  COMMAND_SETTLES_MS,
  cancelPendingCommandSettle,
  invalidateAfterCommand,
  invalidateAfterConfigChange,
  queryKeys,
} from './queryKeys';
import { liveStreamStore, patchCacheFromStreamEvent } from './sse';
import { MAX_PENDING_UPDATES, RESYNC_QUERY_KEYS, SILENCE_TIMEOUT_MS } from './sseMachine';
import type { HostStatus, ServiceStatus, StreamEvent } from './types';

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

describe('patchCacheFromStreamEvent refreshes the lists of the operators', () => {
  it.each([
    ['downtime', ['downtimes', 'weather', 'explore', 'problem-groups', 'diagnosis', 'event-console', 'portal-problems', 'portal-events', 'portal-sla']],
    ['acknowledgement', ['acknowledgements', 'weather', 'explore', 'problem-groups', 'diagnosis', 'event-console', 'portal-problems', 'portal-events', 'portal-sla']],
    ['comment', ['comments']],
    ['comment_delete', ['comments']],
    ['contact_downtime', ['contact-downtimes']],
    ['state_history', ['overview', 'problems', 'history', 'weather', 'explore', 'problem-groups', 'diagnosis', 'event-console', 'portal-problems', 'portal-events', 'portal-sla']],
    ['notification', ['history', 'event-console', 'portal-events']],
    ['perfdata', ['perfdata', 'portal-perfdata-batch']],
    // After a configuration change, this event alone may stand for all the others.
    [
      'initial_sync',
      [
        'downtimes',
        'comments',
        'acknowledgements',
        'contact-downtimes',
        'weather',
        'event-console',
        'explore',
        'problem-groups',
        'diagnosis',
        'portal-problems',
        'portal-events',
        'portal-perfdata-batch',
        'portal-sla',
        'global-search-hosts',
        'global-search-services',
      ],
    ],
  ])('%s', (type, lists) => {
    const keys = patchCacheFromStreamEvent(new QueryClient(), {
      type,
      source: 'sched-1',
      timestamp: '2026-12-31T12:00:00Z',
      data: {},
    });
    expect(keys).toEqual(expect.arrayContaining(lists.map((list) => [list])));
  });
});

describe('patchCacheFromStreamEvent filtered-view refetch storm guard & enterprise/portal invalidation', () => {
  it('does NOT invalidate filtered host/service lists on steady-state heartbeats for uncached items', () => {
    const qc = new QueryClient();
    qc.setQueryData(['hosts', { state: 'DOWN' }], { items: [], total: 500, limit: 100 });
    qc.setQueryData(['services', { unhandled: true }], { items: [], total: 500, limit: 100 });

    // Steady-state heartbeat for host #101 (last_check != last_state_change)
    expect(
      patchCacheFromStreamEvent(qc, {
        type: 'host_status',
        source: 'sched-1',
        timestamp: '2027-01-01T10:15:00Z',
        data: {
          name: 'host-0101',
          state: 1,
          is_problem: true,
          last_check: '2027-01-01T10:15:00Z',
          last_state_change: '2027-01-01T08:00:00Z',
        },
      }),
    ).toEqual([]);

    // Bare steady-state frame without transition marker
    expect(
      patchCacheFromStreamEvent(qc, {
        type: 'service_status',
        source: 'sched-1',
        timestamp: '2027-01-01T10:15:05Z',
        data: {
          host_name: 'host-0101',
          description: 'HTTP',
          state: 2,
          is_problem: true,
          acknowledged: false,
          in_downtime: false,
        },
      }),
    ).toEqual([]);

    // Explicit transitioned: false never triggers invalidation for uncached items
    expect(
      patchCacheFromStreamEvent(qc, {
        type: 'host_status',
        source: 'sched-1',
        timestamp: '2027-01-01T10:15:10Z',
        data: {
          name: 'host-0102',
          state: 1,
          is_problem: true,
          transitioned: false,
          last_check: '2027-01-01T10:15:10Z',
          last_state_change: '2027-01-01T10:15:10Z',
        },
      }),
    ).toEqual([]);
  });

  it('invalidates filtered lists and enterprise/portal views on real transitions of uncached items', () => {
    const qc = new QueryClient();
    qc.setQueryData(['hosts', { state: 'DOWN' }], { items: [], total: 100, limit: 100 });

    const byFlag = patchCacheFromStreamEvent(qc, {
      type: 'host_status',
      source: 'sched-1',
      timestamp: '2027-01-01T10:16:00Z',
      data: { name: 'host-0201', state: 1, is_problem: true, transitioned: true },
    });
    expect(byFlag).toEqual(
      expect.arrayContaining([
        ['overview'],
        ['problems'],
        ['hosts'],
        ['weather'],
        ['event-console'],
        ['explore'],
        ['problem-groups'],
        ['diagnosis'],
        ['portal-problems'],
        ['portal-events'],
        ['portal-sla'],
      ]),
    );

    // Same-tick last_check === last_state_change also detects real state change on uncached service
    const byTimestamp = patchCacheFromStreamEvent(qc, {
      type: 'service_status',
      source: 'sched-1',
      timestamp: '2027-01-01T10:16:05Z',
      data: {
        host_name: 'host-0201',
        description: 'PostgreSQL',
        state: 2,
        is_problem: true,
        last_check: '2027-01-01T10:16:05Z',
        last_state_change: '2027-01-01T10:16:05Z',
      },
    });
    expect(byTimestamp).toEqual(
      expect.arrayContaining([
        ['services'],
        ['weather'],
        ['event-console'],
        ['explore'],
        ['problem-groups'],
        ['diagnosis'],
        ['portal-problems'],
        ['portal-events'],
        ['portal-sla'],
      ]),
    );
  });
});

describe('patchCacheFromStreamEvent long_output mutualization', () => {
  it('preserves cached host long_output and invalidates detail query when long_output_changed is true', () => {
    const qc = new QueryClient();
    const host: HostStatus = {
      name: 'web-01',
      alias: 'web-01',
      address: '10.0.0.1',
      realm: 'All',
      state: 0,
      state_type: 1,
      attempt: 1,
      max_attempts: 3,
      output: 'OK - old',
      long_output: 'FULL CACHED HOST OUTPUT',
      latency_ms: 1.2,
      execution_time_ms: 10,
      percent_state_change: 0,
      business_impact: 2,
      effective_business_impact: 2,
      acknowledged: false,
      in_downtime: false,
      flapping: false,
      is_problem: false,
      is_impact: false,
      active_checks_enabled: true,
      passive_checks_enabled: true,
      notifications_enabled: true,
      updated_at: '2026-12-29T12:00:00Z',
    };
    qc.setQueryData(['hosts', {}], { items: [host], total: 1, limit: 50, next_cursor: '' });
    qc.setQueryData(['host', 'web-01'], { host, services: [] });

    const ev: StreamEvent = {
      type: 'host_status',
      source: 'sched-1',
      timestamp: '2026-12-29T12:01:00Z',
      long_output_sha256: 'abc123',
      long_output_changed: true,
      data: { name: 'web-01', output: 'OK - new', long_output: '' },
    };

    const keys = patchCacheFromStreamEvent(qc, ev);
    expect(keys).toContainEqual(['host', 'web-01']);

    const listData = qc.getQueryData<{ items: HostStatus[] }>(['hosts', {}]);
    expect(listData?.items[0]?.output).toBe('OK - new');
    expect(listData?.items[0]?.long_output).toBe('FULL CACHED HOST OUTPUT');

    const detailData = qc.getQueryData<{ host: HostStatus }>(['host', 'web-01']);
    expect(detailData?.host.output).toBe('OK - new');
    expect(detailData?.host.long_output).toBe('FULL CACHED HOST OUTPUT');
  });

  it('preserves cached service long_output and invalidates detail query when long_output_changed is true', () => {
    const qc = new QueryClient();
    const svc: ServiceStatus = {
      host_name: 'web-01',
      description: 'HTTP',
      display_name: 'HTTP',
      realm: 'All',
      state: 0,
      state_type: 1,
      attempt: 1,
      max_attempts: 3,
      output: 'OK - old',
      long_output: 'FULL CACHED SERVICE OUTPUT',
      latency_ms: 1.5,
      execution_time_ms: 12,
      percent_state_change: 0,
      business_impact: 2,
      effective_business_impact: 2,
      acknowledged: false,
      in_downtime: false,
      flapping: false,
      is_problem: false,
      is_impact: false,
      active_checks_enabled: true,
      passive_checks_enabled: true,
      notifications_enabled: true,
      updated_at: '2026-12-29T12:00:00Z',
    };
    qc.setQueryData(['services', {}], { items: [svc], total: 1, limit: 50, next_cursor: '' });
    qc.setQueryData(['service', 'web-01', 'HTTP'], { service: svc });

    const ev: StreamEvent = {
      type: 'service_status',
      source: 'sched-1',
      timestamp: '2026-12-29T12:01:00Z',
      long_output_sha256: 'def456',
      long_output_changed: true,
      data: { host_name: 'web-01', description: 'HTTP', output: 'OK - new', long_output: '' },
    };

    const keys = patchCacheFromStreamEvent(qc, ev);
    expect(keys).toContainEqual(['service', 'web-01', 'HTTP']);

    const listData = qc.getQueryData<{ items: ServiceStatus[] }>(['services', {}]);
    expect(listData?.items[0]?.output).toBe('OK - new');
    expect(listData?.items[0]?.long_output).toBe('FULL CACHED SERVICE OUTPUT');

    const detailData = qc.getQueryData<{ service: ServiceStatus }>(['service', 'web-01', 'HTTP']);
    expect(detailData?.service.output).toBe('OK - new');
    expect(detailData?.service.long_output).toBe('FULL CACHED SERVICE OUTPUT');
  });
});

describe('LiveStreamStore effect interpreter', () => {
  const origES = globalThis.EventSource;

  beforeEach(() => {
    MockEventSource.instances = [];
    liveStreamStore.resetForTests();
    Object.defineProperty(globalThis, 'EventSource', {
      value: MockEventSource,
      configurable: true,
      writable: true,
    });
  });

  afterEach(() => {
    liveStreamStore.resetForTests();
    vi.useRealTimers();
    vi.restoreAllMocks();
    clearSession();
    Object.defineProperty(globalThis, 'EventSource', {
      value: origES,
      configurable: true,
      writable: true,
    });
  });

  it('safely ignores malformed JSON and non-StreamEvent frames while staying live', async () => {
    vi.useFakeTimers();
    const qc = new QueryClient();
    vi.spyOn(api, 'createStreamTicket').mockResolvedValue({ ticket: 'tkt-frames' });

    liveStreamStore.start(qc);
    await vi.advanceTimersByTimeAsync(0);

    const es = MockEventSource.instances[0];
    expect(es).toBeDefined();

    es?.emit('update', '{not valid json', '11');
    expect(liveStreamStore.getStatus()).toBe('live');
    expect(liveStreamStore.getLastEventId()).toBe('11');
    expect(liveStreamStore.getEvents()).toHaveLength(0);

    es?.emit('update', JSON.stringify({ missingType: true }), '12');
    expect(liveStreamStore.getLastEventId()).toBe('12');
    expect(liveStreamStore.getEvents()).toHaveLength(0);

    es?.emit(
      'update',
      JSON.stringify({
        type: 'host_status',
        source: 'sched-1',
        timestamp: '2026-12-30T10:00:00Z',
        data: { name: 'web-01', state: 0, output: 'OK' },
      }),
      '13',
    );
    expect(liveStreamStore.getLastEventId()).toBe('13');
    expect(liveStreamStore.getEvents()).toHaveLength(1);
  });

  it('falls back to cookie auth on HTTP 404/405/501 and checks session on stream error', async () => {
    vi.useFakeTimers();
    const qc = new QueryClient();
    vi.spyOn(api, 'createStreamTicket').mockRejectedValue(new ApiError(404, 'not found'));
    const sessionSpy = vi.spyOn(api, 'session').mockResolvedValueOnce({
      authenticated: false,
      user: null,
    });
    const unauthHandler = vi.fn();
    window.addEventListener('fushinban:unauthorized', unauthHandler);

    try {
      liveStreamStore.start(qc);
      await vi.advanceTimersByTimeAsync(0);

      expect(MockEventSource.instances).toHaveLength(1);
      const es = MockEventSource.instances[0];
      expect(es?.url).toBe('/api/v1/stream');
      expect(es?.withCredentials).toBe(true);

      es?.triggerError();
      await vi.advanceTimersByTimeAsync(0);

      expect(sessionSpy).toHaveBeenCalledTimes(1);
      expect(liveStreamStore.getStatus()).toBe('unauthorized');
      expect(unauthHandler).toHaveBeenCalledTimes(1);
    } finally {
      window.removeEventListener('fushinban:unauthorized', unauthHandler);
    }
  });

  it('reconnects when the stream goes silent without an error, and not while heartbeats arrive', async () => {
    vi.useFakeTimers();
    vi.spyOn(api, 'createStreamTicket').mockResolvedValue({ ticket: 'tkt-silence' });

    liveStreamStore.start(new QueryClient());
    await vi.advanceTimersByTimeAsync(0);
    const es = MockEventSource.instances[0];
    es?.emit('connected', '{"status":"live"}');

    for (let i = 0; i < 6; i++) {
      await vi.advanceTimersByTimeAsync(15_000);
      es?.emit('heartbeat', '{}');
    }
    expect(liveStreamStore.getStatus()).toBe('live');
    expect(MockEventSource.instances).toHaveLength(1);

    // The Broker died behind a proxy that keeps the connection open.
    await vi.advanceTimersByTimeAsync(SILENCE_TIMEOUT_MS);
    expect(liveStreamStore.getStatus()).toBe('reconnecting');
    expect(es?.closed).toBe(true);

    await vi.advanceTimersByTimeAsync(2_000);
    expect(MockEventSource.instances).toHaveLength(2);
    MockEventSource.instances[1]?.emit('connected', '{"status":"live"}');
    expect(liveStreamStore.getStatus()).toBe('live');
  });

  it('takes updates as a sign of life from a Broker that sends no heartbeat', async () => {
    vi.useFakeTimers();
    vi.spyOn(api, 'createStreamTicket').mockResolvedValue({ ticket: 'tkt-old-broker' });

    liveStreamStore.start(new QueryClient());
    await vi.advanceTimersByTimeAsync(0);
    const es = MockEventSource.instances[0];
    es?.emit('connected', '{"status":"live"}');

    for (let i = 0; i < 4; i++) {
      await vi.advanceTimersByTimeAsync(SILENCE_TIMEOUT_MS - 1_000);
      es?.emit('update', '{}');
    }
    expect(liveStreamStore.getStatus()).toBe('live');
    expect(MockEventSource.instances).toHaveLength(1);
  });

  it('refcounts multiple subscribers and coalesces burst updates over 150ms', async () => {
    vi.useFakeTimers();
    const qc = new QueryClient();
    const ticketSpy = vi.spyOn(api, 'createStreamTicket').mockResolvedValue({ ticket: 'tkt-burst' });

    liveStreamStore.start(qc);
    liveStreamStore.start(qc);
    await vi.advanceTimersByTimeAsync(0);
    expect(ticketSpy).toHaveBeenCalledTimes(1);

    const es = MockEventSource.instances[0];
    expect(es).toBeDefined();

    // First event applies immediately (leading edge)
    es?.emit(
      'update',
      JSON.stringify({
        type: 'host_status',
        source: 'sched-1',
        timestamp: '2026-12-30T10:00:01Z',
        data: { name: 'web-01', state: 0, output: 'first' },
      }),
      '1',
    );
    expect(liveStreamStore.getEvents()).toHaveLength(1);

    // Burst events within 150ms coalesce into a single entry on timer flush
    es?.emit(
      'update',
      JSON.stringify({
        type: 'host_status',
        source: 'sched-1',
        timestamp: '2026-12-30T10:00:02Z',
        data: { name: 'web-01', state: 1, output: 'down', transitioned: true },
      }),
      '2',
    );
    es?.emit(
      'update',
      JSON.stringify({
        type: 'host_status',
        source: 'sched-1',
        timestamp: '2026-12-30T10:00:03Z',
        data: { name: 'web-01', state: 1, output: 'still down', transitioned: false },
      }),
      '3',
    );
    expect(liveStreamStore.getEvents()).toHaveLength(1);

    await vi.advanceTimersByTimeAsync(150);
    expect(liveStreamStore.getEvents()).toHaveLength(2);
    expect(liveStreamStore.getEvents()[0]?.data.output).toBe('still down');
    expect(liveStreamStore.getEvents()[0]?.data.transitioned).toBe(true);

    // First stop keeps stream alive; second stop closes it
    liveStreamStore.stop();
    expect(es?.closed).toBe(false);
    liveStreamStore.stop();
    expect(es?.closed).toBe(true);
    expect(liveStreamStore.getStatus()).toBe('disconnected');
  });

  it('trips jittered resync circuit breaker on burst overflow and invalidates enterprise/portal views', async () => {
    vi.useFakeTimers();
    const qc = new QueryClient();
    const invalidateSpy = vi.spyOn(qc, 'invalidateQueries').mockResolvedValue(undefined);
    vi.spyOn(api, 'createStreamTicket').mockResolvedValue({ ticket: 'tkt-overflow' });
    vi.spyOn(Math, 'random').mockReturnValue(0.5);

    liveStreamStore.start(qc);
    await vi.advanceTimersByTimeAsync(0);

    const es = MockEventSource.instances[0];
    expect(es).toBeDefined();

    // Leading-edge event opens the 150ms coalescing window
    es?.emit(
      'update',
      JSON.stringify({
        type: 'host_status',
        source: 'sched-1',
        timestamp: '2027-01-01T10:00:00Z',
        data: { name: 'host-0', state: 0, output: 'OK' },
      }),
      '0',
    );
    expect(liveStreamStore.getEvents()).toHaveLength(1);

    // Emit MAX_PENDING_UPDATES + 5 burst events inside the 150ms window to trip circuit breaker
    for (let i = 1; i <= MAX_PENDING_UPDATES + 5; i += 1) {
      es?.emit(
        'update',
        JSON.stringify({
          type: 'host_status',
          source: 'sched-1',
          timestamp: '2027-01-01T10:00:01Z',
          data: { name: `host-${i}`, state: 0, output: 'OK' },
        }),
        String(i),
      );
    }

    // Burst dropped -> ring still has only the leading-edge event, lastEventId stayed current
    expect(liveStreamStore.getEvents()).toHaveLength(1);
    expect(liveStreamStore.getLastEventId()).toBe(String(MAX_PENDING_UPDATES + 5));
    expect(invalidateSpy).not.toHaveBeenCalled();

    // Jittered resync timer (300ms with rng=0.5) invalidates full RESYNC_QUERY_KEYS including enterprise/portal keys
    await vi.advanceTimersByTimeAsync(300);
    for (const key of [
      ['weather'],
      ['explore'],
      ['problem-groups'],
      ['diagnosis'],
      ['event-console'],
      ['portal-problems'],
      ['portal-events'],
      ['portal-perfdata-batch'],
      ['portal-sla'],
      ['global-search-hosts'],
      ['global-search-services'],
    ]) {
      expect(RESYNC_QUERY_KEYS).toContainEqual(key);
      expect(invalidateSpy).toHaveBeenCalledWith(expect.objectContaining({ queryKey: key, refetchType: 'active' }));
    }
  });

  it('uses a non-re-entrant dispatch trampoline so outer effects complete before queued messages execute', async () => {
    vi.useFakeTimers();
    const qc = new QueryClient();
    const invalidateSpy = vi.spyOn(qc, 'invalidateQueries').mockResolvedValue(undefined);
    vi.spyOn(api, 'createStreamTicket').mockResolvedValue({ ticket: 'tkt-trampoline' });

    const observed: string[] = [];
    const unsubEvents = liveStreamStore.subscribeEvents(() => {
      observed.push(`events:${liveStreamStore.getEvents().length}`);
      // Synchronously stop inside a listener during notify_events:
      // must queue behind the outer effect loop without corrupting state.
      if (liveStreamStore.getEvents().length === 1) {
        liveStreamStore.stop();
      }
    });
    const unsubStatus = liveStreamStore.subscribeStatus(() => {
      observed.push(`status:${liveStreamStore.getStatus()}`);
    });

    try {
      liveStreamStore.start(qc);
      await vi.advanceTimersByTimeAsync(0);

      const es = MockEventSource.instances[0];
      expect(es).toBeDefined();

      es?.emit(
        'update',
        JSON.stringify({
          type: 'host_status',
          source: 'sched-1',
          timestamp: '2027-01-01T10:00:00Z',
          data: { name: 'web-01', state: 1, transitioned: true },
        }),
        '1',
      );

      // Outer source_update completed (notify_events ran with 1 event), then queued invalidation_keys_queued
      // and queued stop() drained cleanly leaving the store disconnected and closed.
      expect(observed).toContain('events:1');
      expect(liveStreamStore.getStatus()).toBe('disconnected');
      expect(liveStreamStore.getEvents()).toHaveLength(0);
      expect(es?.closed).toBe(true);

      // Because stop() cleared all timers, no delayed invalidation fires after stop.
      await vi.advanceTimersByTimeAsync(2500);
      expect(invalidateSpy).not.toHaveBeenCalled();
    } finally {
      unsubEvents();
      unsubStatus();
    }
  });

  it('asks again for what is computed from everything only once what is on screen is some seconds old', async () => {
    vi.useFakeTimers();
    vi.spyOn(api, 'createStreamTicket').mockResolvedValue({ ticket: 'tkt-aggregates' });
    const qc = new QueryClient({
      defaultOptions: { queries: { staleTime: Infinity, retry: false } },
    });
    const isStale = (key: readonly unknown[]) => qc.getQueryState(key)?.isInvalidated;
    liveStreamStore.start(qc);
    await vi.advanceTimersByTimeAsync(0);
    const change = (id: string) =>
      MockEventSource.instances[0]?.emit(
        'update',
        JSON.stringify({
          type: 'host_status',
          source: 'sched-1',
          timestamp: '2027-01-01T10:00:00Z',
          data: { name: 'web-01', state: 1, transitioned: true },
        }),
        id,
      );

    const aggregates = [queryKeys.explore, queryKeys.problemGroups, queryKeys.diagnosis];
    const unsubs: Array<() => void> = [];
    try {
      for (const key of [...aggregates, queryKeys.problems]) {
        qc.setQueryData(key, {});
        const observer = new QueryObserver(qc, {
          queryKey: key,
          queryFn: () => new Promise(() => {}),
        });
        unsubs.push(observer.subscribe(() => {}));
      }
      change('1');
      await vi.advanceTimersByTimeAsync(3000);
      expect(isStale(queryKeys.problems)).toBe(true);
      expect(aggregates.map(isStale)).toEqual([false, false, false]);

      // Nothing else happens: the change is not lost for all that.
      await vi.advanceTimersByTimeAsync(AGGREGATE_MIN_AGE_MS - 3000);
      expect(aggregates.map(isStale)).toEqual([true, true, true]);

      // Read again since, they wait for the next change.
      for (const key of aggregates) qc.setQueryData(key, {});
      await vi.advanceTimersByTimeAsync(3 * AGGREGATE_MIN_AGE_MS);
      expect(aggregates.map(isStale)).toEqual([false, false, false]);
      change('2');
      await vi.advanceTimersByTimeAsync(3000);
      expect(aggregates.map(isStale)).toEqual([true, true, true]);
    } finally {
      for (const unsub of unsubs) unsub();
    }
  });

  it('schedules the earliest active aggregate without starvation, ignores inactive queries, and re-arms for younger active queries', async () => {
    vi.useFakeTimers();
    vi.spyOn(api, 'createStreamTicket').mockResolvedValue({ ticket: 'tkt-earliest' });
    const qc = new QueryClient({
      defaultOptions: { queries: { staleTime: Infinity, retry: false } },
    });
    const isStale = (key: readonly unknown[]) => qc.getQueryState(key)?.isInvalidated;
    liveStreamStore.start(qc);
    await vi.advanceTimersByTimeAsync(0);
    const emitTransition = (id: string) =>
      MockEventSource.instances[0]?.emit(
        'update',
        JSON.stringify({
          type: 'host_status',
          source: 'sched-1',
          timestamp: '2027-01-01T10:00:00Z',
          data: { name: 'web-01', state: 1, transitioned: true },
        }),
        id,
      );

    const unsubs: Array<() => void> = [];
    const mountActive = (key: readonly unknown[]) => {
      qc.setQueryData(key, {});
      const observer = new QueryObserver(qc, {
        queryKey: key,
        queryFn: () => new Promise(() => {}),
      });
      unsubs.push(observer.subscribe(() => {}));
    };

    try {
      // T+0ms: active explore query loaded.
      mountActive(queryKeys.explore);

      // T+3000ms: active diagnosis query loaded (3s younger than explore).
      await vi.advanceTimersByTimeAsync(3000);
      mountActive(queryKeys.diagnosis);

      // T+4000ms: inactive weather query populated (no observer — must not delay active queries).
      await vi.advanceTimersByTimeAsync(1000);
      qc.setQueryData(queryKeys.weather, {});

      // Transition arrives at T+4000ms -> debounces at T+4500ms.
      // explore needs 500ms (eligible at T+5000ms); diagnosis needs 3500ms (eligible at T+8000ms).
      emitTransition('1');
      await vi.advanceTimersByTimeAsync(500);
      expect(isStale(queryKeys.explore)).toBe(false);
      expect(isStale(queryKeys.diagnosis)).toBe(false);

      // At T+5000ms (earliest active remaining wait = 500ms): explore invalidates without waiting for diagnosis.
      await vi.advanceTimersByTimeAsync(500);
      expect(isStale(queryKeys.explore)).toBe(true);
      expect(isStale(queryKeys.diagnosis)).toBe(false);

      // Simulate explore completing its refetch at T+5100ms (fresh post-event data).
      await vi.advanceTimersByTimeAsync(100);
      qc.setQueryData(queryKeys.explore, { refreshed: true });
      expect(isStale(queryKeys.explore)).toBe(false);

      // At T+8000ms (re-armed timer for diagnosis's remaining 3000ms): diagnosis invalidates,
      // while already-refreshed explore stays fresh and does NOT trigger another timer cycle.
      await vi.advanceTimersByTimeAsync(2900);
      expect(isStale(queryKeys.diagnosis)).toBe(true);
      expect(isStale(queryKeys.explore)).toBe(false);

      // Advancing well past another AGGREGATE_MIN_AGE_MS must NOT re-invalidate explore.
      await vi.advanceTimersByTimeAsync(AGGREGATE_MIN_AGE_MS * 2);
      expect(isStale(queryKeys.explore)).toBe(false);
    } finally {
      for (const unsub of unsubs) unsub();
    }
  });
});

describe('queryKeys centralized invalidation helpers', () => {
  afterEach(() => {
    cancelPendingCommandSettle();
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it('invalidates enterprise, weather, event console, and portal keys after commands and coalesces settle timers', async () => {
    vi.useFakeTimers();
    const qc = new QueryClient();
    const spy = vi.spyOn(qc, 'invalidateQueries').mockResolvedValue(undefined);
    await invalidateAfterCommand(qc);

    for (const expectedKey of [
      queryKeys.overview,
      queryKeys.hosts,
      queryKeys.services,
      queryKeys.problems,
      queryKeys.history,
      queryKeys.contactDowntimes,
      queryKeys.eventConsole,
      queryKeys.weather,
      queryKeys.explore,
      queryKeys.problemGroups,
      queryKeys.diagnosis,
      queryKeys.portalProblems,
      queryKeys.portalEvents,
      queryKeys.portalSla,
    ]) {
      expect(spy).toHaveBeenCalledWith({ queryKey: expectedKey });
    }

    // Rapid second command coalesces the pending settle timer into a single delayed pass.
    await vi.advanceTimersByTimeAsync(COMMAND_SETTLES_MS / 2);
    await invalidateAfterCommand(qc);
    spy.mockClear();

    await vi.advanceTimersByTimeAsync(COMMAND_SETTLES_MS / 2);
    expect(spy).not.toHaveBeenCalled();

    // What is computed from states only shows the command once it has reached them.
    await vi.advanceTimersByTimeAsync(COMMAND_SETTLES_MS / 2);
    expect(spy.mock.calls.map(([filters]) => filters?.queryKey)).toEqual(AGGREGATE_QUERY_KEYS);

    // Explicit cancellation suppresses any pending settle timer cleanly.
    await invalidateAfterCommand(qc);
    spy.mockClear();
    cancelPendingCommandSettle();
    await vi.advanceTimersByTimeAsync(COMMAND_SETTLES_MS * 2);
    expect(spy).not.toHaveBeenCalled();
  });

  it('invalidates drafts, schema, discovery rules, collectors, and what is computed from states after config changes', async () => {
    const qc = new QueryClient();
    const spy = vi.spyOn(qc, 'invalidateQueries').mockResolvedValue(undefined);
    await invalidateAfterConfigChange(qc, { includePacks: true, includeRuntime: true });

    for (const expectedKey of [
      queryKeys.configFiles,
      queryKeys.config,
      queryKeys.topology,
      queryKeys.configDrafts,
      queryKeys.configObjectSchema,
      queryKeys.discoveryRules,
      queryKeys.collectorSources,
      queryKeys.weather,
      queryKeys.explore,
      queryKeys.problemGroups,
      queryKeys.diagnosis,
      queryKeys.configRevisions(),
      queryKeys.packs,
      queryKeys.overview,
      queryKeys.hosts,
      queryKeys.services,
    ]) {
      expect(spy).toHaveBeenCalledWith({ queryKey: expectedKey });
    }
  });
});
