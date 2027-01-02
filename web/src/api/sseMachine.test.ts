// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { queryKeys } from './queryKeys';
import {
  BASE_BACKOFF_MS,
  COALESCE_DEBOUNCE_MS,
  COALESCE_MAX_WAIT_MS,
  MAX_BACKOFF_MS,
  MAX_PENDING_UPDATES,
  MAX_RECENT_EVENTS,
  RESYNC_JITTER_MAX_MS,
  RESYNC_JITTER_MIN_MS,
  RESYNC_QUERY_KEYS,
  SILENCE_TIMEOUT_MS,
  UPDATE_BATCH_MS,
  buildStreamUrlPath,
  classifySessionError,
  classifyTicketError,
  coalesceStreamBatch,
  computeBackoffMs,
  computeBackoffRange,
  computeResyncDelayMs,
  createInitialSseModel,
  updateSseModel,
  type SseModel,
} from './sseMachine';
import type { StreamEvent } from './types';

function makeHostEvent(
  name: string,
  overrides: Partial<StreamEvent> = {},
  dataOverrides: Record<string, unknown> = {},
): StreamEvent {
  return {
    type: 'host_status',
    source: 'sched-1',
    timestamp: '2026-12-30T10:00:00Z',
    ...overrides,
    data: {
      name,
      state: 0,
      output: 'OK',
      ...dataOverrides,
    },
  };
}

function makeServiceEvent(
  hostName: string,
  description: string,
  overrides: Partial<StreamEvent> = {},
  dataOverrides: Record<string, unknown> = {},
): StreamEvent {
  return {
    type: 'service_status',
    source: 'sched-1',
    timestamp: '2026-12-30T10:00:00Z',
    ...overrides,
    data: {
      host_name: hostName,
      description,
      state: 0,
      output: 'OK',
      ...dataOverrides,
    },
  };
}

function connectLive(initial: SseModel = createInitialSseModel(), ticket = 'tkt-1'): SseModel {
  const s1 = updateSseModel(initial, { type: 'start' });
  const s2 = updateSseModel(s1.model, {
    type: 'ticket_succeeded',
    epoch: s1.model.connectEpoch,
    ticket,
  });
  const s3 = updateSseModel(s2.model, {
    type: 'source_connected',
    epoch: s2.model.connectEpoch,
  });
  return s3.model;
}

describe('sseMachine pure helpers', () => {
  it('computes deterministic exponential backoff ranges without ambient randomness', () => {
    expect(computeBackoffRange(-3)).toEqual({ minMs: BASE_BACKOFF_MS, maxMs: 1250 });
    expect(computeBackoffRange(0)).toEqual({ minMs: 1000, maxMs: 1250 });
    expect(computeBackoffRange(1)).toEqual({ minMs: 1500, maxMs: 2500 });
    expect(computeBackoffRange(2)).toEqual({ minMs: 3000, maxMs: 5000 });
    expect(computeBackoffRange(3)).toEqual({ minMs: 6000, maxMs: 10_000 });
    expect(computeBackoffRange(4)).toEqual({ minMs: 12_000, maxMs: 20_000 });
    expect(computeBackoffRange(5)).toEqual({ minMs: 22_500, maxMs: MAX_BACKOFF_MS });
    expect(computeBackoffRange(99)).toEqual({ minMs: 22_500, maxMs: MAX_BACKOFF_MS });
  });

  it('computes bounded exponential backoff with explicit RNG', () => {
    expect(computeBackoffMs(-3, () => 0.5)).toBe(BASE_BACKOFF_MS);
    expect(computeBackoffMs(0, () => 0.5)).toBe(1000);
    expect(computeBackoffMs(1, () => 0.5)).toBe(2000);
    expect(computeBackoffMs(2, () => 0.5)).toBe(4000);
    expect(computeBackoffMs(3, () => 0.5)).toBe(8000);
    expect(computeBackoffMs(4, () => 0.5)).toBe(16_000);
    expect(computeBackoffMs(5, () => 0.5)).toBe(MAX_BACKOFF_MS);
    expect(computeBackoffMs(99, () => 1)).toBe(MAX_BACKOFF_MS);

    // +/-25% jitter bounds for attempt 2 (base=4000 -> [3000, 5000])
    expect(computeBackoffMs(2, () => 0)).toBe(3000);
    expect(computeBackoffMs(2, () => 1)).toBe(5000);
    // Floor at BASE_BACKOFF_MS even when attempt=0 and rng=0
    expect(computeBackoffMs(0, () => 0)).toBe(BASE_BACKOFF_MS);
  });

  it('computes resync jitter bounded within [100ms, 500ms] with explicit RNG', () => {
    expect(computeResyncDelayMs(() => 0)).toBe(RESYNC_JITTER_MIN_MS);
    expect(computeResyncDelayMs(() => 0.5)).toBe(300);
    expect(computeResyncDelayMs(() => 0.9999)).toBe(RESYNC_JITTER_MAX_MS);
    expect(computeResyncDelayMs(() => 1)).toBe(RESYNC_JITTER_MAX_MS);
  });

  it('classifies ticket and session HTTP error status codes purely', () => {
    expect(classifyTicketError(401)).toBe('ticket_unauthorized');
    expect(classifyTicketError(404)).toBe('ticket_fallback_cookie');
    expect(classifyTicketError(405)).toBe('ticket_fallback_cookie');
    expect(classifyTicketError(501)).toBe('ticket_fallback_cookie');
    expect(classifyTicketError(503)).toBe('ticket_failed');
    expect(classifyTicketError(undefined)).toBe('ticket_failed');

    expect(classifySessionError(401)).toBe('session_check_unauthorized');
    expect(classifySessionError(502)).toBe('session_check_failed');
    expect(classifySessionError(undefined)).toBe('session_check_failed');
  });

  it('derives RESYNC_QUERY_KEYS directly from centralized queryKeys', () => {
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.overview);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.weather);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.eventConsole);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.explore);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.problemGroups);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.diagnosis);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.portalProblems);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.portalEvents);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.portalPerfdataBatch);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.portalSla);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.impactGraph);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.downtimes);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.comments);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.acknowledgements);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.filterValues);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.globalSearchHosts);
    expect(RESYNC_QUERY_KEYS).toContainEqual(queryKeys.globalSearchServices);
  });

  it('builds stream URL paths with optional last_event_id and ticket', () => {
    expect(buildStreamUrlPath('')).toBe('/api/v1/stream');
    expect(buildStreamUrlPath('', '')).toBe('/api/v1/stream');
    expect(buildStreamUrlPath('', 'abc-123')).toBe('/api/v1/stream?ticket=abc-123');
    expect(buildStreamUrlPath('inst:42')).toBe('/api/v1/stream?last_event_id=inst%3A42');
    expect(buildStreamUrlPath('inst:42', 'tkt-9')).toBe(
      '/api/v1/stream?last_event_id=inst%3A42&ticket=tkt-9',
    );
  });

  it('coalesces host_status and service_status bursts while preserving sticky flags and immutability', () => {
    const h1 = makeHostEvent(
      'web-01',
      {
        source: 'sched-a',
        timestamp: '2026-12-30T10:00:01Z',
        long_output_changed: true,
        long_output_sha256: 'sha-1',
      },
      { state: 1, output: 'DOWN', transitioned: true, alias: 'Web 01' },
    );
    const s1 = makeServiceEvent(
      'web-01',
      'HTTP',
      { timestamp: '2026-12-30T10:00:02Z' },
      { state: 2, output: '503', transitioned: true },
    );
    const downtime: StreamEvent = {
      type: 'downtime',
      source: 'arbiter-1',
      timestamp: '2026-12-30T10:00:03Z',
      data: { host_name: 'web-01' },
    };
    const h2 = makeHostEvent(
      'web-01',
      {
        source: 'sched-b',
        timestamp: '2026-12-30T10:00:04Z',
        long_output_changed: false,
        long_output_sha256: 'sha-2',
      },
      { state: 1, output: 'STILL DOWN', transitioned: false },
    );
    const s2 = makeServiceEvent(
      'web-01',
      'HTTP',
      { timestamp: '2026-12-30T10:00:05Z', long_output_changed: true },
      { state: 2, output: '504', transitioned: false },
    );
    const sOther = makeServiceEvent(
      'web-01',
      'SSH',
      { timestamp: '2026-12-30T10:00:06Z' },
      { state: 0, output: 'SSH OK' },
    );

    const out = coalesceStreamBatch([h1, s1, downtime, h2, s2, sOther]);
    expect(out).toHaveLength(4);

    // First-seen chronological ordering preserved
    expect(out[0]?.type).toBe('host_status');
    expect(out[1]?.type).toBe('service_status');
    expect(out[2]?.type).toBe('downtime');
    expect(out[3]?.type).toBe('service_status');

    // Host merged fields + sticky flags + latest SHA
    expect(out[0]?.source).toBe('sched-b');
    expect(out[0]?.timestamp).toBe('2026-12-30T10:00:04Z');
    expect(out[0]?.long_output_changed).toBe(true);
    expect(out[0]?.long_output_sha256).toBe('sha-2');
    expect(out[0]?.data).toEqual({
      name: 'web-01',
      alias: 'Web 01',
      state: 1,
      output: 'STILL DOWN',
      transitioned: true,
    });

    // Service merged fields + sticky transitioned + sticky long_output_changed
    expect(out[1]?.long_output_changed).toBe(true);
    expect(out[1]?.data).toEqual({
      host_name: 'web-01',
      description: 'HTTP',
      state: 2,
      output: '504',
      transitioned: true,
    });

    // Separate service on same host stays distinct
    expect(out[3]?.data.description).toBe('SSH');

    // Input objects were NOT mutated
    expect(h1.source).toBe('sched-a');
    expect(h1.data.output).toBe('DOWN');
    expect(h1.long_output_sha256).toBe('sha-1');
  });
});

/** Any event of the connection in use starts the wait for the next one again. */
const STILL_THERE = { type: 'schedule_timer', timer: 'silence', delayMs: SILENCE_TIMEOUT_MS } as const;

describe('updateSseModel transitions', () => {
  it('refcounts start/stop and only disconnects when last subscriber leaves', () => {
    const m0 = createInitialSseModel();
    expect(m0.status).toBe('disconnected');
    expect(m0.closed).toBe(true);
    expect(m0.activeSubscribers).toBe(0);

    const t1 = updateSseModel(m0, { type: 'start' });
    expect(t1.model.activeSubscribers).toBe(1);
    expect(t1.model.closed).toBe(false);
    expect(t1.model.status).toBe('connecting');
    expect(t1.model.connectEpoch).toBe(1);
    expect(t1.effects).toEqual([
      { type: 'notify_status' },
      { type: 'request_ticket', epoch: 1 },
    ]);

    // Second subscriber shares the active connection without issuing a new ticket request
    const t2 = updateSseModel(t1.model, { type: 'start' });
    expect(t2.model.activeSubscribers).toBe(2);
    expect(t2.model.connectEpoch).toBe(1);
    expect(t2.effects).toEqual([]);

    // First stop decrements subscriber count without closing
    const t3 = updateSseModel(t2.model, { type: 'stop' });
    expect(t3.model.activeSubscribers).toBe(1);
    expect(t3.model.closed).toBe(false);
    expect(t3.effects).toEqual([]);

    // Final stop tears down timers, source, events, and advances epoch
    const t4 = updateSseModel(t3.model, { type: 'stop' });
    expect(t4.model.activeSubscribers).toBe(0);
    expect(t4.model.closed).toBe(true);
    expect(t4.model.status).toBe('disconnected');
    expect(t4.model.connectEpoch).toBe(2);
    expect(t4.effects).toEqual([
      { type: 'clear_all_timers' },
      { type: 'close_source' },
      { type: 'notify_events' },
      { type: 'notify_status' },
    ]);

    // Extra stop at 0 stays at 0 and avoids duplicate status notification
    const t5 = updateSseModel(t4.model, { type: 'stop' });
    expect(t5.model.activeSubscribers).toBe(0);
    expect(t5.effects).toEqual([
      { type: 'clear_all_timers' },
      { type: 'close_source' },
      { type: 'notify_events' },
    ]);
  });

  it('stays disconnected without requesting a ticket when EventSource is unsupported', () => {
    const m0 = createInitialSseModel();
    const t1 = updateSseModel(m0, { type: 'start', eventSourceSupported: false });
    expect(t1.model.status).toBe('disconnected');
    expect(t1.model.closed).toBe(false);
    expect(t1.effects).toEqual([]);
  });

  it('ignores stale epoch messages after stop/restart', () => {
    const m0 = createInitialSseModel();
    const s1 = updateSseModel(m0, { type: 'start' }); // epoch 1
    const s2 = updateSseModel(s1.model, { type: 'stop' }); // epoch 2
    const s3 = updateSseModel(s2.model, { type: 'start' }); // epoch 3
    expect(s3.model.connectEpoch).toBe(3);

    const staleMessages = [
      { type: 'ticket_succeeded', epoch: 1, ticket: 'stale' },
      { type: 'ticket_unauthorized', epoch: 1 },
      { type: 'ticket_fallback_cookie', epoch: 1 },
      { type: 'ticket_failed', epoch: 1 },
      { type: 'source_connected', epoch: 1 },
      { type: 'source_update', epoch: 1, event: makeHostEvent('web-01'), lastEventId: '99' },
      { type: 'source_resync', epoch: 1 },
      { type: 'source_session_expired', epoch: 1 },
      { type: 'source_error', epoch: 1 },
      { type: 'session_check_authenticated', epoch: 1 },
      { type: 'session_check_unauthorized', epoch: 1 },
      { type: 'session_check_failed', epoch: 1 },
    ] as const;

    for (const stale of staleMessages) {
      const res = updateSseModel(s3.model, stale);
      expect(res.model).toBe(s3.model);
      expect(res.effects).toEqual([]);
    }
  });

  it('handles ticket auth success, HTTP 401 unauthorized, 404/405/501 cookie fallback, and deterministic jittered reconnect', () => {
    const sStart = updateSseModel(createInitialSseModel(), { type: 'start' });

    // Ticket success
    const sOk = updateSseModel(sStart.model, {
      type: 'ticket_succeeded',
      epoch: 1,
      ticket: 'one-shot',
    });
    expect(sOk.model.usingCookieFallback).toBe(false);
    expect(sOk.effects).toEqual([
      { type: 'close_source' },
      { type: 'open_source', epoch: 1, url: '/api/v1/stream?ticket=one-shot' },
      { type: 'schedule_timer', timer: 'silence', delayMs: SILENCE_TIMEOUT_MS },
    ]);

    // Ticket 401 unauthorized
    const sUnauth = updateSseModel(sStart.model, {
      type: 'ticket_unauthorized',
      epoch: 1,
    });
    expect(sUnauth.model.status).toBe('unauthorized');
    expect(sUnauth.model.closed).toBe(true);
    expect(sUnauth.model.connectEpoch).toBe(2);
    expect(sUnauth.effects).toEqual([
      { type: 'clear_all_timers' },
      { type: 'close_source' },
      { type: 'notify_events' },
      { type: 'notify_status' },
      { type: 'handle_unauthorized' },
    ]);

    // Ticket cookie fallback (404/405/501)
    const sCookie = updateSseModel(sStart.model, {
      type: 'ticket_fallback_cookie',
      epoch: 1,
    });
    expect(sCookie.model.usingCookieFallback).toBe(true);
    expect(sCookie.effects).toEqual([
      { type: 'close_source' },
      { type: 'open_source', epoch: 1, url: '/api/v1/stream' },
      { type: 'schedule_timer', timer: 'silence', delayMs: SILENCE_TIMEOUT_MS },
    ]);

    // Ticket network/5xx failure schedules deterministic jittered reconnect range
    const sFail = updateSseModel(sStart.model, { type: 'ticket_failed', epoch: 1 });
    expect(sFail.model.status).toBe('reconnecting');
    expect(sFail.model.attempt).toBe(1);
    expect(sFail.model.reconnectTimerActive).toBe(true);
    expect(sFail.effects).toEqual([
      { type: 'schedule_jittered_timer', timer: 'reconnect', minMs: 1000, maxMs: 1250 },
      { type: 'notify_status' },
    ]);
  });

  it('applies leading-edge update immediately and coalesces subsequent 150ms burst', () => {
    const live = connectLive();
    const ev1 = makeHostEvent('web-01', { timestamp: '2026-12-30T10:00:01Z' }, { output: 'check 1' });
    const ev2 = makeHostEvent(
      'web-01',
      { timestamp: '2026-12-30T10:00:02Z', long_output_changed: true, long_output_sha256: 'sha-a' },
      { state: 1, output: 'check 2', transitioned: true },
    );
    const ev3 = makeHostEvent(
      'web-01',
      { timestamp: '2026-12-30T10:00:03Z' },
      { state: 1, output: 'check 3', transitioned: false },
    );

    // Leading-edge applies immediately and opens 150ms cooldown window
    const t1 = updateSseModel(live, {
      type: 'source_update',
      epoch: live.connectEpoch,
      event: ev1,
      lastEventId: '10',
    });
    expect(t1.model.batchTimerActive).toBe(true);
    expect(t1.model.lastEventId).toBe('10');
    expect(t1.model.events).toHaveLength(1);
    expect(t1.model.pendingUpdates).toHaveLength(0);
    expect(t1.effects).toEqual([
      { type: 'schedule_timer', timer: 'batch', delayMs: UPDATE_BATCH_MS },
      { type: 'apply_stream_batch', events: [ev1] },
      { type: 'notify_events' },
      STILL_THERE,
    ]);

    // Burst events queue into pendingUpdates without emitting apply_stream_batch yet
    const t2 = updateSseModel(t1.model, {
      type: 'source_update',
      epoch: live.connectEpoch,
      event: ev2,
      lastEventId: '11',
    });
    expect(t2.effects).toEqual([STILL_THERE]);
    expect(t2.model.pendingUpdates).toHaveLength(1);
    expect(t2.model.lastEventId).toBe('11');

    const t3 = updateSseModel(t2.model, {
      type: 'source_update',
      epoch: live.connectEpoch,
      event: ev3,
      lastEventId: '12',
    });
    expect(t3.effects).toEqual([STILL_THERE]);
    expect(t3.model.pendingUpdates).toHaveLength(2);
    expect(t3.model.lastEventId).toBe('12');

    // Batch timer fires -> coalesces ev2 + ev3 into one entry preserving sticky flags
    const t4 = updateSseModel(t3.model, { type: 'batch_timer_fired' });
    expect(t4.model.batchTimerActive).toBe(false);
    expect(t4.model.pendingUpdates).toHaveLength(0);
    expect(t4.model.events).toHaveLength(2);
    expect(t4.model.events[0]?.data.output).toBe('check 3');
    expect(t4.model.events[0]?.data.transitioned).toBe(true);
    expect(t4.model.events[0]?.long_output_changed).toBe(true);
    expect(t4.model.events[0]?.long_output_sha256).toBe('sha-a');
    expect(t4.model.events[1]?.data.output).toBe('check 1');
    expect(t4.effects).toEqual([
      {
        type: 'apply_stream_batch',
        events: [
          {
            ...ev3,
            long_output_changed: true,
            long_output_sha256: 'sha-a',
            data: { name: 'web-01', state: 1, output: 'check 3', transitioned: true },
          },
        ],
      },
      { type: 'notify_events' },
    ]);

    // Empty batch_timer_fired after a quiet leading-edge just resets batchTimerActive
    const tQuiet = updateSseModel(t1.model, { type: 'batch_timer_fired' });
    expect(tQuiet.model.batchTimerActive).toBe(false);
    expect(tQuiet.effects).toEqual([]);
  });

  it('excludes perfdata from recent events ring, caps ring at 40, and tolerates malformed frames', () => {
    let model = connectLive();
    const perfEvent: StreamEvent = {
      type: 'perfdata',
      source: 'sched-1',
      timestamp: '2026-12-30T10:00:00Z',
      data: { metric: 'rta' },
    };

    const tSeed = updateSseModel(model, {
      type: 'source_update',
      epoch: model.connectEpoch,
      event: makeHostEvent('seed-host'),
      lastEventId: '77',
    });
    const tCleared = updateSseModel(tSeed.model, { type: 'batch_timer_fired' });
    const tPerf = updateSseModel(tCleared.model, {
      type: 'source_update',
      epoch: tCleared.model.connectEpoch,
      event: perfEvent,
      lastEventId: '',
    });
    expect(tPerf.model.lastEventId).toBe('77');
    expect(tPerf.model.events).toBe(tCleared.model.events);
    expect(tPerf.effects).toEqual([
      { type: 'schedule_timer', timer: 'batch', delayMs: UPDATE_BATCH_MS },
      { type: 'apply_stream_batch', events: [perfEvent] },
      STILL_THERE,
    ]);

    // Malformed frame (event: undefined) still updates lastEventId without batching
    const tBad = updateSseModel(tPerf.model, {
      type: 'source_update',
      epoch: tPerf.model.connectEpoch,
      event: undefined,
      lastEventId: '78',
    });
    expect(tBad.model.lastEventId).toBe('78');
    expect(tBad.effects).toEqual([STILL_THERE]);

    // Ring buffer truncates at MAX_RECENT_EVENTS (40) keeping newest first
    model = connectLive();
    for (let i = 0; i < MAX_RECENT_EVENTS + 5; i += 1) {
      const u = updateSseModel(model, {
        type: 'source_update',
        epoch: model.connectEpoch,
        event: makeHostEvent(`host-${i}`),
      });
      const b = updateSseModel(u.model, { type: 'batch_timer_fired' });
      model = b.model;
    }
    expect(model.events).toHaveLength(MAX_RECENT_EVENTS);
    expect(model.events[0]?.data.name).toBe(`host-${MAX_RECENT_EVENTS + 4}`);
    expect(model.events[MAX_RECENT_EVENTS - 1]?.data.name).toBe('host-5');
  });

  it('flushes pending updates immediately on initial_sync and cancels active batch timer', () => {
    const live = connectLive();
    const t1 = updateSseModel(live, {
      type: 'source_update',
      epoch: live.connectEpoch,
      event: makeHostEvent('web-01'),
    });
    const t2 = updateSseModel(t1.model, {
      type: 'source_update',
      epoch: live.connectEpoch,
      event: makeHostEvent('web-02'),
    });
    expect(t2.model.batchTimerActive).toBe(true);
    expect(t2.model.pendingUpdates).toHaveLength(1);

    const initSync: StreamEvent = {
      type: 'initial_sync',
      source: 'arbiter-1',
      timestamp: '2026-12-30T10:00:10Z',
      data: {},
    };
    const t3 = updateSseModel(t2.model, {
      type: 'source_update',
      epoch: live.connectEpoch,
      event: initSync,
    });
    expect(t3.model.batchTimerActive).toBe(false);
    expect(t3.model.pendingUpdates).toHaveLength(0);
    expect(t3.model.events.map((e) => e.type)).toEqual([
      'initial_sync',
      'host_status',
      'host_status',
    ]);
    expect(t3.effects).toEqual([
      { type: 'cancel_timer', timer: 'batch' },
      { type: 'apply_stream_batch', events: [makeHostEvent('web-02'), initSync] },
      { type: 'notify_events' },
      STILL_THERE,
    ]);
  });

  it('coalesces invalidation keys with 500ms debounce and 2000ms maxWait ceiling', () => {
    const live = connectLive();

    const t1 = updateSseModel(live, {
      type: 'invalidation_keys_queued',
      keys: [['overview'], ['hosts'], ['overview']],
    });
    expect(t1.model.debounceTimerActive).toBe(true);
    expect(t1.model.maxWaitTimerActive).toBe(true);
    expect(t1.model.pendingInvalidationKeys.size).toBe(2);
    expect(t1.effects).toEqual([
      { type: 'schedule_timer', timer: 'debounce', delayMs: COALESCE_DEBOUNCE_MS },
      { type: 'schedule_timer', timer: 'max_wait', delayMs: COALESCE_MAX_WAIT_MS },
    ]);

    const t2 = updateSseModel(t1.model, {
      type: 'invalidation_keys_queued',
      keys: [['hosts'], ['history']],
    });
    expect(t2.model.pendingInvalidationKeys.size).toBe(3);
    expect(t2.effects).toEqual([
      { type: 'cancel_timer', timer: 'debounce' },
      { type: 'schedule_timer', timer: 'debounce', delayMs: COALESCE_DEBOUNCE_MS },
    ]);

    const tDebounce = updateSseModel(t2.model, { type: 'debounce_timer_fired' });
    expect(tDebounce.model.debounceTimerActive).toBe(false);
    expect(tDebounce.model.maxWaitTimerActive).toBe(false);
    expect(tDebounce.model.pendingInvalidationKeys.size).toBe(0);
    expect(tDebounce.effects).toEqual([
      { type: 'cancel_timer', timer: 'max_wait' },
      { type: 'invalidate_queries', queryKeys: [['overview'], ['hosts'], ['history']] },
    ]);

    const tMaxWait = updateSseModel(t2.model, { type: 'max_wait_timer_fired' });
    expect(tMaxWait.model.debounceTimerActive).toBe(false);
    expect(tMaxWait.model.maxWaitTimerActive).toBe(false);
    expect(tMaxWait.model.pendingInvalidationKeys.size).toBe(0);
    expect(tMaxWait.effects).toEqual([
      { type: 'cancel_timer', timer: 'debounce' },
      { type: 'invalidate_queries', queryKeys: [['overview'], ['hosts'], ['history']] },
    ]);

    expect(updateSseModel(tDebounce.model, { type: 'max_wait_timer_fired' }).effects).toEqual([]);
  });

  it('handles source_resync with deterministic jittered timer, set_drop_updates, and pending burst flush', () => {
    const live = connectLive();
    const t1 = updateSseModel(live, {
      type: 'source_update',
      epoch: live.connectEpoch,
      event: makeHostEvent('web-01'),
      lastEventId: '50',
    });
    const t2 = updateSseModel(t1.model, {
      type: 'source_update',
      epoch: live.connectEpoch,
      event: makeHostEvent('web-02'),
      lastEventId: '51',
    });

    const tResync = updateSseModel(t2.model, { type: 'source_resync', epoch: live.connectEpoch });
    expect(tResync.model.lastEventId).toBe('');
    expect(tResync.model.batchTimerActive).toBe(false);
    expect(tResync.model.pendingUpdates).toHaveLength(0);
    expect(tResync.model.resyncTimerActive).toBe(true);
    expect(tResync.effects).toEqual([
      { type: 'cancel_timer', timer: 'batch' },
      { type: 'apply_stream_batch', events: [makeHostEvent('web-02')] },
      { type: 'set_drop_updates', drop: true },
      {
        type: 'schedule_jittered_timer',
        timer: 'resync',
        minMs: RESYNC_JITTER_MIN_MS,
        maxMs: RESYNC_JITTER_MAX_MS,
      },
      { type: 'notify_events' },
      STILL_THERE,
    ]);

    // Duplicate resync while resync timer active does not schedule a second timer
    const tResync2 = updateSseModel(tResync.model, {
      type: 'source_resync',
      epoch: live.connectEpoch,
    });
    expect(tResync2.effects).toEqual([STILL_THERE]);

    // Resync timer fires -> clears dropUpdates and invalidates RESYNC_QUERY_KEYS
    const tFired = updateSseModel(tResync.model, { type: 'resync_timer_fired' });
    expect(tFired.model.resyncTimerActive).toBe(false);
    expect(tFired.effects).toEqual([
      { type: 'set_drop_updates', drop: false },
      { type: 'invalidate_queries', queryKeys: RESYNC_QUERY_KEYS },
    ]);
    for (const expectedKey of [
      ['overview'],
      ['problems'],
      ['hosts'],
      ['host'],
      ['services'],
      ['service'],
      ['history'],
      ['impact-graph'],
      ['topology'],
      ['contact-downtimes'],
      ['config'],
      ['perfdata'],
      ['weather'],
      ['event-console'],
      ['explore'],
      ['problem-groups'],
      ['diagnosis'],
      ['portal-problems'],
      ['portal-events'],
      ['portal-perfdata-batch'],
      ['portal-sla'],
      ['global-search-hosts'],
      ['global-search-services'],
    ]) {
      expect(RESYNC_QUERY_KEYS).toContainEqual(expectedKey);
    }

    // Stopping, resetting, or becoming unauthorized during resync clears dropUpdates
    const stoppedDuringResync = updateSseModel(tResync.model, { type: 'stop' });
    expect(stoppedDuringResync.effects).toContainEqual({ type: 'set_drop_updates', drop: false });
    const resetDuringResync = updateSseModel(tResync.model, { type: 'reset' });
    expect(resetDuringResync.effects).toContainEqual({ type: 'set_drop_updates', drop: false });
    const expiredDuringResync = updateSseModel(tResync.model, {
      type: 'source_session_expired',
      epoch: tResync.model.connectEpoch,
    });
    expect(expiredDuringResync.effects).toContainEqual({ type: 'set_drop_updates', drop: false });
  });

  it('trips jittered resync circuit breaker when a 150ms burst exceeds MAX_PENDING_UPDATES', () => {
    let model = connectLive();

    model = updateSseModel(model, {
      type: 'source_update',
      epoch: model.connectEpoch,
      event: makeHostEvent('host-0'),
      lastEventId: '0',
    }).model;
    expect(model.batchTimerActive).toBe(true);
    expect(model.pendingUpdates).toHaveLength(0);

    for (let i = 1; i <= MAX_PENDING_UPDATES; i += 1) {
      const step = updateSseModel(model, {
        type: 'source_update',
        epoch: model.connectEpoch,
        event: makeHostEvent(`host-${i}`),
        lastEventId: String(i),
      });
      expect(step.effects).toEqual([STILL_THERE]);
      model = step.model;
    }
    expect(model.pendingUpdates).toHaveLength(MAX_PENDING_UPDATES);
    expect(model.resyncTimerActive).toBe(false);

    // Overflowing event clears pendingUpdates, cancels batch timer, arms dropUpdates, and schedules jittered resync
    const overflow = updateSseModel(model, {
      type: 'source_update',
      epoch: model.connectEpoch,
      event: makeHostEvent('host-overflow'),
      lastEventId: String(MAX_PENDING_UPDATES + 1),
    });
    expect(overflow.model.pendingUpdates).toHaveLength(0);
    expect(overflow.model.batchTimerActive).toBe(false);
    expect(overflow.model.resyncTimerActive).toBe(true);
    expect(overflow.model.lastEventId).toBe(String(MAX_PENDING_UPDATES + 1));
    expect(overflow.effects).toEqual([
      { type: 'cancel_timer', timer: 'batch' },
      { type: 'set_drop_updates', drop: true },
      {
        type: 'schedule_jittered_timer',
        timer: 'resync',
        minMs: RESYNC_JITTER_MIN_MS,
        maxMs: RESYNC_JITTER_MAX_MS,
      },
      STILL_THERE,
    ]);

    // Subsequent storm events while resyncTimerActive is true do not re-arm batching or apply
    const duringCooldown = updateSseModel(overflow.model, {
      type: 'source_update',
      epoch: overflow.model.connectEpoch,
      event: makeHostEvent('host-storm'),
      lastEventId: String(MAX_PENDING_UPDATES + 2),
    });
    expect(duringCooldown.effects).toEqual([STILL_THERE]);
    expect(duringCooldown.model.batchTimerActive).toBe(false);
    expect(duringCooldown.model.pendingUpdates).toHaveLength(0);
    expect(duringCooldown.model.lastEventId).toBe(String(MAX_PENDING_UPDATES + 2));

    // Once resync fires, resyncTimerActive and dropUpdates clear and live batching resumes
    const resynced = updateSseModel(duringCooldown.model, { type: 'resync_timer_fired' });
    expect(resynced.model.resyncTimerActive).toBe(false);
    expect(resynced.effects).toEqual([
      { type: 'set_drop_updates', drop: false },
      { type: 'invalidate_queries', queryKeys: RESYNC_QUERY_KEYS },
    ]);

    const resumed = updateSseModel(resynced.model, {
      type: 'source_update',
      epoch: resynced.model.connectEpoch,
      event: makeHostEvent('host-after'),
      lastEventId: String(MAX_PENDING_UPDATES + 3),
    });
    expect(resumed.model.batchTimerActive).toBe(true);
    expect(resumed.effects).toContainEqual({
      type: 'apply_stream_batch',
      events: [makeHostEvent('host-after')],
    });
  });

  it('handles source_error backoff/reconnect and cookie-fallback session verification deterministically', () => {
    const live = connectLive();
    const err1 = updateSseModel(live, { type: 'source_error', epoch: live.connectEpoch });
    expect(err1.model.status).toBe('reconnecting');
    expect(err1.model.attempt).toBe(1);
    expect(err1.model.reconnectTimerActive).toBe(true);
    expect(err1.effects).toEqual([
      { type: 'close_source' },
      { type: 'cancel_timer', timer: 'silence' },
      { type: 'schedule_jittered_timer', timer: 'reconnect', minMs: 1000, maxMs: 1250 },
      { type: 'notify_status' },
    ]);

    // Repeated reconnect request replaces timer with doubled backoff range
    const errDup = updateSseModel(err1.model, { type: 'reconnect_requested' });
    expect(errDup.model.attempt).toBe(2);
    expect(errDup.effects).toEqual([
      { type: 'cancel_timer', timer: 'reconnect' },
      { type: 'schedule_jittered_timer', timer: 'reconnect', minMs: 1500, maxMs: 2500 },
    ]);

    // Reconnect timer fires -> increments epoch, requests fresh ticket, stays in reconnecting
    const reconn = updateSseModel(errDup.model, { type: 'reconnect_timer_fired' });
    expect(reconn.model.reconnectTimerActive).toBe(false);
    expect(reconn.model.status).toBe('reconnecting');
    expect(reconn.model.connectEpoch).toBe(live.connectEpoch + 1);
    expect(reconn.effects).toEqual([{ type: 'request_ticket', epoch: live.connectEpoch + 1 }]);

    // Cookie-fallback error -> triggers check_session instead of immediate reconnect
    const sStart = updateSseModel(createInitialSseModel(), { type: 'start' });
    const sFallback = updateSseModel(sStart.model, {
      type: 'ticket_fallback_cookie',
      epoch: 1,
    });
    const cookieErr = updateSseModel(sFallback.model, { type: 'source_error', epoch: 1 });
    expect(cookieErr.effects).toEqual([
      { type: 'close_source' },
      { type: 'cancel_timer', timer: 'silence' },
      { type: 'check_session', epoch: 1 },
    ]);

    // Session authenticated -> schedules reconnect
    const sessAuth = updateSseModel(cookieErr.model, {
      type: 'session_check_authenticated',
      epoch: 1,
    });
    expect(sessAuth.model.status).toBe('reconnecting');
    expect(sessAuth.effects).toEqual([
      { type: 'schedule_jittered_timer', timer: 'reconnect', minMs: 1000, maxMs: 1250 },
      { type: 'notify_status' },
    ]);

    // Session check network failure -> also schedules reconnect
    const sessFail = updateSseModel(cookieErr.model, {
      type: 'session_check_failed',
      epoch: 1,
    });
    expect(sessFail.model.status).toBe('reconnecting');

    // Session unauthorized -> terminates with handle_unauthorized
    const sessUnauth = updateSseModel(cookieErr.model, {
      type: 'session_check_unauthorized',
      epoch: 1,
    });
    expect(sessUnauth.model.status).toBe('unauthorized');
    expect(sessUnauth.model.closed).toBe(true);
    expect(sessUnauth.effects).toContainEqual({ type: 'handle_unauthorized' });
  });

  it('handles session_expired and reset cleanly', () => {
    const live = connectLive();
    const withEvent = updateSseModel(live, {
      type: 'source_update',
      epoch: live.connectEpoch,
      event: makeHostEvent('web-01'),
      lastEventId: '99',
    }).model;

    const expired = updateSseModel(withEvent, {
      type: 'source_session_expired',
      epoch: withEvent.connectEpoch,
    });
    expect(expired.model.status).toBe('unauthorized');
    expect(expired.model.closed).toBe(true);
    expect(expired.model.events).toEqual([]);
    expect(expired.model.lastEventId).toBe('');
    expect(expired.model.batchTimerActive).toBe(false);
    expect(expired.model.connectEpoch).toBe(withEvent.connectEpoch + 1);
    expect(expired.effects).toEqual([
      { type: 'clear_all_timers' },
      { type: 'close_source' },
      { type: 'notify_events' },
      { type: 'notify_status' },
      { type: 'handle_unauthorized' },
    ]);

    const reset = updateSseModel(withEvent, { type: 'reset' });
    expect(reset.model.status).toBe('disconnected');
    expect(reset.model.closed).toBe(true);
    expect(reset.model.activeSubscribers).toBe(0);
    expect(reset.model.events).toEqual([]);
    expect(reset.model.lastEventId).toBe('');
    expect(reset.model.connectEpoch).toBe(withEvent.connectEpoch + 1);
    expect(reset.effects).toEqual([{ type: 'clear_all_timers' }, { type: 'close_source' }]);
  });

  it('tells what an event changed in what was just read a little later, unless the stream stopped', () => {
    const live = connectLive();
    const deferred = updateSseModel(live, { type: 'aggregates_deferred', delayMs: 1200 });
    expect(deferred.effects).toEqual([{ type: 'schedule_timer', timer: 'aggregates', delayMs: 1200 }]);
    expect(updateSseModel(live, { type: 'aggregates_deferred', delayMs: 0 }).effects).toEqual([]);
    expect(updateSseModel(live, { type: 'aggregates_deferred', delayMs: -50 }).effects).toEqual([]);
    expect(updateSseModel(deferred.model, { type: 'aggregates_timer_fired' }).effects).toEqual([
      { type: 'invalidate_old_aggregates' },
    ]);

    const stopped = updateSseModel(live, { type: 'reset' }).model;
    expect(updateSseModel(stopped, { type: 'aggregates_deferred', delayMs: 1200 }).effects).toEqual([]);
    expect(updateSseModel(stopped, { type: 'aggregates_timer_fired' }).effects).toEqual([]);
  });
});
