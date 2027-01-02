// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { ApiError } from '../../api/client';
import type { DaemonInfo } from '../../api/types';
import { show } from '../../i18n/i18n';
import {
  classifyResyncError,
  computeSlotUtilization,
  execP95Tone,
  formatLatencyMs,
  formatResyncSuccess,
  latencyP95Tone,
  overdueTone,
  slotUtilizationTone,
  summarizeDaemonTelemetry,
  syncStreakTone,
  timeoutsTone,
} from './daemonTelemetryPure';

function makeDaemon(overrides: Partial<DaemonInfo> = {}): DaemonInfo {
  return {
    name: 'poller-01',
    role: 'poller',
    realm: 'All',
    address: '10.0.0.10',
    port: 7771,
    spare: false,
    active: true,
    healthy: true,
    config_hash: 'abcdef1234567890',
    version: '1.0.0',
    last_heartbeat: '2027-01-02T08:00:00Z',
    started_at: '2027-01-02T07:00:00Z',
    stats: {},
    ...overrides,
  };
}

describe('daemonTelemetryPure', () => {
  it('formats millisecond durations cleanly across scales', () => {
    expect(formatLatencyMs(undefined)).toBe('—');
    expect(formatLatencyMs(Number.NaN)).toBe('—');
    expect(formatLatencyMs(-5)).toBe('—');
    expect(formatLatencyMs(0)).toBe('0ms');
    expect(formatLatencyMs(4.25)).toBe('4.3ms');
    expect(formatLatencyMs(42.5)).toBe('42.5ms');
    expect(formatLatencyMs(250.4)).toBe('250ms');
    expect(formatLatencyMs(1450)).toBe('1.45s');
    expect(formatLatencyMs(12340)).toBe('12.3s');
  });

  it('classifies telemetry tones according to SRE thresholds', () => {
    expect(execP95Tone(120)).toBe('ok');
    expect(execP95Tone(1000)).toBe('warn');
    expect(execP95Tone(5000)).toBe('crit');

    expect(latencyP95Tone(250)).toBe('ok');
    expect(latencyP95Tone(1500)).toBe('warn');
    expect(latencyP95Tone(6000)).toBe('crit');

    expect(timeoutsTone(0)).toBe('neutral');
    expect(timeoutsTone(1)).toBe('warn');
    expect(timeoutsTone(5)).toBe('crit');

    expect(overdueTone(0)).toBe('neutral');
    expect(overdueTone(4)).toBe('warn');
    expect(overdueTone(10)).toBe('crit');

    expect(slotUtilizationTone(0.5)).toBe('ok');
    expect(slotUtilizationTone(0.75)).toBe('warn');
    expect(slotUtilizationTone(0.95)).toBe('crit');

    expect(syncStreakTone(0)).toBe('neutral');
    expect(syncStreakTone(1)).toBe('warn');
    expect(syncStreakTone(3)).toBe('crit');
  });

  it('computes worker slot utilization from external_in_flight so built-in checks never falsely saturate', () => {
    expect(computeSlotUtilization({})).toBeNull();
    expect(computeSlotUtilization({ max_slots: 0, external_in_flight: 4 })).toBeNull();
    expect(
      computeSlotUtilization({ max_slots: 126, checks_in_flight: 8113, external_in_flight: 0 }),
    ).toEqual({
      running: 0,
      max: 126,
      percent: 0,
      tone: 'ok',
    });
    expect(computeSlotUtilization({ max_slots: 126, checks_in_flight: 8113 })).toEqual({
      running: 0,
      max: 126,
      percent: 0,
      tone: 'ok',
    });
    expect(computeSlotUtilization({ max_slots: 64, external_in_flight: 16 })).toEqual({
      running: 16,
      max: 64,
      percent: 25,
      tone: 'ok',
    });
    expect(computeSlotUtilization({ max_slots: 20, external_in_flight: 16 })).toEqual({
      running: 16,
      max: 20,
      percent: 80,
      tone: 'warn',
    });
    expect(computeSlotUtilization({ max_slots: 10, external_in_flight: 14 })).toEqual({
      running: 14,
      max: 10,
      percent: 100,
      tone: 'crit',
    });
  });

  it('summarizes poller, scheduler, arbiter, and sync diagnostic fields accurately', () => {
    const poller = makeDaemon({
      role: 'poller',
      stats: {
        exec_p95_ms: 48.2,
        exec_p95_5m_ms: 61.5,
        timeouts_1m: 2,
        checks_in_flight: 5000,
        external_in_flight: 48,
        max_slots: 64,
      },
    });
    const pollerSummary = summarizeDaemonTelemetry(poller, true);
    expect(pollerSummary.hasPollerExecP95).toBe(true);
    expect(pollerSummary.execP95_1m).toBe(48.2);
    expect(pollerSummary.execP95_5m).toBe(61.5);
    expect(pollerSummary.showTimeouts).toBe(true);
    expect(pollerSummary.timeouts1m).toBe(2);
    expect(pollerSummary.timeoutsTone).toBe('warn');
    expect(pollerSummary.slotUtil).toEqual({ running: 48, max: 64, percent: 75, tone: 'warn' });
    expect(pollerSummary.canResync).toBe(true);

    const scheduler = makeDaemon({
      name: 'sched-01',
      role: 'scheduler',
      needs_config_streak: 4,
      last_push_error: '  dial tcp 10.0.0.20:7768: i/o timeout  ',
      stats: {
        latency_p95_ms: 1250,
        latency_p95_5m_ms: 820,
        overdue_checks: 12,
      },
    });
    const schedSummary = summarizeDaemonTelemetry(scheduler, false);
    expect(schedSummary.hasSchedulerLagP95).toBe(true);
    expect(schedSummary.latencyP95Tone).toBe('warn');
    expect(schedSummary.showOverdue).toBe(true);
    expect(schedSummary.overdueChecks).toBe(12);
    expect(schedSummary.overdueTone).toBe('crit');
    expect(schedSummary.hasSyncIssue).toBe(true);
    expect(schedSummary.needsConfigStreak).toBe(4);
    expect(schedSummary.syncStreakTone).toBe('crit');
    expect(schedSummary.lastPushError).toBe('dial tcp 10.0.0.20:7768: i/o timeout');
    expect(schedSummary.canResync).toBe(false);

    const arbiter = makeDaemon({ name: 'arbiter-01', role: 'arbiter' });
    expect(summarizeDaemonTelemetry(arbiter, true).canResync).toBe(false);
  });

  it('distinguishes 503 arbiter unavailable vs 502 satellite push failed errors', () => {
    const err503 = new ApiError(503, 'active arbiter is unavailable', undefined, {
      status: 503,
      detail: 'active arbiter is unavailable',
      code: 'arbiter_unavailable',
    });
    expect(show(classifyResyncError(err503))).toContain('Arbiter unavailable (503)');

    const err502 = new ApiError(502, 'connection refused', undefined, {
      status: 502,
      detail: 'connection refused',
      code: 'resync_failed',
    });
    expect(show(classifyResyncError(err502))).toContain('Satellite push failed (502)');
    expect(show(classifyResyncError(err502))).toContain('connection refused');

    const err404 = new ApiError(404, 'daemon not found');
    expect(show(classifyResyncError(err404))).toContain('Daemon not found');

    expect(show(classifyResyncError(new Error('network reset')))).toContain('network reset');
    expect(show(classifyResyncError('unknown'))).toBe('Targeted daemon resync failed.');
  });

  it('formats resync success notices clearly', () => {
    expect(
      show(
        formatResyncSuccess({
          ok: true,
          daemon: 'sched-01',
          config_hash: 'deadbeef12345678',
          message: 'config pushed immediately',
        }),
      ),
    ).toBe('Resynced sched-01 (deadbeef): config pushed immediately');

    expect(
      show(formatResyncSuccess({ ok: true, daemon: 'poller-01', config_hash: '11223344aabb' })),
    ).toBe('Resynced poller-01 to config 11223344.');

    expect(show(formatResyncSuccess({ ok: true, daemon: 'broker-01' }))).toBe(
      'Resynced broker-01.',
    );
  });
});
