// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { AlertTriangle, Cpu, GitMerge, RefreshCw } from 'lucide-react';
import { api, getSessionUser } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import type { AuthUser } from '../api/types';
import { ImpactGraph, type ImpactGraphFilterState } from '../components/ImpactGraph';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { TabBar } from '../components/TabBar';
import { tabPanelProps } from '../components/tabBarLogic';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { WallModeButton } from '../components/WallModeButton';
import {
  classifyResyncError,
  formatLatencyMs,
  formatResyncSuccess,
  summarizeDaemonTelemetry,
  type TelemetryTone,
} from '../components/topology/daemonTelemetryPure';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useFilterValues } from '../hooks/useFilterValues';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { type Message, msg, t } from '../i18n/i18n';

function pillToneClasses(tone: TelemetryTone): string {
  switch (tone) {
    case 'crit':
      return 'border-rose-500/45 bg-rose-500/15 text-rose-900 dark:text-rose-200 font-semibold';
    case 'warn':
      return 'border-amber-500/45 bg-amber-500/15 text-amber-900 dark:text-amber-200 font-semibold';
    case 'ok':
      return 'border-emerald-500/35 bg-emerald-500/10 text-emerald-900 dark:text-emerald-300';
    case 'neutral':
      return 'border-slate-300 dark:border-slate-700 bg-slate-100 dark:bg-slate-900 text-slate-700 dark:text-slate-300';
  }
}

function slotBarClasses(tone: TelemetryTone): string {
  switch (tone) {
    case 'crit':
      return 'bg-rose-500';
    case 'warn':
      return 'bg-amber-500';
    case 'ok':
    case 'neutral':
      return 'bg-emerald-500';
  }
}

const roleOrder = ['arbiter', 'scheduler', 'poller', 'reactionner', 'broker', 'receiver'] as const;
const roleDescriptions: Record<(typeof roleOrder)[number], Message> = {
  arbiter: msg('Config compiler, realm dispatcher, failover & hot reload'),
  scheduler: msg('Check queues, FSM, bp_rule & root-cause/impact engine'),
  poller: msg('Concurrent active check worker pool'),
  reactionner: msg('Notification & alert dispatch workers'),
  broker: msg('Brok persistence (SQL storage), SSE hub & HTTP API'),
  receiver: msg('Passive check & external command ingestion'),
};

const TOPOLOGY_URL_SCHEMA = {
  tab: { kind: 'enum', values: ['daemons', 'graph'], defaultValue: 'daemons' },
  root: { kind: 'string', defaultValue: '' },
  radius: { kind: 'number', defaultValue: 2, min: 0, max: 10 },
  max_nodes: { kind: 'number', defaultValue: 250, min: 1, max: 1000 },
  realm: { kind: 'string', defaultValue: '' },
  problems_only: { kind: 'boolean', defaultValue: false },
} as const satisfies UrlFilterSchema;

export const TopologyPage: React.FC<{ user?: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const effectiveUser = user ?? getSessionUser();
  const isAdmin = effectiveUser?.role === 'admin';
  const [resyncNotice, setResyncNotice] = useState<ToastNotice | null>(null);
  const [resyncingDaemon, setResyncingDaemon] = useState<string | null>(null);
  const { filters, setFilter, setFilters } = useUrlSyncedFilters(TOPOLOGY_URL_SCHEMA);
  const { tab } = filters;
  const filterValues = useFilterValues();

  const resyncMutation = useMutation({
    mutationFn: (daemonName: string) => api.resyncDaemon(daemonName),
    onMutate: (daemonName) => {
      setResyncNotice(null);
      setResyncingDaemon(daemonName);
    },
    onSuccess: (res) => {
      setResyncNotice({ kind: 'success', message: formatResyncSuccess(res) });
      void qc.invalidateQueries({ queryKey: queryKeys.topology });
    },
    onError: (err) => {
      setResyncNotice({ kind: 'error', message: classifyResyncError(err) });
    },
    onSettled: () => {
      setResyncingDaemon(null);
    },
  });

  const graphFilter: ImpactGraphFilterState = useMemo(
    () => ({
      root: filters.root,
      radius: filters.radius,
      maxNodes: filters.max_nodes,
      realm: filters.realm,
      problemsOnly: filters.problems_only,
    }),
    [filters.root, filters.radius, filters.max_nodes, filters.realm, filters.problems_only],
  );

  const handleGraphFilterChange = (next: ImpactGraphFilterState) => {
    setFilters({
      root: next.root,
      radius: next.radius,
      max_nodes: next.maxNodes,
      realm: next.realm,
      problems_only: next.problemsOnly,
    });
  };

  const debouncedRoot = useDebouncedValue(graphFilter.root.trim(), 250);
  const refetchInterval = useFallbackRefetchInterval(15_000, 30_000);

  const topoQuery = useQuery({
    queryKey: queryKeys.topology,
    queryFn: api.topology,
    enabled: tab === 'daemons',
    refetchInterval,
  });

  // Strictly gated on tab === 'graph' so viewing the 6 Daemons tab never downloads the graph.
  const graphQuery = useQuery({
    queryKey: [
      ...queryKeys.impactGraph,
      {
        root: debouncedRoot,
        radius: graphFilter.radius,
        max_nodes: graphFilter.maxNodes,
        realm: graphFilter.realm,
        problems_only: graphFilter.problemsOnly,
      },
    ],
    queryFn: () =>
      api.impactGraph({
        root: debouncedRoot || undefined,
        radius: graphFilter.radius,
        max_nodes: graphFilter.maxNodes,
        realm: graphFilter.realm || undefined,
        problems_only: graphFilter.problemsOnly || undefined,
      }),
    enabled: tab === 'graph',
    placeholderData: keepPreviousData,
    refetchInterval,
  });

  const topo = topoQuery.data;
  const graph = graphQuery.data;

  const driftedCount = useMemo(() => {
    if (!topo?.config_hash) return 0;
    return topo.daemons.filter(
      (d) => Boolean(d.config_hash) && d.config_hash !== topo.config_hash,
    ).length;
  }, [topo]);

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('Topology & Impact Graph')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Distributed 6-daemon Fushinban cluster health, config hash sync, and interactive causal dependency DAG.')}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <TabBar
            label={t('Topology views')}
            idPrefix="topology"
            activeId={tab}
            onChange={(id) => setFilter('tab', id, { replace: false })}
            tabs={[
              {
                id: 'daemons',
                label: t('6 Daemons'),
                icon: Cpu,
                badge:
                  driftedCount > 0 ? (
                    <span
                      data-testid="topology-tab-drift-badge"
                      className="rounded bg-amber-500/25 px-1.5 py-0.5 font-mono text-[10px] font-bold text-amber-900 dark:text-amber-200"
                    >
                      DRIFT ({driftedCount})
                    </span>
                  ) : undefined,
              },
              { id: 'graph', label: t('Impact DAG'), icon: GitMerge },
            ]}
          />
          <WallModeButton />
        </div>
      </div>

      <div {...tabPanelProps('topology', tab)}>
        {tab === 'daemons' ? (
          <QueryStateGuard
            isLoading={topoQuery.isLoading}
            isError={topoQuery.isError}
            error={topoQuery.error}
            hasData={Boolean(topo)}
            loadingLabel={t('Loading cluster daemon topology…')}
            title={t('Unable to load cluster topology')}
            onRetry={() => void topoQuery.refetch()}
          >
            {topo && (
              <div className="space-y-5">
                <div className="flex flex-wrap items-center gap-4 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 px-4 py-3 text-xs font-mono">
                  <span>
                    {t('Config SHA-256:')}{' '}
                    <strong className="break-all text-sky-700 dark:text-sky-400">
                      {topo.config_hash || '—'}
                    </strong>
                  </span>
                  <span>
                    {t('Daemons:')}{' '}
                    <strong className="text-emerald-800 dark:text-emerald-400">
                      {t('{healthy}/{total} healthy', {
                        healthy: topo.daemons.filter((d) => d.healthy).length,
                        total: topo.daemons.length,
                      })}
                    </strong>
                  </span>
                  <span>
                    {t('Realms:')}{' '}
                    <strong>{topo.realms.map((r) => r.name).join(', ') || t('All')}</strong>
                  </span>
                  {driftedCount > 0 && (
                    <span
                      role="status"
                      data-testid="topology-drift-summary"
                      className="inline-flex items-center gap-1.5 rounded-md border border-amber-500/50 bg-amber-500/15 px-2 py-0.5 font-sans text-[11px] font-semibold text-amber-900 dark:text-amber-200"
                    >
                      <AlertTriangle className="h-3.5 w-3.5 shrink-0 text-amber-500" aria-hidden="true" />
                      {t('{count} daemon(s) out of sync with Arbiter config hash', {
                        count: driftedCount,
                      })}
                    </span>
                  )}
                </div>

                <ToastBanner notice={resyncNotice} onDismiss={() => setResyncNotice(null)} />

                <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3">
                  {roleOrder.map((role) => {
                    const items = topo.daemons.filter((d) => d.role === role);
                    return (
                      <div
                        key={role}
                        className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-3"
                      >
                        <div>
                          <div className="flex items-center justify-between">
                            <h2 className="text-sm font-bold uppercase tracking-wider text-sky-700 dark:text-sky-400">
                              {role}
                            </h2>
                            <span className="rounded bg-slate-200 dark:bg-slate-800 px-2 py-0.5 font-mono text-[10px] text-slate-700 dark:text-slate-300">
                              {items.length}
                            </span>
                          </div>
                          <p className="mt-0.5 text-xs text-slate-600 dark:text-slate-400">
                            {t(roleDescriptions[role])}
                          </p>
                        </div>

                        <div className="space-y-2">
                          {items.length === 0 ? (
                            <div className="rounded-lg border border-dashed border-slate-300 dark:border-slate-700 p-3 text-xs text-slate-600 dark:text-slate-400">
                              {t('No instances registered')}
                            </div>
                          ) : (
                            items.map((d) => {
                              const hasDrift =
                                Boolean(topo.config_hash) &&
                                Boolean(d.config_hash) &&
                                d.config_hash !== topo.config_hash;
                              const telemetry = summarizeDaemonTelemetry(d, isAdmin);
                              const hasTelemetryPills =
                                telemetry.hasPollerExecP95 ||
                                telemetry.showTimeouts ||
                                telemetry.hasSchedulerLagP95 ||
                                telemetry.showOverdue;
                              return (
                                <div
                                  key={d.name}
                                  className={`rounded-xl border p-3 text-xs space-y-2 ${
                                    hasDrift || telemetry.hasSyncIssue
                                      ? 'border-amber-500/60 bg-amber-500/5 dark:bg-amber-500/10'
                                      : 'border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/70'
                                  }`}
                                >
                                  <div className="flex items-center justify-between gap-2">
                                    <span className="font-mono font-semibold">{d.name}</span>
                                    <div className="flex flex-wrap items-center justify-end gap-1">
                                      {hasDrift && (
                                        <span
                                          data-testid={`daemon-drift-${d.name}`}
                                          title={t(
                                            'Config hash mismatch: daemon has {actual}, cluster expects {expected}',
                                            {
                                              actual: d.config_hash.slice(0, 12),
                                              expected: topo.config_hash.slice(0, 12),
                                            },
                                          )}
                                          className="inline-flex items-center gap-1 rounded bg-amber-500/25 px-1.5 py-0.5 font-mono text-[10px] font-bold text-amber-900 dark:text-amber-200"
                                        >
                                          <AlertTriangle className="h-3 w-3" aria-hidden="true" />
                                          DRIFT
                                        </span>
                                      )}
                                      {telemetry.needsConfigStreak > 0 && (
                                        <span
                                          data-testid={`daemon-sync-streak-${d.name}`}
                                          title={t(
                                            'Consecutive Arbiter resync backoff retries while satellite requests config',
                                          )}
                                          className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[10px] ${pillToneClasses(telemetry.syncStreakTone)}`}
                                        >
                                          {t('sync retry ×{count}', {
                                            count: telemetry.needsConfigStreak,
                                          })}
                                        </span>
                                      )}
                                      {d.spare && (
                                        <span className="rounded bg-amber-500/20 px-1.5 py-0.5 font-mono text-[10px] text-amber-800 dark:text-amber-300">
                                          SPARE
                                        </span>
                                      )}
                                      <span
                                        className={`rounded px-1.5 py-0.5 font-mono text-[10px] font-semibold ${
                                          d.healthy
                                            ? 'bg-emerald-500/20 text-emerald-800 dark:text-emerald-400'
                                            : 'bg-rose-500/20 text-rose-800 dark:text-rose-400'
                                        }`}
                                      >
                                        {d.healthy ? (d.active ? 'ACTIVE' : 'STANDBY') : 'DOWN'}
                                      </span>
                                    </div>
                                  </div>
                                  <div className="flex flex-wrap gap-x-3 gap-y-0.5 font-mono text-[11px] text-slate-600 dark:text-slate-400">
                                    <span>realm={d.realm}</span>
                                    <span>
                                      {d.address}:{d.port}
                                    </span>
                                    <span className={hasDrift ? 'font-semibold text-amber-800 dark:text-amber-300' : ''}>
                                      hash={d.config_hash.slice(0, 8) || '—'}
                                    </span>
                                  </div>

                                  {hasTelemetryPills && (
                                    <div className="flex flex-wrap items-center gap-1.5 pt-0.5 font-mono text-[10px] tabular-nums">
                                      {telemetry.hasPollerExecP95 && (
                                        <span
                                          data-testid={`daemon-exec-p95-${d.name}`}
                                          title={t('Check execution p95: {p1m} (1m) · {p5m} (5m)', {
                                            p1m: formatLatencyMs(telemetry.execP95_1m),
                                            p5m: formatLatencyMs(telemetry.execP95_5m),
                                          })}
                                          className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 ${pillToneClasses(telemetry.execP95Tone)}`}
                                        >
                                          <span>
                                            {t('exec p95 {value}', {
                                              value: formatLatencyMs(telemetry.execP95_1m ?? 0),
                                            })}
                                          </span>
                                          {telemetry.execP95_5m !== undefined &&
                                            telemetry.execP95_5m > 0 && (
                                              <span className="opacity-75">
                                                {`(5m ${formatLatencyMs(telemetry.execP95_5m)})`}
                                              </span>
                                            )}
                                        </span>
                                      )}
                                      {telemetry.showTimeouts && (
                                        <span
                                          data-testid={`daemon-timeouts-${d.name}`}
                                          title={t('Check execution timeouts over the last 1 minute')}
                                          className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 ${pillToneClasses(telemetry.timeoutsTone)}`}
                                        >
                                          {t('timeouts (1m): {count}', {
                                            count: telemetry.timeouts1m,
                                          })}
                                        </span>
                                      )}
                                      {telemetry.hasSchedulerLagP95 && (
                                        <span
                                          data-testid={`daemon-lag-p95-${d.name}`}
                                          title={t('Scheduling lag p95: {p1m} (1m) · {p5m} (5m)', {
                                            p1m: formatLatencyMs(telemetry.latencyP95_1m),
                                            p5m: formatLatencyMs(telemetry.latencyP95_5m),
                                          })}
                                          className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 ${pillToneClasses(telemetry.latencyP95Tone)}`}
                                        >
                                          <span>
                                            {t('lag p95 {value}', {
                                              value: formatLatencyMs(telemetry.latencyP95_1m ?? 0),
                                            })}
                                          </span>
                                          {telemetry.latencyP95_5m !== undefined &&
                                            telemetry.latencyP95_5m > 0 && (
                                              <span className="opacity-75">
                                                {`(5m ${formatLatencyMs(telemetry.latencyP95_5m)})`}
                                              </span>
                                            )}
                                        </span>
                                      )}
                                      {telemetry.showOverdue && (
                                        <span
                                          data-testid={`daemon-overdue-${d.name}`}
                                          title={t('Queued active checks past their scheduled execution time')}
                                          className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 ${pillToneClasses(telemetry.overdueTone)}`}
                                        >
                                          {t('overdue: {count}', {
                                            count: telemetry.overdueChecks,
                                          })}
                                        </span>
                                      )}
                                    </div>
                                  )}

                                  {telemetry.slotUtil && (
                                    <div
                                      data-testid={`daemon-slots-${d.name}`}
                                      title={t('External plugin slots in use (excludes pure-Go built-in checks)')}
                                      className="space-y-1 pt-0.5"
                                    >
                                      <div className="flex items-center justify-between font-mono text-[10px] text-slate-600 dark:text-slate-300 tabular-nums">
                                        <span>{t('Worker slots')}</span>
                                        <span>
                                          {telemetry.slotUtil.running}/{telemetry.slotUtil.max} (
                                          {telemetry.slotUtil.percent}%)
                                        </span>
                                      </div>
                                      <div
                                        role="progressbar"
                                        aria-label={t('Worker slot utilization for {name}', {
                                          name: d.name,
                                        })}
                                        aria-valuemin={0}
                                        aria-valuemax={telemetry.slotUtil.max}
                                        aria-valuenow={telemetry.slotUtil.running}
                                        className="h-1.5 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800"
                                      >
                                        <div
                                          className={`h-full rounded-full transition-all ${slotBarClasses(telemetry.slotUtil.tone)}`}
                                          style={{ width: `${telemetry.slotUtil.percent}%` }}
                                        />
                                      </div>
                                    </div>
                                  )}

                                  {telemetry.lastPushError && (
                                    <div
                                      data-testid={`daemon-push-error-${d.name}`}
                                      className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1.5 text-[11px] text-rose-900 dark:text-rose-200 space-y-0.5"
                                    >
                                      <div className="flex items-center gap-1 font-semibold">
                                        <AlertTriangle className="h-3 w-3 shrink-0" aria-hidden="true" />
                                        <span>{t('Last config push error:')}</span>
                                      </div>
                                      <div className="font-mono text-[10px] break-words">
                                        {telemetry.lastPushError}
                                      </div>
                                    </div>
                                  )}

                                  <div className="flex flex-wrap gap-2 pt-0.5 font-mono text-[10px] text-slate-600 dark:text-slate-300 tabular-nums">
                                    {d.stats.checks_executed !== undefined &&
                                      d.stats.checks_executed > 0 && (
                                        <span>checks={d.stats.checks_executed}</span>
                                      )}
                                    {d.stats.avg_exec_ms !== undefined && d.stats.avg_exec_ms > 0 && (
                                      <span>{`avg=${d.stats.avg_exec_ms.toFixed(1)}ms`}</span>
                                    )}
                                    {d.stats.broks_emitted !== undefined &&
                                      d.stats.broks_emitted > 0 && (
                                        <span>emitted={d.stats.broks_emitted}</span>
                                      )}
                                    {d.stats.broks_processed !== undefined &&
                                      d.stats.broks_processed > 0 && (
                                        <span>processed={d.stats.broks_processed}</span>
                                      )}
                                    {d.stats.actions_sent !== undefined &&
                                      d.stats.actions_sent > 0 && (
                                        <span>alerts={d.stats.actions_sent}</span>
                                      )}
                                    {d.stats.alerts_held !== undefined &&
                                      d.stats.alerts_held > 0 && (
                                        <span
                                          className="font-semibold text-amber-800 dark:text-amber-400"
                                          title={t(
                                            'Alerts held back because another scheduler could send them too',
                                          )}
                                        >
                                          held={d.stats.alerts_held}
                                        </span>
                                      )}
                                    {d.stats.alerts_unconfirmed !== undefined &&
                                      d.stats.alerts_unconfirmed > 0 && (
                                        <span
                                          className="font-semibold text-amber-800 dark:text-amber-400"
                                          title={t(
                                            'Alerts that may not have been sent, and were not sent again',
                                          )}
                                        >
                                          unconfirmed={d.stats.alerts_unconfirmed}
                                        </span>
                                      )}
                                    {d.stats.ingest_lag_seconds !== undefined &&
                                      d.stats.ingest_lag_seconds >= 5 && (
                                        <span
                                          className="font-semibold text-amber-800 dark:text-amber-400"
                                          title={t(
                                            'The data shown is late: a scheduler or the database does not answer',
                                          )}
                                        >
                                          {`late=${Math.round(d.stats.ingest_lag_seconds)}s`}
                                        </span>
                                      )}
                                    {d.stats.host_count !== undefined && d.stats.host_count > 0 && (
                                      <span>hosts={d.stats.host_count}</span>
                                    )}
                                    {d.stats.passive_received !== undefined &&
                                      d.stats.passive_received > 0 && (
                                        <span>passive={d.stats.passive_received}</span>
                                      )}
                                  </div>

                                  {telemetry.canResync && (
                                    <div className="flex justify-end border-t border-slate-200/80 dark:border-slate-800/80 pt-2">
                                      <button
                                        type="button"
                                        disabled={resyncMutation.isPending}
                                        data-testid={`daemon-resync-${d.name}`}
                                        aria-label={t('Resync config to {name}', { name: d.name })}
                                        onClick={() => resyncMutation.mutate(d.name)}
                                        className="inline-flex items-center gap-1 rounded-md border border-sky-500/40 bg-sky-500/10 px-2.5 py-1 text-[11px] font-semibold text-sky-800 dark:text-sky-300 hover:bg-sky-500/20 disabled:cursor-not-allowed disabled:opacity-50"
                                      >
                                        <RefreshCw
                                          className={`h-3 w-3 ${resyncingDaemon === d.name ? 'animate-spin' : ''}`}
                                          aria-hidden="true"
                                        />
                                        {resyncingDaemon === d.name
                                          ? t('Resyncing…')
                                          : t('Resync Config')}
                                      </button>
                                    </div>
                                  )}
                                </div>
                              );
                            })
                          )}
                        </div>
                      </div>
                    );
                  })}
                </div>
              </div>
            )}
          </QueryStateGuard>
        ) : (
          <QueryStateGuard
            isLoading={graphQuery.isLoading}
            isError={graphQuery.isError}
            error={graphQuery.error}
            hasData={Boolean(graph)}
            loadingLabel={t('Loading causal graph…')}
            title={t('Unable to load impact dependency graph')}
            onRetry={() => void graphQuery.refetch()}
          >
            {graph && (
              <div className="space-y-3">
                <div className="flex flex-wrap gap-4 text-xs text-slate-600 dark:text-slate-400">
                  <span className="inline-flex items-center gap-1.5">
                    <span className="h-2.5 w-2.5 rounded-full bg-rose-500" />{' '}
                    {t('Root Problem / Critical')}
                  </span>
                  <span className="inline-flex items-center gap-1.5">
                    <span className="h-2.5 w-2.5 rounded-full bg-violet-500" />{' '}
                    {t('Impact / Unreachable')}
                  </span>
                  <span className="inline-flex items-center gap-1.5">
                    <span className="h-2.5 w-2.5 rounded-full bg-amber-500" />{' '}
                    {t('Parent Edge / Warning')}
                  </span>
                  <span className="inline-flex items-center gap-1.5">
                    <span className="h-2.5 w-2.5 rounded-full bg-sky-400" /> {t('BP Rule Edge')}
                  </span>
                  <span className="inline-flex items-center gap-1.5">
                    <span
                      aria-hidden="true"
                      className="inline-block w-5 border-t-2 border-dashed border-slate-500 dark:border-slate-400"
                    />{' '}
                    {t('Service Dependency')}
                  </span>
                  <span className="inline-flex items-center gap-1.5">
                    <span className="h-2.5 w-2.5 rounded-full bg-emerald-500" /> {t('Healthy')}
                  </span>
                </div>
                <ImpactGraph
                  data={graph}
                  realms={filterValues.realms}
                  filter={graphFilter}
                  onFilterChange={handleGraphFilterChange}
                />
              </div>
            )}
          </QueryStateGuard>
        )}
      </div>
    </div>
  );
};
