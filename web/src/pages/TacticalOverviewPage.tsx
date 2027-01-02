// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { AlertTriangle, CheckCircle2, Cpu, Pause, Play, Radio, ShieldAlert } from 'lucide-react';
import { api } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval, useStreamEvents } from '../api/sse';
import type { StreamEvent } from '../api/types';
import { BusinessImpactBar, StateBadge } from '../components/StateBadge';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { SegmentedControl } from '../components/SegmentedControl';
import { WallModeButton } from '../components/WallModeButton';
import { Timestamp } from '../components/Timestamp';
import { objectLabel } from '../utils/objectLink';
import { formatCount } from '../utils/numberFormat';
import { DataTable } from '../components/DataTable';
import { InspectLink } from '../components/inspector/InspectLink';
import { inspectObject } from '../components/inspector/inspectTarget';
import { ProblemsWidget } from '../components/portal/widgets/ProblemsWidget';
import { StatusWidget } from '../components/portal/widgets/StatusWidget';
import { show, t } from '../i18n/i18n';
import {
  BROK_STREAM_FILTERS,
  BROK_STREAM_FILTER_LABELS,
  classifyBrokEvent,
  daemonKpiAccent,
  extractBrokTarget,
  hostKpiAccent,
  matchesBrokStreamFilter,
  problemKpiAccent,
  serviceKpiAccent,
  summarizeDaemonRoles,
  type BrokBadgeCategory,
  type BrokStreamFilter,
  type DaemonRoleHealth,
  type KpiAccent,
} from './tacticalOverview';

function accentBorderClass(accent: KpiAccent): string {
  switch (accent) {
    case 'critical':
      return 'border-t-2 border-t-rose-500';
    case 'warning':
      return 'border-t-2 border-t-amber-500';
    case 'healthy':
      return 'border-t-2 border-t-emerald-500';
    case 'neutral':
      return 'border-t-2 border-t-slate-300 dark:border-t-slate-700';
  }
}

function daemonDotClass(health: DaemonRoleHealth): string {
  switch (health) {
    case 'healthy':
      return 'bg-emerald-500';
    case 'degraded':
      return 'bg-amber-500';
    case 'down':
      return 'bg-rose-500';
    case 'unknown':
      return 'bg-slate-400 dark:bg-slate-600';
  }
}

function daemonPillClass(health: DaemonRoleHealth): string {
  switch (health) {
    case 'healthy':
      return 'text-emerald-900 dark:text-emerald-300 bg-emerald-500/10';
    case 'degraded':
      return 'text-amber-900 dark:text-amber-300 bg-amber-500/15';
    case 'down':
      return 'text-rose-900 dark:text-rose-300 bg-rose-500/15';
    case 'unknown':
      return 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40';
  }
}

function brokCategoryBadgeClass(category: BrokBadgeCategory): string {
  switch (category) {
    case 'check':
      return 'border-sky-500/35 bg-sky-500/10 text-sky-800 dark:text-sky-300';
    case 'state_change':
      return 'border-amber-500/35 bg-amber-500/15 text-amber-900 dark:text-amber-300';
    case 'alert':
      return 'border-rose-500/35 bg-rose-500/15 text-rose-800 dark:text-rose-300';
    case 'system':
      return 'border-slate-300/80 bg-slate-200/70 text-slate-700 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-300';
  }
}

/**
 * Isolated subscriber to live SSE events so incoming brok frames only re-render
 * this panel instead of TacticalOverviewPage or the root AppShell.
 */
const LiveBrokStreamPanel: React.FC = () => {
  const liveEvents = useStreamEvents();
  const [frozenEvents, setFrozenEvents] = useState<readonly StreamEvent[] | null>(null);
  const [kindFilter, setKindFilter] = useState<BrokStreamFilter>('all');
  const paused = frozenEvents !== null;
  const shownEvents = frozenEvents ?? liveEvents;
  const filteredEvents = shownEvents.filter((ev) => matchesBrokStreamFilter(ev, kindFilter));

  const togglePause = () => {
    setFrozenEvents((prev) => (prev === null ? [...liveEvents] : null));
  };

  return (
    <section className="rounded-2xl border border-slate-200 bg-white p-5 dark:border-slate-800 dark:bg-slate-900/70">
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <Radio
            className={`h-4 w-4 ${paused ? 'text-amber-500' : 'text-emerald-500'}`}
            aria-hidden="true"
          />
          <h2 className="text-base font-semibold">{t('Live Brok Stream')}</h2>
          {paused && (
            <span className="rounded-full bg-amber-500/15 px-2 py-0.5 font-mono text-[10px] font-semibold uppercase text-amber-800 dark:text-amber-300">
              {t('Paused')}
            </span>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <div
            role="group"
            aria-label={t('Filter stream events')}
            className="inline-flex flex-wrap gap-0.5 rounded-lg border border-slate-300 bg-slate-50 p-0.5 dark:border-slate-700 dark:bg-slate-950"
          >
            {BROK_STREAM_FILTERS.map((filter) => {
              const pressed = kindFilter === filter;
              return (
                <button
                  key={filter}
                  type="button"
                  aria-pressed={pressed}
                  onClick={() => setKindFilter(filter)}
                  className={`rounded-md px-2 py-0.5 text-[11px] font-medium transition-colors ${
                    pressed
                      ? 'bg-sky-700 text-white'
                      : 'text-slate-700 hover:bg-slate-200 dark:text-slate-300 dark:hover:bg-slate-800'
                  }`}
                >
                  {t(BROK_STREAM_FILTER_LABELS[filter])}
                </button>
              );
            })}
          </div>
          <button
            type="button"
            aria-pressed={paused}
            onClick={togglePause}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 px-2.5 py-1 text-xs font-medium hover:bg-slate-100 dark:border-slate-700 dark:hover:bg-slate-800"
          >
            {paused ? (
              <>
                <Play className="h-3 w-3" aria-hidden="true" />
                {t('Resume')}
              </>
            ) : (
              <>
                <Pause className="h-3 w-3" aria-hidden="true" />
                {t('Pause')}
              </>
            )}
          </button>
        </div>
      </div>
      <div
        tabIndex={0}
        className="grid max-h-[240px] grid-cols-1 gap-2 overflow-y-auto pr-1 md:grid-cols-2 xl:grid-cols-3"
      >
        {shownEvents.length === 0 ? (
          <div className="col-span-full py-8 text-center text-xs text-slate-600 dark:text-slate-400">
            {t('Listening for Scheduler events…')}
          </div>
        ) : filteredEvents.length === 0 ? (
          <div className="col-span-full py-8 text-center text-xs text-slate-600 dark:text-slate-400">
            <p>{t('No matching stream events.')}</p>
            <button
              type="button"
              onClick={() => setKindFilter('all')}
              className="mt-1.5 font-semibold text-sky-700 hover:underline dark:text-sky-400"
            >
              {t('Show all')}
            </button>
          </div>
        ) : (
          filteredEvents.slice(0, 12).map((ev, i) => {
            const target = extractBrokTarget(ev);
            const meta = classifyBrokEvent(ev.type);
            return (
              <div
                key={`${ev.timestamp}-${ev.type}-${i}`}
                className="rounded-lg border border-slate-200 bg-slate-50 px-3 py-2 text-xs dark:border-slate-800 dark:bg-slate-950/60"
              >
                <div className="flex items-center justify-between gap-2">
                  <span
                    title={meta.rawType}
                    data-brok-category={meta.category}
                    className={`inline-flex max-w-full items-center truncate rounded-md border px-1.5 py-0.5 text-[10px] font-semibold ${brokCategoryBadgeClass(meta.category)}`}
                  >
                    {show(meta.label)}
                  </span>
                  <span className="shrink-0 font-mono text-[10px] text-slate-600 tabular-nums dark:text-slate-400">
                    <Timestamp value={ev.timestamp} />
                  </span>
                </div>
                <div className="mt-1 truncate font-mono text-[11px] text-slate-600 dark:text-slate-400">
                  {target.inspectTarget ? (
                    <InspectLink
                      target={target.inspectTarget}
                      className="text-sky-700 hover:underline dark:text-sky-400"
                    >
                      {target.label}
                    </InspectLink>
                  ) : (
                    target.label
                  )}
                </div>
              </div>
            );
          })
        )}
      </div>
    </section>
  );
};

/** The page shows the whole installation: its elements are those of a dashboard without any scope. */
const EVERYTHING = {};
const SYMPTOMS = { group_by: 'symptom', limit: 8 };
const PLACES = { detail: 'table', level: 'auto', limit: 12 };

type ProblemViewMode = 'symptom' | 'bi';

export const TacticalOverviewPage: React.FC = () => {
  const refetchInterval = useFallbackRefetchInterval(15_000);
  const [problemView, setProblemView] = useState<ProblemViewMode>('symptom');

  const { data: ov, isLoading, isError, error, refetch } = useQuery({
    queryKey: queryKeys.overview,
    queryFn: api.overview,
    refetchInterval,
  });

  // Live per-role daemon health dots degrade gracefully if topology is unavailable.
  const topoQuery = useQuery({
    queryKey: queryKeys.topology,
    queryFn: api.topology,
    refetchInterval,
    staleTime: 10_000,
    retry: false,
  });

  const hostUp = ov?.hosts_by_state.UP ?? 0;
  const hostDown = ov?.hosts_by_state.DOWN ?? 0;
  const hostUnreach = ov?.hosts_by_state.UNREACHABLE ?? 0;
  const hostPending = ov?.hosts_by_state.PENDING ?? 0;
  const svcOk = ov?.services_by_state.OK ?? 0;
  const svcWarn = ov?.services_by_state.WARNING ?? 0;
  const svcCrit = ov?.services_by_state.CRITICAL ?? 0;
  const svcUnknown = ov?.services_by_state.UNKNOWN ?? 0;
  const svcPending = ov?.services_by_state.PENDING ?? 0;

  const daemonRoles = summarizeDaemonRoles(topoQuery.data?.daemons);

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('Tactical Overview')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Real-time health, root-cause separation, and business impact across all realms.')}
          </p>
        </div>
        <WallModeButton />
      </div>

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError}
        error={error}
        hasData={Boolean(ov)}
        loadingLabel={t('Loading tactical cluster overview…')}
        title={t('Unable to load cluster tactical overview')}
        onRetry={() => void refetch()}
      >
        {ov && (
          <>
            <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-4">
              <SummaryCard
                title={t('Hosts')}
                accent={hostKpiAccent(ov)}
                primary={formatCount(hostUp)}
                total={formatCount(ov.total_hosts)}
                subtitle="UP"
                icon={<CheckCircle2 className="h-5 w-5 text-emerald-400" aria-hidden="true" />}
                pills={[
                  {
                    label: `${formatCount(hostDown)} DOWN`,
                    to: '/hosts?state=DOWN',
                    cls: hostDown
                      ? 'text-rose-800 dark:text-rose-400 bg-rose-500/10'
                      : 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                  {
                    label: `${formatCount(hostUnreach)} UNREACH`,
                    to: '/hosts?state=UNREACHABLE',
                    cls: hostUnreach
                      ? 'text-violet-700 dark:text-violet-400 bg-violet-500/10'
                      : 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                  ...(hostPending > 0
                    ? [
                        {
                          label: `${formatCount(hostPending)} PENDING`,
                          to: '/hosts?state=PENDING',
                          cls: 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                        },
                      ]
                    : []),
                ]}
              />
              <SummaryCard
                title={t('Services')}
                accent={serviceKpiAccent(ov)}
                primary={formatCount(svcOk)}
                total={formatCount(ov.total_services)}
                subtitle={`OK · ${ov.bp_rule_services} BP`}
                icon={<ShieldAlert className="h-5 w-5 text-sky-400" aria-hidden="true" />}
                pills={[
                  {
                    label: `${formatCount(svcWarn)} WARN`,
                    to: '/services?state=WARNING',
                    cls: svcWarn
                      ? 'text-amber-800 dark:text-amber-400 bg-amber-500/10'
                      : 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                  {
                    label: `${formatCount(svcCrit)} CRIT`,
                    to: '/services?state=CRITICAL',
                    cls: svcCrit
                      ? 'text-rose-800 dark:text-rose-400 bg-rose-500/10'
                      : 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                  ...(svcUnknown > 0
                    ? [
                        {
                          label: `${formatCount(svcUnknown)} UNKNOWN`,
                          to: '/services?state=UNKNOWN',
                          cls: 'text-violet-700 dark:text-violet-400 bg-violet-500/10',
                        },
                      ]
                    : []),
                  ...(svcPending > 0
                    ? [
                        {
                          label: `${formatCount(svcPending)} PENDING`,
                          to: '/services?state=PENDING',
                          cls: 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                        },
                      ]
                    : []),
                ]}
              />
              <SummaryCard
                title={t('Root-Cause Isolation')}
                accent={problemKpiAccent(ov)}
                primary={formatCount(ov.root_problems)}
                subtitle={t('{count} unhandled', { count: formatCount(ov.unhandled_problems) })}
                icon={<AlertTriangle className="h-5 w-5 text-rose-400" aria-hidden="true" />}
                pills={[
                  {
                    label: t('{count} impacts suppressed', { count: formatCount(ov.impacted_nodes) }),
                    to: '/problems',
                    cls: 'text-violet-700 dark:text-violet-400 bg-violet-500/10',
                  },
                ]}
              />
              <SummaryCard
                title={t('Cluster Daemons')}
                accent={daemonKpiAccent(ov)}
                primary={formatCount(
                  ov.daemons_total > 0
                    ? ov.daemons_healthy
                    : (topoQuery.data?.daemons.filter((d) => d.healthy).length ?? 0),
                )}
                total={formatCount(
                  ov.daemons_total > 0
                    ? ov.daemons_total
                    : (topoQuery.data?.daemons.length ?? 0),
                )}
                subtitle={t('healthy')}
                icon={<Cpu className="h-5 w-5 text-indigo-400" aria-hidden="true" />}
                pills={daemonRoles.map((r) => ({
                  label: r.label,
                  to: '/topology',
                  dotClass: daemonDotClass(r.health),
                  title:
                    r.totalCount > 0
                      ? t('{role}: {healthy}/{total} healthy', {
                          role: r.role,
                          healthy: r.healthyCount,
                          total: r.totalCount,
                        })
                      : t('{role}: view topology', { role: r.role }),
                  cls: daemonPillClass(r.health),
                }))}
              />
            </div>

            <div className="grid grid-cols-1 items-start gap-5 xl:grid-cols-3">
              <section className="min-w-0 rounded-2xl border border-slate-200 bg-white p-5 dark:border-slate-800 dark:bg-slate-900/70 xl:col-span-2">
                <div className="mb-3 flex flex-wrap items-center justify-between gap-2.5">
                  <div className="flex flex-wrap items-center gap-3">
                    <h2 className="text-base font-semibold">{t('Active Root Problems')}</h2>
                    <SegmentedControl
                      label={t('Active root problems view')}
                      value={problemView}
                      onChange={setProblemView}
                      segments={[
                        { value: 'symptom', label: t('By symptom') },
                        { value: 'bi', label: t('By BI') },
                      ]}
                    />
                  </div>
                  <Link
                    to={problemView === 'symptom' ? '/problems' : '/problems?group=none'}
                    className="text-xs font-medium text-sky-700 hover:underline dark:text-sky-400"
                  >
                    {problemView === 'symptom' ? t('Open triage view →') : t('One by one →')}
                  </Link>
                </div>

                {problemView === 'symptom' ? (
                  <ProblemsWidget config={SYMPTOMS} selection={EVERYTHING} range="6h" />
                ) : ov.top_impacts.length === 0 ? (
                  <div className="py-10 text-center text-sm text-emerald-800 dark:text-emerald-400">
                    {t('All systems healthy — zero active root problems.')}
                  </div>
                ) : (
                  <div tabIndex={0} className="overflow-x-auto">
                    <DataTable
                      items={ov.top_impacts}
                      rowKey={(p) => `${p.object_type}-${p.host_name}-${p.service_desc || ''}`}
                      cellPadding="py-2.5 pr-3"
                      className="min-w-[600px] text-sm"
                      columns={[
                        {
                          label: t('Target'),
                          card: 'title',
                          className: 'font-mono text-xs',
                          cell: (p) => (
                            <InspectLink
                              target={inspectObject(p.host_name, p.service_desc)}
                              className="font-semibold text-sky-700 hover:underline dark:text-sky-400"
                            >
                              {objectLabel(p.host_name, p.service_desc)}
                            </InspectLink>
                          ),
                        },
                        {
                          label: t('State'),
                          cell: (p) => <StateBadge state={p.state} />,
                        },
                        {
                          label: t('Effective BI'),
                          cell: (p) => (
                            <BusinessImpactBar
                              value={p.effective_business_impact}
                              base={p.business_impact}
                            />
                          ),
                        },
                        {
                          label: t('Impacts'),
                          className: 'font-mono text-xs tabular-nums text-violet-700 dark:text-violet-400',
                          cell: (p) => p.impacts?.length ?? 0,
                        },
                        {
                          label: t('Output'),
                          padding: 'py-2.5',
                          className: 'max-w-[260px] truncate text-xs text-slate-600 dark:text-slate-400',
                          cell: (p) => (
                            <span className="block truncate" title={p.output || undefined}>
                              {p.output || '—'}
                            </span>
                          ),
                        },
                      ]}
                    />
                  </div>
                )}
              </section>

              <section className="min-w-0 rounded-2xl border border-slate-200 bg-white p-5 dark:border-slate-800 dark:bg-slate-900/70">
                <div className="mb-3 flex items-center justify-between gap-3">
                  <h2 className="text-base font-semibold">{t('Where it is')}</h2>
                  <Link
                    to="/explore"
                    className="text-xs font-medium text-sky-700 hover:underline dark:text-sky-400"
                  >
                    {t('Open the explorer →')}
                  </Link>
                </div>
                <StatusWidget config={PLACES} selection={EVERYTHING} range="6h" />
              </section>
            </div>

            <LiveBrokStreamPanel />
          </>
        )}
      </QueryStateGuard>
    </div>
  );
};

interface SummaryPill {
  readonly label: string;
  readonly cls: string;
  readonly to?: string;
  readonly dotClass?: string;
  readonly title?: string;
}

const SummaryCard: React.FC<{
  title: string;
  accent: KpiAccent;
  primary: string;
  total?: string;
  subtitle: string;
  icon: React.ReactNode;
  pills: readonly SummaryPill[];
}> = ({ title, accent, primary, total, subtitle, icon, pills }) => (
  <div
    data-accent={accent}
    className={`rounded-2xl border border-slate-200 bg-white p-5 dark:border-slate-800 dark:bg-slate-900/70 ${accentBorderClass(accent)}`}
  >
    <div className="flex items-center justify-between">
      <span className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
        {title}
      </span>
      {icon}
    </div>
    <div className="mt-3 flex flex-wrap items-baseline gap-x-2">
      <span className="whitespace-nowrap text-3xl font-bold tabular-nums tracking-tight">
        {primary}
        {total !== undefined && (
          <span className="text-lg font-semibold text-slate-600 dark:text-slate-400"> / {total}</span>
        )}
      </span>
      <span className="text-xs text-slate-600 dark:text-slate-400">{subtitle}</span>
    </div>
    <div className="mt-3 flex flex-wrap gap-1.5">
      {pills.map((p) => {
        const className = `inline-flex items-center gap-1 rounded-md px-2 py-0.5 font-mono text-[10px] font-medium ${p.cls}`;
        const inner = (
          <>
            {p.dotClass && (
              <span
                aria-hidden="true"
                className={`h-1.5 w-1.5 shrink-0 rounded-full ${p.dotClass}`}
              />
            )}
            {p.label}
          </>
        );
        return p.to !== undefined ? (
          <Link key={p.label} to={p.to} title={p.title} className={`${className} hover:underline`}>
            {inner}
          </Link>
        ) : (
          <span key={p.label} title={p.title} className={className}>
            {inner}
          </span>
        );
      })}
    </div>
  </div>
);
