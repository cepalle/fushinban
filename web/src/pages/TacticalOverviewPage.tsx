// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { AlertTriangle, CheckCircle2, Cpu, Radio, ShieldAlert } from 'lucide-react';
import { api } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval, useStreamEvents } from '../api/sse';
import { BusinessImpactBar, StateBadge } from '../components/StateBadge';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { WallModeButton } from '../components/WallModeButton';
import { Timestamp } from '../components/Timestamp';
import { objectLabel } from '../utils/objectLink';
import { formatCount } from '../utils/numberFormat';
import { DataTable } from '../components/DataTable';
import { InspectLink } from '../components/inspector/InspectLink';
import { inspectObject } from '../components/inspector/inspectTarget';
import { ProblemsWidget } from '../components/portal/widgets/ProblemsWidget';
import { StatusWidget } from '../components/portal/widgets/StatusWidget';
import { t } from '../i18n/i18n';

function readStringField(data: unknown, key: string): string | undefined {
  if (typeof data !== 'object' || data === null) return undefined;
  const value: unknown = Reflect.get(data, key);
  return typeof value === 'string' && value.length > 0 ? value : undefined;
}

/**
 * Isolated subscriber to live SSE events so incoming brok frames only re-render
 * this panel instead of TacticalOverviewPage or the root AppShell.
 */
const LiveBrokStreamPanel: React.FC = () => {
  const events = useStreamEvents();

  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
      <div className="mb-3 flex items-center gap-2">
        <Radio className="h-4 w-4 text-emerald-400" aria-hidden="true" />
        <h2 className="text-base font-semibold">{t('Live Brok Stream')}</h2>
      </div>
      <div tabIndex={0} className="space-y-2 max-h-[340px] overflow-y-auto pr-1">
        {events.length === 0 ? (
          <div className="py-10 text-center text-xs text-slate-600 dark:text-slate-400">
            {t('Listening for Scheduler events…')}
          </div>
        ) : (
          events.slice(0, 14).map((ev, i) => {
            const target =
              readStringField(ev.data, 'name') ??
              readStringField(ev.data, 'host_name') ??
              ev.source;
            const description = readStringField(ev.data, 'description');
            return (
              <div
                key={`${ev.timestamp}-${i}`}
                className="rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 px-3 py-2 text-xs"
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="font-mono font-semibold text-sky-700 dark:text-sky-400">
                    {ev.type}
                  </span>
                  <span className="font-mono text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
                    <Timestamp value={ev.timestamp} />
                  </span>
                </div>
                <div className="mt-0.5 truncate font-mono text-[11px] text-slate-600 dark:text-slate-400">
                  {target}
                  {description ? ` / ${description}` : ''}
                </div>
              </div>
            );
          })
        )}
      </div>
    </div>
  );
};

/** The page shows the whole installation: its elements are those of a dashboard without any scope. */
const EVERYTHING = {};
const SYMPTOMS = { group_by: 'symptom', limit: 8 };
const PLACES = { detail: 'table', level: 'auto', limit: 12 };

export const TacticalOverviewPage: React.FC = () => {
  const refetchInterval = useFallbackRefetchInterval(15_000);
  const { data: ov, isLoading, isError, error, refetch } = useQuery({
    queryKey: queryKeys.overview,
    queryFn: api.overview,
    refetchInterval,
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

  return (
    <div className="space-y-6">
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
                primary={formatCount(ov.daemons_healthy)}
                total={formatCount(ov.daemons_total)}
                subtitle={t('healthy')}
                icon={<Cpu className="h-5 w-5 text-indigo-400" aria-hidden="true" />}
                pills={['Arbiter', 'Sched', 'Poll', 'React', 'Broker', 'Recv'].map((role) => ({
                  label: role,
                  cls: 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                }))}
              />
            </div>

            <div className="grid grid-cols-1 items-start gap-6 xl:grid-cols-3">
              <section className="min-w-0 rounded-2xl border border-slate-200 bg-white p-5 dark:border-slate-800 dark:bg-slate-900/70 xl:col-span-2">
                <div className="mb-3 flex items-center justify-between gap-3">
                  <h2 className="text-base font-semibold">{t('What is wrong, by symptom')}</h2>
                  <Link to="/problems" className="text-xs font-medium text-sky-700 dark:text-sky-400 hover:underline">
                    {t('Open triage view →')}
                  </Link>
                </div>
                <ProblemsWidget config={SYMPTOMS} selection={EVERYTHING} range="6h" />
              </section>
              <section className="min-w-0 rounded-2xl border border-slate-200 bg-white p-5 dark:border-slate-800 dark:bg-slate-900/70">
                <div className="mb-3 flex items-center justify-between gap-3">
                  <h2 className="text-base font-semibold">{t('Where it is')}</h2>
                  <Link to="/explore" className="text-xs font-medium text-sky-700 dark:text-sky-400 hover:underline">
                    {t('Open the explorer →')}
                  </Link>
                </div>
                <StatusWidget config={PLACES} selection={EVERYTHING} range="6h" />
              </section>
            </div>

            <div className="grid grid-cols-1 gap-6 xl:grid-cols-3">
              <div className="xl:col-span-2 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
                <div className="mb-4 flex items-center justify-between">
                  <h2 className="text-base font-semibold">{t('Top Root Problems by Business Impact')}</h2>
                  <Link to="/problems?group=none" className="text-xs font-medium text-sky-700 dark:text-sky-400 hover:underline">
                    {t('One by one →')}
                  </Link>
                </div>

                {ov.top_impacts.length === 0 ? (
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
                            <InspectLink target={inspectObject(p.host_name, p.service_desc)} className="font-semibold text-sky-700 dark:text-sky-400 hover:underline">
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
                          cell: (p) => p.output,
                        },
                      ]}
                    />
                  </div>
                )}
              </div>

              <LiveBrokStreamPanel />
            </div>
          </>
        )}
      </QueryStateGuard>
    </div>
  );
};

const SummaryCard: React.FC<{
  title: string;
  primary: string;
  total?: string;
  subtitle: string;
  icon: React.ReactNode;
  pills: ReadonlyArray<{ label: string; cls: string; to?: string }>;
}> = ({ title, primary, total, subtitle, icon, pills }) => (
  <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
    <div className="flex items-center justify-between">
      <span className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
        {title}
      </span>
      {icon}
    </div>
    <div className="mt-3 flex flex-wrap items-baseline gap-x-2">
      <span className="whitespace-nowrap text-3xl font-bold tabular-nums tracking-tight">
        {primary}
        {total !== undefined && <span className="text-lg font-semibold text-slate-600 dark:text-slate-400"> / {total}</span>}
      </span>
      <span className="text-xs text-slate-600 dark:text-slate-400">{subtitle}</span>
    </div>
    <div className="mt-3 flex flex-wrap gap-1.5">
      {pills.map((p) => {
        const className = `rounded-md px-2 py-0.5 font-mono text-[10px] font-medium ${p.cls}`;
        return p.to !== undefined ? (
          <Link key={p.label} to={p.to} className={`${className} hover:underline`}>
            {p.label}
          </Link>
        ) : (
          <span key={p.label} className={className}>
            {p.label}
          </span>
        );
      })}
    </div>
  </div>
);
