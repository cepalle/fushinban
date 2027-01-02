// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { AlertTriangle, Cpu, GitMerge } from 'lucide-react';
import { api } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import { ImpactGraph, type ImpactGraphFilterState } from '../components/ImpactGraph';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { TabBar } from '../components/TabBar';
import { tabPanelProps } from '../components/tabBarLogic';
import { WallModeButton } from '../components/WallModeButton';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useFilterValues } from '../hooks/useFilterValues';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { type Message, msg, t } from '../i18n/i18n';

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

export const TopologyPage: React.FC = () => {
  const { filters, setFilter, setFilters } = useUrlSyncedFilters(TOPOLOGY_URL_SCHEMA);
  const { tab } = filters;
  const filterValues = useFilterValues();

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
                              return (
                                <div
                                  key={d.name}
                                  className={`rounded-xl border p-3 text-xs space-y-1.5 ${
                                    hasDrift
                                      ? 'border-amber-500/60 bg-amber-500/5 dark:bg-amber-500/10'
                                      : 'border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/70'
                                  }`}
                                >
                                  <div className="flex items-center justify-between gap-2">
                                    <span className="font-mono font-semibold">{d.name}</span>
                                    <div className="flex items-center gap-1">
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
                                  <div className="flex flex-wrap gap-2 pt-1 font-mono text-[10px] text-slate-600 dark:text-slate-300 tabular-nums">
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
