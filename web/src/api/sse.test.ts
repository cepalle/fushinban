// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { QueryClient } from '@tanstack/react-query';
import { patchCacheFromStreamEvent } from './sse';
import type { HostStatus, ServiceStatus, StreamEvent } from './types';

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
