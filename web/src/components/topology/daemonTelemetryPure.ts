// SPDX-License-Identifier: AGPL-3.0-or-later

import { ApiError } from '../../api/client';
import type { DaemonInfo, DaemonStats, ResyncDaemonResponse } from '../../api/types';
import { type Phrase, phrase } from '../../i18n/i18n';

export type TelemetryTone = 'neutral' | 'ok' | 'warn' | 'crit';

export interface SlotUtilization {
  readonly running: number;
  readonly max: number;
  readonly percent: number;
  readonly tone: TelemetryTone;
}

export interface DaemonTelemetrySummary {
  readonly hasPollerExecP95: boolean;
  readonly execP95_1m?: number;
  readonly execP95_5m?: number;
  readonly execP95Tone: TelemetryTone;
  readonly showTimeouts: boolean;
  readonly timeouts1m: number;
  readonly timeoutsTone: TelemetryTone;
  readonly slotUtil: SlotUtilization | null;
  readonly hasSchedulerLagP95: boolean;
  readonly latencyP95_1m?: number;
  readonly latencyP95_5m?: number;
  readonly latencyP95Tone: TelemetryTone;
  readonly showOverdue: boolean;
  readonly overdueChecks: number;
  readonly overdueTone: TelemetryTone;
  readonly hasSyncIssue: boolean;
  readonly needsConfigStreak: number;
  readonly syncStreakTone: TelemetryTone;
  readonly lastPushError: string;
  readonly canResync: boolean;
}

export function formatLatencyMs(ms: number | undefined): string {
  if (ms === undefined || !Number.isFinite(ms) || ms < 0) return '—';
  if (ms === 0) return '0ms';
  if (ms < 100) return `${Number(ms.toFixed(1))}ms`;
  if (ms < 1000) return `${Math.round(ms)}ms`;
  if (ms < 10_000) return `${(ms / 1000).toFixed(2)}s`;
  return `${(ms / 1000).toFixed(1)}s`;
}

export function execP95Tone(ms: number): TelemetryTone {
  if (ms >= 5000) return 'crit';
  if (ms >= 1000) return 'warn';
  return 'ok';
}

export function latencyP95Tone(ms: number): TelemetryTone {
  if (ms >= 5000) return 'crit';
  if (ms >= 1000) return 'warn';
  return 'ok';
}

export function timeoutsTone(count: number): TelemetryTone {
  if (count >= 5) return 'crit';
  if (count > 0) return 'warn';
  return 'neutral';
}

export function overdueTone(count: number): TelemetryTone {
  if (count >= 10) return 'crit';
  if (count > 0) return 'warn';
  return 'neutral';
}

export function slotUtilizationTone(ratio: number): TelemetryTone {
  if (ratio >= 0.9) return 'crit';
  if (ratio >= 0.75) return 'warn';
  return 'ok';
}

export function syncStreakTone(streak: number): TelemetryTone {
  if (streak >= 3) return 'crit';
  if (streak > 0) return 'warn';
  return 'neutral';
}

export function computeSlotUtilization(stats: DaemonStats): SlotUtilization | null {
  const max = stats.max_slots;
  if (max === undefined || !Number.isFinite(max) || max <= 0) return null;
  const running = Math.max(0, Math.round(stats.external_in_flight ?? 0));
  const ratio = running / max;
  const percent = Math.min(100, Math.max(0, Math.round(ratio * 100)));
  return {
    running,
    max: Math.round(max),
    percent,
    tone: slotUtilizationTone(ratio),
  };
}

export function summarizeDaemonTelemetry(
  daemon: DaemonInfo,
  isAdmin: boolean,
): DaemonTelemetrySummary {
  const isPoller = daemon.role === 'poller';
  const isScheduler = daemon.role === 'scheduler';

  const execP95_1m = isPoller ? daemon.stats.exec_p95_ms : undefined;
  const execP95_5m = isPoller ? daemon.stats.exec_p95_5m_ms : undefined;
  const hasPollerExecP95 =
    isPoller &&
    ((execP95_1m !== undefined && execP95_1m > 0) ||
      (execP95_5m !== undefined && execP95_5m > 0));
  const timeouts1m = isPoller ? Math.max(0, Math.round(daemon.stats.timeouts_1m ?? 0)) : 0;
  const showTimeouts = isPoller && daemon.stats.timeouts_1m !== undefined;
  const slotUtil = isPoller ? computeSlotUtilization(daemon.stats) : null;

  const latencyP95_1m = isScheduler ? daemon.stats.latency_p95_ms : undefined;
  const latencyP95_5m = isScheduler ? daemon.stats.latency_p95_5m_ms : undefined;
  const hasSchedulerLagP95 =
    isScheduler &&
    ((latencyP95_1m !== undefined && latencyP95_1m > 0) ||
      (latencyP95_5m !== undefined && latencyP95_5m > 0));
  const overdueChecks = isScheduler
    ? Math.max(0, Math.round(daemon.stats.overdue_checks ?? 0))
    : 0;
  const showOverdue = isScheduler && daemon.stats.overdue_checks !== undefined;

  const needsConfigStreak = Math.max(0, Math.round(daemon.needs_config_streak ?? 0));
  const lastPushError = (daemon.last_push_error ?? '').trim();
  const hasSyncIssue = needsConfigStreak > 0 || lastPushError.length > 0;

  return {
    hasPollerExecP95,
    execP95_1m,
    execP95_5m,
    execP95Tone: execP95Tone(execP95_1m ?? execP95_5m ?? 0),
    showTimeouts,
    timeouts1m,
    timeoutsTone: timeoutsTone(timeouts1m),
    slotUtil,
    hasSchedulerLagP95,
    latencyP95_1m,
    latencyP95_5m,
    latencyP95Tone: latencyP95Tone(latencyP95_1m ?? latencyP95_5m ?? 0),
    showOverdue,
    overdueChecks,
    overdueTone: overdueTone(overdueChecks),
    hasSyncIssue,
    needsConfigStreak,
    syncStreakTone: syncStreakTone(needsConfigStreak),
    lastPushError,
    canResync: isAdmin && daemon.role !== 'arbiter',
  };
}

export function classifyResyncError(err: unknown): Phrase {
  if (err instanceof ApiError) {
    if (err.status === 503 || err.code === 'arbiter_unavailable') {
      return phrase('Arbiter unavailable (503): {detail}', { detail: err.message });
    }
    if (err.status === 502 || err.code === 'resync_failed') {
      return phrase('Satellite push failed (502): {detail}', { detail: err.message });
    }
    if (err.status === 404) {
      return phrase('Daemon not found: {detail}', { detail: err.message });
    }
    return phrase('Resync failed: {detail}', { detail: err.message });
  }
  if (err instanceof Error && err.message) {
    return phrase('Resync failed: {detail}', { detail: err.message });
  }
  return phrase('Targeted daemon resync failed.');
}

export function formatResyncSuccess(res: ResyncDaemonResponse): Phrase {
  const hash = res.config_hash ? res.config_hash.slice(0, 8) : '';
  const detail = res.message?.trim() ?? '';
  if (detail && hash) {
    return phrase('Resynced {daemon} ({hash}): {detail}', {
      daemon: res.daemon,
      hash,
      detail,
    });
  }
  if (detail) {
    return phrase('Resynced {daemon}: {detail}', { daemon: res.daemon, detail });
  }
  if (hash) {
    return phrase('Resynced {daemon} to config {hash}.', { daemon: res.daemon, hash });
  }
  return phrase('Resynced {daemon}.', { daemon: res.daemon });
}
