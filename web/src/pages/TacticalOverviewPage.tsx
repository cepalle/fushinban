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
import { objectPath } from '../utils/objectLink';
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
                primary={`${hostUp} / ${ov.total_hosts}`}
                subtitle="UP"
                icon={<CheckCircle2 className="h-5 w-5 text-emerald-400" aria-hidden="true" />}
                pills={[
                  {
                    label: `${hostDown} DOWN`,
                    to: '/hosts?state=DOWN',
                    cls: hostDown
                      ? 'text-rose-800 dark:text-rose-400 bg-rose-500/10'
                      : 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                  {
                    label: `${hostUnreach} UNREACH`,
                    to: '/hosts?state=UNREACHABLE',
                    cls: hostUnreach
                      ? 'text-violet-700 dark:text-violet-400 bg-violet-500/10'
                      : 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                  ...(hostPending > 0
                    ? [
                        {
                          label: `${hostPending} PENDING`,
                          to: '/hosts?state=PENDING',
                          cls: 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                        },
                      ]
                    : []),
                ]}
              />
              <SummaryCard
                title={t('Services')}
                primary={`${svcOk} / ${ov.total_services}`}
                subtitle={`OK · ${ov.bp_rule_services} BP`}
                icon={<ShieldAlert className="h-5 w-5 text-sky-400" aria-hidden="true" />}
                pills={[
                  {
                    label: `${svcWarn} WARN`,
                    to: '/services?state=WARNING',
                    cls: svcWarn
                      ? 'text-amber-800 dark:text-amber-400 bg-amber-500/10'
                      : 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                  {
                    label: `${svcCrit} CRIT`,
                    to: '/services?state=CRITICAL',
                    cls: svcCrit
                      ? 'text-rose-800 dark:text-rose-400 bg-rose-500/10'
                      : 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                  ...(svcUnknown > 0
                    ? [
                        {
                          label: `${svcUnknown} UNKNOWN`,
                          to: '/services?state=UNKNOWN',
                          cls: 'text-violet-700 dark:text-violet-400 bg-violet-500/10',
                        },
                      ]
                    : []),
                  ...(svcPending > 0
                    ? [
                        {
                          label: `${svcPending} PENDING`,
                          to: '/services?state=PENDING',
                          cls: 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                        },
                      ]
                    : []),
                ]}
              />
              <SummaryCard
                title={t('Root-Cause Isolation')}
                primary={`${ov.root_problems}`}
                subtitle={t('{count} unhandled', { count: ov.unhandled_problems })}
                icon={<AlertTriangle className="h-5 w-5 text-rose-400" aria-hidden="true" />}
                pills={[
                  {
                    label: t('{count} impacts suppressed', { count: ov.impacted_nodes }),
                    to: '/problems',
                    cls: 'text-violet-700 dark:text-violet-400 bg-violet-500/10',
                  },
                ]}
              />
              <SummaryCard
                title={t('Cluster Daemons')}
                primary={`${ov.daemons_healthy} / ${ov.daemons_total}`}
                subtitle={t('healthy')}
                icon={<Cpu className="h-5 w-5 text-indigo-400" aria-hidden="true" />}
                pills={['Arbiter', 'Sched', 'Poll', 'React', 'Broker', 'Recv'].map((role) => ({
                  label: role,
                  cls: 'text-slate-600 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                }))}
              />
            </div>

            <div className="grid grid-cols-1 gap-6 xl:grid-cols-3">
              <div className="xl:col-span-2 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
                <div className="mb-4 flex items-center justify-between">
                  <h2 className="text-base font-semibold">{t('Top Root Problems by Business Impact')}</h2>
                  <Link to="/problems" className="text-xs font-medium text-sky-700 dark:text-sky-400 hover:underline">
                    {t('Open triage view →')}
                  </Link>
                </div>

                {ov.top_impacts.length === 0 ? (
                  <div className="py-10 text-center text-sm text-emerald-800 dark:text-emerald-400">
                    {t('All systems healthy — zero active root problems.')}
                  </div>
                ) : (
                  <div tabIndex={0} className="overflow-x-auto">
                    <table className="card-table w-full min-w-[600px] text-left text-sm">
                      <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
                        <tr>
                          <th className="py-2 pr-3">{t('Target')}</th>
                          <th className="py-2 pr-3">{t('State')}</th>
                          <th className="py-2 pr-3">{t('Effective BI')}</th>
                          <th className="py-2 pr-3">{t('Impacts')}</th>
                          <th className="py-2">{t('Output')}</th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
                        {ov.top_impacts.map((p) => {
                          return (
                            <tr
                              key={`${p.object_type}-${p.host_name}-${p.service_desc || ''}`}
                              className="hover:bg-slate-50 dark:hover:bg-slate-800/40"
                            >
                              <td data-card="title" className="py-2.5 pr-3 font-mono text-xs">
                                <Link to={objectPath(p.host_name, p.service_desc)} className="font-semibold text-sky-700 dark:text-sky-400 hover:underline">
                                  {p.host_name}
                                  {p.service_desc ? ` / ${p.service_desc}` : ''}
                                </Link>
                              </td>
                              <td data-label={t('State')} className="py-2.5 pr-3">
                                <StateBadge state={p.state} />
                              </td>
                              <td data-label={t('Effective BI')} className="py-2.5 pr-3">
                                <BusinessImpactBar
                                  value={p.effective_business_impact}
                                  base={p.business_impact}
                                />
                              </td>
                              <td data-label={t('Impacts')} className="py-2.5 pr-3 font-mono text-xs tabular-nums text-violet-700 dark:text-violet-400">
                                {p.impacts?.length ?? 0}
                              </td>
                              <td data-label={t('Output')} className="py-2.5 max-w-[260px] truncate text-xs text-slate-600 dark:text-slate-400">
                                {p.output}
                              </td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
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
  subtitle: string;
  icon: React.ReactNode;
  pills: ReadonlyArray<{ label: string; cls: string; to?: string }>;
}> = ({ title, primary, subtitle, icon, pills }) => (
  <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
    <div className="flex items-center justify-between">
      <span className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
        {title}
      </span>
      {icon}
    </div>
    <div className="mt-3 flex items-baseline gap-2">
      <span className="text-3xl font-bold font-mono tabular-nums tracking-tight">{primary}</span>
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
