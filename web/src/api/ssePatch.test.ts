// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { InfiniteData } from '@tanstack/react-query';
import { queryKeys } from './queryKeys';
import { RESYNC_QUERY_KEYS } from './sseMachine';
import {
  ENTERPRISE_TRANSITION_KEYS,
  computeInvalidationKeys,
  extractHostStatusPatch,
  extractItems,
  extractServiceStatusPatch,
  hasTransition,
  isInfinitePaginated,
  isTimestampTransition,
  parseStreamEventFrame,
  patchCollectionCache,
  patchDetailRecord,
  patchHostDetailServices,
  readTransitionFields,
  shouldOmitEmptyLongOutput,
} from './ssePatch';
import type { HostStatus, PaginatedResponse, ServiceStatus, StreamEvent } from './types';

function makeHost(name: string, overrides: Partial<HostStatus> = {}): HostStatus {
  return {
    name,
    alias: name,
    address: '10.0.0.1',
    realm: 'All',
    state: 0,
    state_type: 1,
    attempt: 1,
    max_attempts: 3,
    output: 'OK',
    long_output: 'cached long output',
    latency_ms: 1,
    execution_time_ms: 5,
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
    updated_at: '2027-01-01T00:00:00Z',
    ...overrides,
  };
}

function makeService(
  hostName: string,
  description: string,
  overrides: Partial<ServiceStatus> = {},
): ServiceStatus {
  return {
    host_name: hostName,
    description,
    display_name: description,
    realm: 'All',
    state: 0,
    state_type: 1,
    attempt: 1,
    max_attempts: 3,
    output: 'OK',
    long_output: 'cached svc output',
    latency_ms: 1,
    execution_time_ms: 5,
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
    updated_at: '2027-01-01T00:00:00Z',
    ...overrides,
  };
}

describe('ssePatch frame parsing & transition helpers', () => {
  it('parses valid StreamEvent frames and rejects invalid JSON or schemas', () => {
    expect(parseStreamEventFrame('{bad json')).toBeUndefined();
    expect(parseStreamEventFrame(JSON.stringify({}))).toBeUndefined();
    expect(parseStreamEventFrame(JSON.stringify({ type: '' }))).toBeUndefined();

    const minimal = parseStreamEventFrame(JSON.stringify({ type: 'daemon_status', data: null }));
    expect(minimal).toEqual({
      type: 'daemon_status',
      source: '',
      timestamp: '',
      data: {},
    });

    const full = parseStreamEventFrame(
      JSON.stringify({
        type: 'host_status',
        source: 'sched-1',
        timestamp: '2027-01-01T10:00:00Z',
        data: { name: 'web-01', state: 1 },
        long_output_sha256: 'deadbeef',
        long_output_changed: true,
      }),
    );
    expect(full).toEqual({
      type: 'host_status',
      source: 'sched-1',
      timestamp: '2027-01-01T10:00:00Z',
      data: { name: 'web-01', state: 1 },
      long_output_sha256: 'deadbeef',
      long_output_changed: true,
    });
  });

  it('detects transition fields and same-tick timestamp transitions cleanly', () => {
    expect(readTransitionFields(null)).toBeUndefined();
    expect(readTransitionFields([])).toBeUndefined();
    expect(
      readTransitionFields({
        state: 1,
        state_type: 1,
        acknowledged: false,
        in_downtime: true,
        is_problem: true,
        is_impact: false,
        flapping: true,
      }),
    ).toEqual({
      state: 1,
      state_type: 1,
      acknowledged: false,
      in_downtime: true,
      is_problem: true,
      is_impact: false,
      flapping: true,
    });

    expect(hasTransition({ state: 0, acknowledged: false }, { state: 0 })).toBe(false);
    expect(hasTransition({ state: 0 }, { state: 1 })).toBe(true);
    expect(hasTransition({ acknowledged: false }, { acknowledged: true })).toBe(true);
    expect(hasTransition({ in_downtime: false }, { in_downtime: true })).toBe(true);
    expect(hasTransition({ flapping: false }, { flapping: true })).toBe(true);

    expect(
      isTimestampTransition({
        last_check: '2027-01-01T10:00:00Z',
        last_state_change: '2027-01-01T10:00:00Z',
      }),
    ).toBe(true);
    expect(
      isTimestampTransition({
        transitioned: false,
        last_check: '2027-01-01T10:00:00Z',
        last_state_change: '2027-01-01T10:00:00Z',
      }),
    ).toBe(false);
    expect(
      isTimestampTransition({
        last_check: '2027-01-01T10:00:00Z',
        last_state_change: '2027-01-01T09:00:00Z',
      }),
    ).toBe(false);
  });

  it('extracts host and service patches while stripping event-only keys and preserving long_output on hash mutualization', () => {
    expect(
      shouldOmitEmptyLongOutput({
        type: 'host_status',
        source: '',
        timestamp: '',
        data: {},
        long_output_sha256: 'abc',
      }),
    ).toBe(true);
    expect(
      shouldOmitEmptyLongOutput({
        type: 'host_status',
        source: '',
        timestamp: '',
        data: {},
      }),
    ).toBe(false);

    const hostPatch = extractHostStatusPatch(
      {
        name: 'web-01',
        state: 1,
        last_hard_state: 99, // invalid host state ignored
        state_type: 1,
        output: 'DOWN',
        long_output: '',
        transitioned: true, // event-only metadata must NOT leak into cached object
        host_groups: ['web'],
        custom_vars: { env: 'prod' },
      },
      true,
    );
    expect(hostPatch).toEqual({
      name: 'web-01',
      state: 1,
      state_type: 1,
      output: 'DOWN',
      host_groups: ['web'],
      custom_vars: { env: 'prod' },
    });
    expect('long_output' in hostPatch).toBe(false);
    expect('transitioned' in hostPatch).toBe(false);

    const svcPatch = extractServiceStatusPatch(
      {
        host_name: 'web-01',
        description: 'HTTP',
        state: 2,
        last_hard_state: 4,
        output: '503',
        long_output: '',
        bp_rule: '(a,b)',
        service_groups: ['edge'],
      },
      false,
    );
    expect(svcPatch).toMatchObject({
      host_name: 'web-01',
      description: 'HTTP',
      state: 2,
      last_hard_state: 4,
      output: '503',
      long_output: '',
      bp_rule: '(a,b)',
      service_groups: ['edge'],
    });
  });
});

describe('ssePatch collection & detail cache helpers', () => {
  it('handles arrays, paginated objects, and InfiniteData while preserving structural sharing on misses', () => {
    const h1 = makeHost('web-01');
    const h2 = makeHost('web-02');

    // Bare array
    const arr = [h1, h2];
    expect(patchCollectionCache(arr, (h) => h.name === 'missing', { state: 1 })).toBe(arr);
    const patchedArr = patchCollectionCache(arr, (h) => h.name === 'web-01', { state: 1 });
    expect(Array.isArray(patchedArr) && patchedArr[0]?.state).toBe(1);
    expect(Array.isArray(patchedArr) && patchedArr[1]).toBe(h2);

    // PaginatedResponse
    const page: PaginatedResponse<HostStatus> = { items: [h1, h2], total: 2, limit: 50 };
    expect(extractItems(page)).toEqual([h1, h2]);
    expect(patchCollectionCache(page, (h) => h.name === 'missing', { state: 1 })).toBe(page);
    const patchedPage = patchCollectionCache(page, (h) => h.name === 'web-02', { output: 'NEW' });
    expect(
      patchedPage && !Array.isArray(patchedPage) && !isInfinitePaginated(patchedPage)
        ? patchedPage.items[1]?.output
        : null,
    ).toBe('NEW');

    // InfiniteData
    const inf: InfiniteData<PaginatedResponse<HostStatus>> = {
      pages: [
        { items: [h1], total: 2, limit: 1 },
        { items: [h2], total: 2, limit: 1 },
      ],
      pageParams: ['', 'cur-2'],
    };
    expect(isInfinitePaginated(inf)).toBe(true);
    expect(extractItems(inf)).toEqual([h1, h2]);
    expect(patchCollectionCache(inf, (h) => h.name === 'missing', { state: 1 })).toBe(inf);
    const patchedInf = patchCollectionCache(inf, (h) => h.name === 'web-02', { state: 2 });
    expect(isInfinitePaginated(patchedInf)).toBe(true);
    if (isInfinitePaginated(patchedInf)) {
      expect(patchedInf.pages[0]).toBe(inf.pages[0]); // untouched page reused by reference
      expect(patchedInf.pages[1]?.items[0]?.state).toBe(2);
    }
  });

  it('patches detail records and host.services cleanly', () => {
    const h1 = makeHost('web-01');
    const s1 = makeService('web-01', 'HTTP');
    const detail = { host: h1, services: [s1] };

    const nextDetail = patchDetailRecord<HostStatus>(detail, 'host', { output: 'PING OK' });
    expect((nextDetail?.host as HostStatus | undefined)?.output).toBe('PING OK');
    expect(patchDetailRecord<HostStatus>(undefined, 'host', { output: 'X' })).toBeUndefined();

    expect(patchHostDetailServices(detail, 'SSH', { state: 2 })).toBe(detail);
    const nextHostSvcs = patchHostDetailServices(detail, 'HTTP', { state: 2 });
    expect(nextHostSvcs?.services?.[0]?.state).toBe(2);
  });
});

describe('computeInvalidationKeys', () => {
  it('routes every SSE event type through centralized queryKeys and keeps initial_sync aligned with RESYNC_QUERY_KEYS', () => {
    const mk = (type: string, data: Record<string, unknown> = {}): StreamEvent => ({
      type,
      source: 'sched-1',
      timestamp: '2027-01-01T12:00:00Z',
      data,
    });

    // initial_sync must match RESYNC_QUERY_KEYS exactly (no drift!)
    const initSyncKeys = computeInvalidationKeys(mk('initial_sync'));
    expect(initSyncKeys).toEqual(RESYNC_QUERY_KEYS.map((k) => [...k]));
    expect(initSyncKeys).toContainEqual([...queryKeys.globalSearchHosts]);
    expect(initSyncKeys).toContainEqual([...queryKeys.globalSearchServices]);

    expect(computeInvalidationKeys(mk('daemon_status'))).toEqual([
      [...queryKeys.overview],
      [...queryKeys.topology],
    ]);

    expect(computeInvalidationKeys(mk('config_snapshot'))).toEqual([
      [...queryKeys.config],
      [...queryKeys.filterValues],
      [...queryKeys.topology],
      [...queryKeys.impactGraph],
      [...queryKeys.weather],
      [...queryKeys.explore],
      [...queryKeys.problemGroups],
      [...queryKeys.diagnosis],
    ]);

    expect(computeInvalidationKeys(mk('contact_downtime'))).toEqual([
      [...queryKeys.contactDowntimes],
    ]);

    expect(computeInvalidationKeys(mk('perfdata'))).toEqual([
      [...queryKeys.perfdata()],
      [...queryKeys.portalPerfdataBatch],
    ]);

    expect(computeInvalidationKeys(mk('notification'))).toEqual([
      [...queryKeys.history],
      [...queryKeys.eventConsole],
      [...queryKeys.portalEvents],
    ]);

    expect(computeInvalidationKeys(mk('state_history'))).toEqual([
      [...queryKeys.overview],
      [...queryKeys.problems],
      [...queryKeys.history],
      ...ENTERPRISE_TRANSITION_KEYS.map((k) => [...k]),
    ]);

    // Targeted vs broad detail keys for downtime/comment
    expect(
      computeInvalidationKeys(mk('downtime', { host_name: 'web-01', service_desc: 'HTTP' })),
    ).toEqual(
      expect.arrayContaining([
        [...queryKeys.downtimes],
        [...queryKeys.host('web-01')],
        [...queryKeys.service('web-01', 'HTTP')],
      ]),
    );
    expect(computeInvalidationKeys(mk('comment_delete', {}))).toEqual(
      expect.arrayContaining([
        [...queryKeys.comments],
        [...queryKeys.host()],
        [...queryKeys.service()],
      ]),
    );

    // Steady-state host_status without transition returns []
    expect(
      computeInvalidationKeys(mk('host_status', { name: 'web-01', state: 0 }), {
        foundInCache: true,
        transitioned: false,
      }),
    ).toEqual([]);

    // host_status with long_output_changed invalidates detail key even without state transition
    expect(
      computeInvalidationKeys(
        { ...mk('host_status', { name: 'web-01', state: 0 }), long_output_changed: true },
        { foundInCache: true, transitioned: false },
      ),
    ).toEqual([[...queryKeys.host('web-01')]]);

    // Unknown event type returns []
    expect(computeInvalidationKeys(mk('unknown_future_event'))).toEqual([]);
  });
});
