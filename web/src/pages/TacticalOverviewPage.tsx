// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { AlertTriangle, CheckCircle2, Cpu, Maximize2, Minimize2, Radio, ShieldAlert } from 'lucide-react';
import { api } from '../api/client';
import { useFallbackRefetchInterval, useStreamEvents } from '../api/sse';
import { useWallMode } from '../hooks/useWallMode';
import { BusinessImpactBar, StateBadge } from '../components/StateBadge';
import { QueryStateGuard } from '../components/QueryStateGuard';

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
        <h2 className="text-base font-semibold">Live Brok Stream</h2>
      </div>
      <div className="space-y-2 max-h-[340px] overflow-y-auto pr-1">
        {events.length === 0 ? (
          <div className="py-10 text-center text-xs text-slate-500">
            Listening for Scheduler events…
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
                  <span className="font-mono font-semibold text-sky-600 dark:text-sky-400">
                    {ev.type}
                  </span>
                  <span className="font-mono text-[10px] text-slate-500 tabular-nums">
                    {new Date(ev.timestamp).toLocaleTimeString()}
                  </span>
                </div>
                <div className="mt-0.5 truncate font-mono text-[11px] text-slate-500 dark:text-slate-400">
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
  const { wallMode, toggleWallMode } = useWallMode();
  const refetchInterval = useFallbackRefetchInterval(15_000);
  const { data: ov, isLoading, isError, error, refetch } = useQuery({
    queryKey: ['overview'],
    queryFn: api.overview,
    refetchInterval,
  });

  const hostUp = ov?.hosts_by_state.UP ?? 0;
  const hostDown = ov?.hosts_by_state.DOWN ?? 0;
  const hostUnreach = ov?.hosts_by_state.UNREACHABLE ?? 0;
  const svcOk = ov?.services_by_state.OK ?? 0;
  const svcWarn = ov?.services_by_state.WARNING ?? 0;
  const svcCrit = ov?.services_by_state.CRITICAL ?? 0;

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">Tactical Overview</h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">
            Real-time health, root-cause separation, and business impact across all realms.
          </p>
        </div>
        <button
          type="button"
          aria-pressed={wallMode}
          onClick={toggleWallMode}
          className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors ${
            wallMode
              ? 'border-sky-500 bg-sky-500/15 text-sky-700 dark:text-sky-300'
              : 'border-slate-300 dark:border-slate-700 hover:bg-slate-100 dark:hover:bg-slate-800'
          }`}
        >
          {wallMode ? (
            <Minimize2 className="h-3.5 w-3.5" aria-hidden="true" />
          ) : (
            <Maximize2 className="h-3.5 w-3.5" aria-hidden="true" />
          )}
          {wallMode ? 'Exit Wall Mode' : 'Wall Mode'}
        </button>
      </div>

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError}
        error={error}
        hasData={Boolean(ov)}
        loadingLabel="Loading tactical cluster overview…"
        title="Unable to load cluster tactical overview"
        onRetry={() => void refetch()}
      >
        {ov && (
          <>
            <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-4">
              <SummaryCard
                title="Hosts"
                primary={`${hostUp} / ${ov.total_hosts}`}
                subtitle="UP"
                icon={<CheckCircle2 className="h-5 w-5 text-emerald-400" aria-hidden="true" />}
                pills={[
                  {
                    label: `${hostDown} DOWN`,
                    cls: hostDown
                      ? 'text-rose-500 dark:text-rose-400 bg-rose-500/10'
                      : 'text-slate-500 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                  {
                    label: `${hostUnreach} UNREACH`,
                    cls: hostUnreach
                      ? 'text-violet-500 dark:text-violet-400 bg-violet-500/10'
                      : 'text-slate-500 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                ]}
              />
              <SummaryCard
                title="Services"
                primary={`${svcOk} / ${ov.total_services}`}
                subtitle={`OK · ${ov.bp_rule_services} BP`}
                icon={<ShieldAlert className="h-5 w-5 text-sky-400" aria-hidden="true" />}
                pills={[
                  {
                    label: `${svcWarn} WARN`,
                    cls: svcWarn
                      ? 'text-amber-500 dark:text-amber-400 bg-amber-500/10'
                      : 'text-slate-500 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                  {
                    label: `${svcCrit} CRIT`,
                    cls: svcCrit
                      ? 'text-rose-500 dark:text-rose-400 bg-rose-500/10'
                      : 'text-slate-500 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                ]}
              />
              <SummaryCard
                title="Root-Cause Isolation"
                primary={`${ov.root_problems}`}
                subtitle={`${ov.unhandled_problems} unhandled`}
                icon={<AlertTriangle className="h-5 w-5 text-rose-400" aria-hidden="true" />}
                pills={[
                  {
                    label: `${ov.impacted_nodes} impacts suppressed`,
                    cls: 'text-violet-600 dark:text-violet-400 bg-violet-500/10',
                  },
                ]}
              />
              <SummaryCard
                title="Cluster Daemons"
                primary={`${ov.daemons_healthy} / ${ov.daemons_total}`}
                subtitle="healthy"
                icon={<Cpu className="h-5 w-5 text-indigo-400" aria-hidden="true" />}
                pills={[
                  {
                    label: 'Arbiter · Sched · Poll · React · Broker · Recv',
                    cls: 'text-slate-500 dark:text-slate-400 bg-slate-200/70 dark:bg-slate-800/40',
                  },
                ]}
              />
            </div>

            <div className="grid gap-6 xl:grid-cols-3">
              <div className="xl:col-span-2 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
                <div className="mb-4 flex items-center justify-between">
                  <h2 className="text-base font-semibold">Top Root Problems by Business Impact</h2>
                  <Link to="/problems" className="text-xs font-medium text-sky-500 dark:text-sky-400 hover:underline">
                    Open triage view →
                  </Link>
                </div>

                {ov.top_impacts.length === 0 ? (
                  <div className="py-10 text-center text-sm text-emerald-500 dark:text-emerald-400">
                    All systems healthy — zero active root problems.
                  </div>
                ) : (
                  <div className="overflow-x-auto">
                    <table className="w-full text-left text-sm">
                      <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                        <tr>
                          <th className="py-2 pr-3">Target</th>
                          <th className="py-2 pr-3">State</th>
                          <th className="py-2 pr-3">Effective BI</th>
                          <th className="py-2 pr-3">Impacts</th>
                          <th className="py-2">Output</th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
                        {ov.top_impacts.map((p) => {
                          const link =
                            p.object_type === 'host'
                              ? `/hosts/${encodeURIComponent(p.host_name)}`
                              : `/services/${encodeURIComponent(p.host_name)}/${encodeURIComponent(p.service_desc || '')}`;
                          return (
                            <tr
                              key={`${p.object_type}-${p.host_name}-${p.service_desc || ''}`}
                              className="hover:bg-slate-50 dark:hover:bg-slate-800/40"
                            >
                              <td className="py-2.5 pr-3 font-mono text-xs">
                                <Link to={link} className="font-semibold text-sky-600 dark:text-sky-400 hover:underline">
                                  {p.host_name}
                                  {p.service_desc ? ` / ${p.service_desc}` : ''}
                                </Link>
                              </td>
                              <td className="py-2.5 pr-3">
                                <StateBadge state={p.state} />
                              </td>
                              <td className="py-2.5 pr-3">
                                <BusinessImpactBar
                                  value={p.effective_business_impact}
                                  base={p.business_impact}
                                />
                              </td>
                              <td className="py-2.5 pr-3 font-mono text-xs tabular-nums text-violet-500 dark:text-violet-400">
                                {p.impacts?.length ?? 0}
                              </td>
                              <td className="py-2.5 max-w-[260px] truncate text-xs text-slate-500 dark:text-slate-400">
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
  pills: Array<{ label: string; cls: string }>;
}> = ({ title, primary, subtitle, icon, pills }) => (
  <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
    <div className="flex items-center justify-between">
      <span className="text-xs font-semibold uppercase tracking-wider text-slate-500 dark:text-slate-400">
        {title}
      </span>
      {icon}
    </div>
    <div className="mt-3 flex items-baseline gap-2">
      <span className="text-3xl font-bold font-mono tabular-nums tracking-tight">{primary}</span>
      <span className="text-xs text-slate-500 dark:text-slate-400">{subtitle}</span>
    </div>
    <div className="mt-3 flex flex-wrap gap-1.5">
      {pills.map((p) => (
        <span key={p.label} className={`rounded-md px-2 py-0.5 font-mono text-[10px] font-medium ${p.cls}`}>
          {p.label}
        </span>
      ))}
    </div>
  </div>
);
