// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo } from 'react';
import { Download } from 'lucide-react';
import type {
  SLAComplianceResponse,
  SLAComplianceStatus,
  SLATrendResponse,
} from '../../api/enterprise';
import { assertNever } from '../../utils/assertNever';
import { buildSLAComplianceCsv, downloadCsvFile } from '../../utils/bulkActions';
import { aggregateDailySlaTrend, computeSlaTrendChart } from '../../utils/chartGeometry';
import { QueryStateGuard } from '../QueryStateGuard';
import { Trans } from '../../i18n/Trans';
import { msg, show, t } from '../../i18n/i18n';

function slaStatusBadgeClass(status: SLAComplianceStatus): string {
  switch (status) {
    case 'breached':
      return 'bg-rose-500/15 text-rose-800 dark:text-rose-400 border-rose-500/30';
    case 'warning':
      return 'bg-amber-500/15 text-amber-800 dark:text-amber-400 border-amber-500/30';
    case 'met':
      return 'bg-emerald-500/15 text-emerald-800 dark:text-emerald-400 border-emerald-500/30';
    default:
      return assertNever(status, 'SLAComplianceStatus');
  }
}

export interface SlaTrendTarget {
  readonly host: string;
  readonly service?: string;
}

interface Props {
  slaWindow: string;
  simulateDefaultTarget: boolean;
  onToggleSimulateDefaultTarget: (checked: boolean) => void;
  slaTargetPct: number;
  onChangeSlaTargetPct: (pct: number) => void;
  includeSoft: boolean;
  onToggleIncludeSoft: (checked: boolean) => void;
  selectedTrendTarget: SlaTrendTarget | null;
  onSelectTrendTarget: (target: SlaTrendTarget | null) => void;
  compliance: {
    data?: SLAComplianceResponse;
    isLoading: boolean;
    isError: boolean;
    error: unknown;
    refetch: () => Promise<unknown>;
  };
  trend: {
    data?: SLATrendResponse;
    isLoading: boolean;
    isError: boolean;
    error: unknown;
    refetch: () => Promise<unknown>;
  };
}

export const SlaComplianceTab: React.FC<Props> = ({
  slaWindow,
  simulateDefaultTarget,
  onToggleSimulateDefaultTarget,
  slaTargetPct,
  onChangeSlaTargetPct,
  includeSoft,
  onToggleIncludeSoft,
  selectedTrendTarget,
  onSelectTrendTarget,
  compliance,
  trend,
}) => {
  const dailyTrendSeries = useMemo(
    () => aggregateDailySlaTrend(trend.data?.points ?? []),
    [trend.data?.points],
  );
  const trendChart = useMemo(() => computeSlaTrendChart(dailyTrendSeries), [dailyTrendSeries]);

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 text-xs">
        <div className="flex flex-wrap items-center gap-3">
          <label className="inline-flex items-center gap-1.5 font-medium text-slate-600 dark:text-slate-300">
            <input
              type="checkbox"
              checked={simulateDefaultTarget}
              onChange={(e) => onToggleSimulateDefaultTarget(e.target.checked)}
            />
            {t('Simulate default target for unconfigured objects')}
          </label>
          {simulateDefaultTarget && (
            <label className="inline-flex items-center gap-2 font-medium text-slate-600 dark:text-slate-300">
              {t('Target (%)')}
              <input
                type="number"
                step="0.1"
                min="1"
                max="100"
                value={slaTargetPct}
                onChange={(e) => {
                  const v = Number(e.target.value);
                  if (Number.isFinite(v) && v > 0 && v <= 100) onChangeSlaTargetPct(v);
                }}
                className="w-20 rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-1 font-mono"
              />
            </label>
          )}
          <label className="inline-flex items-center gap-1.5 text-slate-600 dark:text-slate-400">
            <input
              type="checkbox"
              checked={includeSoft}
              onChange={(e) => onToggleIncludeSoft(e.target.checked)}
            />
            {t('Include SOFT states')}
          </label>
        </div>
        <button
          type="button"
          disabled={!compliance.data || compliance.data.items.length === 0}
          onClick={() => {
            if (!compliance.data) return;
            downloadCsvFile(
              `fushinban-sla-compliance-${slaWindow || 'default'}.csv`,
              buildSLAComplianceCsv(compliance.data.items),
            );
          }}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
        >
          <Download className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Export SLA CSV')}
        </button>
      </div>

      <QueryStateGuard
        isLoading={compliance.isLoading}
        isError={compliance.isError}
        error={compliance.error}
        hasData={Boolean(compliance.data)}
        loadingLabel={t('Evaluating SLA compliance…')}
        title={t('Unable to load SLA compliance')}
        onRetry={() => void compliance.refetch()}
      >
        {compliance.data && (
          <div className="space-y-4">
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-4">
              <div className="rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4">
                <div className="text-[11px] uppercase text-slate-600 dark:text-slate-400">{t('Tracked')}</div>
                <div className="mt-1 text-2xl font-bold font-mono">
                  {compliance.data.summary.total}
                </div>
              </div>
              <div className="rounded-xl border border-emerald-500/30 bg-emerald-500/10 p-4">
                <div className="text-[11px] uppercase text-emerald-800 dark:text-emerald-400">
                  {t('Met')}
                </div>
                <div className="mt-1 text-2xl font-bold font-mono text-emerald-800 dark:text-emerald-400">
                  {compliance.data.summary.met}
                </div>
              </div>
              <div className="rounded-xl border border-amber-500/30 bg-amber-500/10 p-4">
                <div className="text-[11px] uppercase text-amber-800 dark:text-amber-400">
                  {t('At Risk')}
                </div>
                <div className="mt-1 text-2xl font-bold font-mono text-amber-800 dark:text-amber-400">
                  {compliance.data.summary.warning}
                </div>
              </div>
              <div className="rounded-xl border border-rose-500/30 bg-rose-500/10 p-4">
                <div className="text-[11px] uppercase text-rose-800 dark:text-rose-400">
                  {t('Breached')}
                </div>
                <div className="mt-1 text-2xl font-bold font-mono text-rose-800 dark:text-rose-400">
                  {compliance.data.summary.breached}
                </div>
              </div>
            </div>

            <QueryStateGuard
              compact
              isLoading={trend.isLoading}
              isError={trend.isError}
              error={trend.error}
              hasData={trend.data !== undefined}
              loadingLabel={t('Loading daily SLA trend…')}
              title={t('Unable to load daily SLA trend')}
              onRetry={() => void trend.refetch()}
            >
              {trendChart.bars.length > 0 && (
                <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-2">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="text-xs font-semibold">
                      {t('Daily SLA Trend & Error Budget Burn-down')} —{' '}
                      {selectedTrendTarget
                        ? `${selectedTrendTarget.host}${selectedTrendTarget.service ? ` / ${selectedTrendTarget.service}` : ''}`
                        : t('All tracked objects')}
                    </div>
                    {selectedTrendTarget && (
                      <button
                        type="button"
                        onClick={() => onSelectTrendTarget(null)}
                        className="text-[11px] text-sky-700 dark:text-sky-400 hover:underline"
                      >
                        {t('Show all')}
                      </button>
                    )}
                  </div>
                  <svg
                    viewBox={`0 0 ${trendChart.viewBoxWidth} ${trendChart.viewBoxHeight}`}
                    role="img"
                    aria-label={t('Daily SLA availability trend')}
                    className="h-28 w-full"
                    data-testid="sla-trend-svg"
                  >
                    {trendChart.bars.map((bar) => (
                      <rect
                        key={bar.day}
                        x={bar.x}
                        y={bar.y}
                        width={bar.width}
                        height={bar.height}
                        rx={2}
                        fill={bar.fill}
                      >
                        <title>{show(bar.title)}</title>
                      </rect>
                    ))}
                  </svg>
                </div>
              )}
            </QueryStateGuard>

            {compliance.data.alerts.length > 0 && (
              <div className="rounded-xl border border-rose-500/35 bg-rose-500/10 p-4 text-xs space-y-1.5">
                <div className="font-semibold text-rose-800 dark:text-rose-400">
                  {t('Active SLA Alerts ({count})', { count: compliance.data.alerts.length })}
                </div>
                {compliance.data.alerts.slice(0, 6).map((a) => (
                  <div
                    key={`${a.object_type}:${a.host_name}:${a.service_desc ?? ''}`}
                    className="font-mono"
                  >
                    [{a.severity.toUpperCase()}] {a.host_name}
                    {a.service_desc ? ` / ${a.service_desc}` : ''}: {a.actual_pct.toFixed(2)}% vs{' '}
                    {a.target_pct.toFixed(2)}% ({a.message})
                  </div>
                ))}
              </div>
            )}

            <div tabIndex={0} className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
              <table className="card-table w-full text-left text-xs">
                <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase text-slate-600 dark:text-slate-400">
                  <tr>
                    <th className="px-3 py-2.5">{t('Object')}</th>
                    <th className="px-3 py-2.5">{t('Window / Period')}</th>
                    <th className="px-3 py-2.5">{t('Status')}</th>
                    <th className="px-3 py-2.5">{t('Actual')}</th>
                    <th className="px-3 py-2.5">{t('Target')}</th>
                    <th className="px-3 py-2.5">{t('Margin')}</th>
                    <th className="px-3 py-2.5">{t('Error Budget Left (s)')}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-slate-800/70">
                  {compliance.data.items.length === 0 ? (
                    <tr>
                      <td colSpan={7} className="py-10 text-center text-slate-600 dark:text-slate-400">
                        <Trans
                          message={msg('No host or service declares {directive}. Enable the simulation above or add it to the configuration.')}
                          values={{
                            directive: <code className="font-mono">fushinban_sla_target</code>,
                          }}
                        />
                      </td>
                    </tr>
                  ) : (
                    compliance.data.items.map((item) => {
                      const badgeClass = slaStatusBadgeClass(item.status);
                      return (
                        <tr
                          key={`${item.object_type}:${item.host_name}:${item.service_desc ?? ''}`}
                          onClick={() =>
                            onSelectTrendTarget({
                              host: item.host_name,
                              service: item.service_desc,
                            })
                          }
                          className="cursor-pointer hover:bg-slate-50 dark:hover:bg-slate-800/40"
                        >
                          <td data-card="title" className="px-3 py-2.5 font-mono">
                            <span className="font-semibold">{item.host_name}</span>
                            {item.service_desc ? (
                              <span className="text-slate-600 dark:text-slate-400"> / {item.service_desc}</span>
                            ) : null}
                          </td>
                          <td data-label={t('Window / Period')} className="px-3 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-400">
                            {item.window || '30d'}
                            {item.period ? (
                              <span className="ml-1.5 rounded bg-sky-500/10 px-1.5 py-0.5 text-[10px] text-sky-700 dark:text-sky-400">
                                {item.period}
                              </span>
                            ) : null}
                          </td>
                          <td data-label={t('Status')} className="px-3 py-2.5">
                            <span
                              className={`inline-flex rounded border px-1.5 py-0.5 font-mono text-[10px] uppercase ${badgeClass}`}
                            >
                              {item.status}
                            </span>
                          </td>
                          <td data-label={t('Actual')} className="px-3 py-2.5 font-mono tabular-nums">
                            {item.actual_pct.toFixed(2)}%
                          </td>
                          <td data-label={t('Target')} className="px-3 py-2.5 font-mono tabular-nums">
                            {item.target_pct.toFixed(2)}%{item.configured ? ' ★' : ''}
                          </td>
                          <td data-label={t('Margin')}
                            className={`px-3 py-2.5 font-mono tabular-nums ${item.margin_pct < 0 ? 'text-rose-800 dark:text-rose-400' : 'text-emerald-800 dark:text-emerald-400'}`}
                          >
                            {item.margin_pct >= 0 ? '+' : ''}
                            {item.margin_pct.toFixed(2)}%
                          </td>
                          <td data-label={t('Error Budget Left (s)')} className="px-3 py-2.5 font-mono tabular-nums">
                            {item.downtime_budget_remaining_seconds.toFixed(0)}s
                          </td>
                        </tr>
                      );
                    })
                  )}
                </tbody>
              </table>
            </div>
          </div>
        )}
      </QueryStateGuard>
    </div>
  );
};
