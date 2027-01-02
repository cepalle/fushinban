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
import { DataTable } from '../DataTable';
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

function slaStatusLabel(status: SLAComplianceStatus): string {
  switch (status) {
    case 'breached':
      return t('Breached');
    case 'warning':
      return t('At Risk');
    case 'met':
      return t('Met');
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
              <DataTable
                items={compliance.data.items}
                rowKey={(item) => `${item.object_type}:${item.host_name}:${item.service_desc ?? ''}`}
                empty={
                  <Trans
                    message={msg('No host or service declares {directive}. Enable the simulation above or add it to the configuration.')}
                    values={{
                      directive: <code className="font-mono">fushinban_sla_target</code>,
                    }}
                  />
                }
                cellPadding="px-3 py-2.5"
                columns={[
                  {
                    label: t('Object'),
                    card: 'title',
                    className: 'font-mono',
                    cell: (item) => (
                      <button
                        type="button"
                        onClick={() =>
                          onSelectTrendTarget({ host: item.host_name, service: item.service_desc })
                        }
                        title={t('Show the daily trend')}
                        className="text-left hover:underline"
                      >
                        <span className="font-semibold">{item.host_name}</span>
                        {item.service_desc ? (
                          <span className="text-slate-600 dark:text-slate-400"> / {item.service_desc}</span>
                        ) : null}
                      </button>
                    ),
                  },
                  {
                    label: t('Window / Period'),
                    className: 'font-mono text-[11px] text-slate-600 dark:text-slate-400',
                    cell: (item) => (
                      <>
                        {item.window || '30d'}
                        {item.period ? (
                          <span className="ml-1.5 rounded bg-sky-500/10 px-1.5 py-0.5 text-[10px] text-sky-700 dark:text-sky-400">
                            {item.period}
                          </span>
                        ) : null}
                      </>
                    ),
                  },
                  {
                    label: t('Status'),
                    cell: (item) => (
                      <span
                        className={`inline-flex rounded border px-1.5 py-0.5 font-mono text-[10px] uppercase ${slaStatusBadgeClass(item.status)}`}
                      >
                        {slaStatusLabel(item.status)}
                      </span>
                    ),
                  },
                  {
                    label: t('Actual'),
                    className: 'font-mono tabular-nums',
                    cell: (item) => `${item.actual_pct.toFixed(2)}%`,
                  },
                  {
                    label: t('Target'),
                    className: 'font-mono tabular-nums',
                    cell: (item) => (
                      `${item.target_pct.toFixed(2)}%${item.configured ? ' ★' : ''}`
                    ),
                  },
                  {
                    label: t('Margin'),
                    className: 'font-mono tabular-nums',
                    cell: (item) => (
                      <span
                        className={
                          item.margin_pct < 0
                            ? 'text-rose-800 dark:text-rose-400'
                            : 'text-emerald-800 dark:text-emerald-400'
                        }
                      >
                        {item.margin_pct >= 0 ? '+' : ''}
                        {item.margin_pct.toFixed(2)}%
                      </span>
                    ),
                  },
                  {
                    label: t('Error Budget Left (s)'),
                    className: 'font-mono tabular-nums',
                    cell: (item) => `${item.downtime_budget_remaining_seconds.toFixed(0)}s`,
                  },
                ]}
              />
            </div>
          </div>
        )}
      </QueryStateGuard>
    </div>
  );
};
