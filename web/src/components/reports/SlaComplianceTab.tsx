// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { Link } from 'react-router-dom';
import { Download, Flame, History, PanelRightOpen } from 'lucide-react';
import type {
  SLAComplianceResponse,
  SLAComplianceStatus,
  SLATrendResponse,
} from '../../api/enterprise';
import { assertNever } from '../../utils/assertNever';
import { buildSLAComplianceCsv, downloadCsvFile } from '../../utils/bulkActions';
import {
  aggregateDailySlaTrend,
  computeSlaTrendChart,
  computeTooltipPosition,
  finiteMinMax,
  formatErrorBudgetSeconds,
  nextTimelineIndex,
  outageHistoryPath,
} from '../../utils/chartGeometry';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { objectLabel } from '../../utils/objectLink';
import { InspectLink } from '../inspector/InspectLink';
import { inspectObject } from '../inspector/inspectTarget';
import { QueryStateGuard } from '../QueryStateGuard';
import { Trans } from '../../i18n/Trans';
import { DataTable } from '../DataTable';
import { msg, show, t } from '../../i18n/i18n';
import {
  burnMultiplierClass,
  burnRateSeverityMeta,
  countBurnRateStatuses,
  formatBurnRateMultiplier,
  formatExhaustionForecast,
  isBurnRateAtRisk,
  sortByWorstBurn,
  worstBurnRate,
} from './sloBurnRatePure';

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
  const [activeBarIdx, setActiveBarIdx] = useState<number | null>(null);
  const [burnOnly, setBurnOnly] = useState(false);
  const [dateFormat] = useDateFormat();

  const sortedItems = useMemo(
    () => sortByWorstBurn(compliance.data?.items ?? []),
    [compliance.data?.items],
  );
  const burnCounts = useMemo(() => countBurnRateStatuses(sortedItems), [sortedItems]);
  const effectiveBurnOnly = burnOnly && burnCounts.atRisk > 0;
  const displayedItems = useMemo(
    () =>
      effectiveBurnOnly
        ? sortedItems.filter((item) => isBurnRateAtRisk(item.burn_rate))
        : sortedItems,
    [effectiveBurnOnly, sortedItems],
  );

  const dailyTrendSeries = useMemo(
    () => aggregateDailySlaTrend(trend.data?.points ?? []),
    [trend.data?.points],
  );

  const effectiveTarget = useMemo(() => {
    const items = compliance.data?.items ?? [];
    if (selectedTrendTarget) {
      const matched = items.find(
        (item) =>
          item.host_name === selectedTrendTarget.host &&
          (item.service_desc ?? '') === (selectedTrendTarget.service ?? ''),
      );
      if (matched) {
        return {
          targetPct: matched.target_pct,
          warningThresholdPct: matched.warning_threshold_pct,
        };
      }
    }
    if (simulateDefaultTarget) {
      return { targetPct: slaTargetPct, warningThresholdPct: undefined };
    }
    if (items.length === 1 && items[0]) {
      return {
        targetPct: items[0].target_pct,
        warningThresholdPct: items[0].warning_threshold_pct,
      };
    }
    if (items.length > 1) {
      const bounds = finiteMinMax(items.map((item) => item.target_pct));
      if (bounds) {
        const uniformWarn =
          bounds.min === bounds.max &&
          items.every((item) => item.warning_threshold_pct === items[0]?.warning_threshold_pct)
            ? items[0]?.warning_threshold_pct
            : undefined;
        return { targetPct: bounds.max, warningThresholdPct: uniformWarn };
      }
    }
    return { targetPct: 99.9, warningThresholdPct: undefined };
  }, [compliance.data?.items, selectedTrendTarget, simulateDefaultTarget, slaTargetPct]);

  const trendChart = useMemo(
    () => computeSlaTrendChart(dailyTrendSeries, effectiveTarget),
    [dailyTrendSeries, effectiveTarget],
  );

  const safeActiveIdx =
    activeBarIdx !== null && activeBarIdx < trendChart.bars.length ? activeBarIdx : null;
  const activeBar = safeActiveIdx !== null ? trendChart.bars[safeActiveIdx] ?? null : null;
  const popoverPos = activeBar
    ? computeTooltipPosition(
        activeBar.centerX,
        activeBar.y,
        trendChart.viewBoxWidth,
        trendChart.viewBoxHeight,
      )
    : null;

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
            <div
              className={`grid grid-cols-1 gap-3 ${burnCounts.atRisk > 0 ? 'sm:grid-cols-5' : 'sm:grid-cols-4'}`}
            >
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
              {burnCounts.atRisk > 0 && (
                <button
                  type="button"
                  data-testid="sla-burn-filter-pill"
                  aria-pressed={effectiveBurnOnly}
                  onClick={() => setBurnOnly((prev) => !prev)}
                  className={`rounded-xl border p-4 text-left transition ${
                    burnCounts.exhausted > 0 || burnCounts.fastBurn > 0
                      ? `border-rose-500/40 bg-rose-500/10 hover:bg-rose-500/15 ${
                          effectiveBurnOnly ? 'ring-2 ring-rose-500/70' : ''
                        }`
                      : `border-amber-500/40 bg-amber-500/10 hover:bg-amber-500/15 ${
                          effectiveBurnOnly ? 'ring-2 ring-amber-500/70' : ''
                        }`
                  }`}
                >
                  <div
                    className={`flex items-center gap-1.5 text-[11px] uppercase font-medium ${
                      burnCounts.exhausted > 0 || burnCounts.fastBurn > 0
                        ? 'text-rose-800 dark:text-rose-400'
                        : 'text-amber-800 dark:text-amber-400'
                    }`}
                  >
                    <Flame className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                    <span>{t('Burn Rate & Forecast')}</span>
                  </div>
                  <div
                    className={`mt-1 text-2xl font-bold font-mono tabular-nums ${
                      burnCounts.exhausted > 0 || burnCounts.fastBurn > 0
                        ? 'text-rose-800 dark:text-rose-400'
                        : 'text-amber-800 dark:text-amber-400'
                    }`}
                  >
                    {burnCounts.atRisk}
                  </div>
                  <div className="mt-1 text-[10px] font-medium text-slate-600 dark:text-slate-300">
                    {effectiveBurnOnly
                      ? t('Showing burning/exhausted only · Click to show all')
                      : t('Filter burning/exhausted SLOs')}
                  </div>
                </button>
              )}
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
                    <div className="flex flex-wrap items-center gap-2 text-xs font-semibold">
                      <span>
                        {t('Daily SLA Trend & Error Budget Burn-down')} —{' '}
                        {selectedTrendTarget
                          ? `${selectedTrendTarget.host}${selectedTrendTarget.service ? ` / ${selectedTrendTarget.service}` : ''}`
                          : t('All tracked objects')}
                      </span>
                      <span className="rounded border border-sky-500/35 bg-sky-500/10 px-1.5 py-0.5 font-mono text-[10px] font-medium text-sky-800 dark:text-sky-300 tabular-nums">
                        {t('Target: {pct}%', { pct: trendChart.targetPct.toFixed(2) })}
                      </span>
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
                  <div
                    className="relative mx-auto w-full"
                    style={{
                      maxWidth: `${Math.round((trendChart.viewBoxWidth / trendChart.viewBoxHeight) * 176)}px`,
                    }}
                  >
                    <svg
                      viewBox={`0 0 ${trendChart.viewBoxWidth} ${trendChart.viewBoxHeight}`}
                      role="img"
                      tabIndex={0}
                      aria-label={t('Daily SLA availability trend')}
                      className="block h-auto w-full select-none"
                      data-testid="sla-trend-svg"
                      onMouseLeave={() => setActiveBarIdx(null)}
                      onFocus={() => {
                        if (safeActiveIdx === null && trendChart.bars.length > 0) {
                          setActiveBarIdx(trendChart.bars.length - 1);
                        }
                      }}
                      onBlur={() => setActiveBarIdx(null)}
                      onKeyDown={(e) => {
                        const next = nextTimelineIndex(safeActiveIdx, e.key, trendChart.bars.length);
                        if (next === undefined) return;
                        e.preventDefault();
                        setActiveBarIdx(next);
                      }}
                    >
                      {trendChart.yTicks.map((tick) => (
                        <g key={tick.ratio}>
                          <line
                            x1={trendChart.pad.left}
                            x2={trendChart.pad.left + trendChart.plotW}
                            y1={tick.y}
                            y2={tick.y}
                            stroke="currentColor"
                            className="text-slate-200 dark:text-slate-800"
                            strokeWidth="1"
                          />
                          <text
                            x={trendChart.pad.left - 6}
                            y={tick.y + 3}
                            textAnchor="end"
                            className="fill-slate-600 dark:fill-slate-400 font-mono text-[10px] tabular-nums"
                          >
                            {tick.label}
                          </text>
                        </g>
                      ))}

                      {trendChart.bars.map((bar, idx) => (
                        <rect
                          key={bar.day}
                          x={bar.x}
                          y={bar.y}
                          width={bar.width}
                          height={bar.height}
                          rx={2}
                          fill={bar.fill}
                          opacity={safeActiveIdx === null || safeActiveIdx === idx ? 0.92 : 0.4}
                          stroke={safeActiveIdx === idx ? '#0f172a' : 'none'}
                          strokeWidth={safeActiveIdx === idx ? 1 : 0}
                          onMouseEnter={() => setActiveBarIdx(idx)}
                          className="cursor-pointer transition-opacity"
                        />
                      ))}

                      <g pointerEvents="none">
                        <line
                          data-testid="sla-target-line"
                          x1={trendChart.pad.left}
                          x2={trendChart.pad.left + trendChart.plotW}
                          y1={trendChart.targetY}
                          y2={trendChart.targetY}
                          stroke="#0284c7"
                          strokeDasharray="4 3"
                          strokeWidth="1.4"
                        />
                        <text
                          x={trendChart.pad.left + trendChart.plotW + 4}
                          y={trendChart.targetY + 3}
                          data-testid="sla-target-label"
                          className="fill-sky-700 dark:fill-sky-400 font-mono text-[9px] font-semibold tabular-nums"
                        >
                          {trendChart.targetPct.toFixed(2)}%
                        </text>
                      </g>

                      {trendChart.xTicks.map((tick) => (
                        <text
                          key={`${tick.label}-${tick.x.toFixed(1)}`}
                          x={tick.x}
                          y={trendChart.viewBoxHeight - 8}
                          textAnchor={tick.textAnchor}
                          className="fill-slate-600 dark:fill-slate-400 font-mono text-[10px] tabular-nums"
                        >
                          {tick.label}
                        </text>
                      ))}
                    </svg>

                    {activeBar && popoverPos && (
                      <div
                        data-testid="sla-trend-tooltip"
                        data-flip={popoverPos.flipLeft ? 'left' : 'right'}
                        style={
                          popoverPos.flipLeft
                            ? {
                                right: `calc(${(100 - popoverPos.leftPct).toFixed(2)}% + 10px)`,
                                top: `${popoverPos.topPct.toFixed(2)}%`,
                              }
                            : {
                                left: `calc(${popoverPos.leftPct.toFixed(2)}% + 10px)`,
                                top: `${popoverPos.topPct.toFixed(2)}%`,
                              }
                        }
                        className="pointer-events-none absolute z-10 -translate-y-1/2 rounded-lg border border-slate-200 bg-white/95 px-2.5 py-1.5 text-[11px] font-mono text-slate-800 shadow-lg backdrop-blur-xs dark:border-slate-700 dark:bg-slate-900/95 dark:text-slate-100"
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="font-semibold">{activeBar.day}</span>
                          <span
                            className={`rounded border px-1 py-0.2 text-[9px] uppercase ${slaStatusBadgeClass(activeBar.status)}`}
                          >
                            {slaStatusLabel(activeBar.status)}
                          </span>
                        </div>
                        <div className="mt-0.5 tabular-nums">
                          {activeBar.pct.toFixed(2)}%{' '}
                          <span className="text-slate-500 dark:text-slate-400">
                            / {trendChart.targetPct.toFixed(2)}%
                          </span>
                        </div>
                        <div className="text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
                          {t('Unplanned downtime: {duration}', {
                            duration: formatErrorBudgetSeconds(activeBar.unplanned),
                          })}
                        </div>
                      </div>
                    )}
                  </div>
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

            {effectiveBurnOnly && (
              <div className="flex items-center justify-between gap-2 rounded-xl border border-amber-500/35 bg-amber-500/10 px-3 py-2 text-xs">
                <span className="font-medium text-amber-900 dark:text-amber-300">
                  {t('Showing {shown} burning/exhausted of {total} tracked SLOs', {
                    shown: displayedItems.length,
                    total: sortedItems.length,
                  })}
                </span>
                <button
                  type="button"
                  onClick={() => setBurnOnly(false)}
                  className="font-medium text-sky-700 hover:underline dark:text-sky-400"
                >
                  {t('Show all')}
                </button>
              </div>
            )}

            <div tabIndex={0} className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
              <DataTable
                items={displayedItems}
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
                      <div className="flex items-center gap-1.5">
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
                        <InspectLink
                          target={inspectObject(item.host_name, item.service_desc)}
                          aria-label={t('Inspect {label}', {
                            label: objectLabel(item.host_name, item.service_desc),
                          })}
                          title={t('Inspect {label}', {
                            label: objectLabel(item.host_name, item.service_desc),
                          })}
                          className="shrink-0 rounded p-0.5 text-slate-500 hover:bg-slate-100 hover:text-sky-700 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-sky-400"
                        >
                          <PanelRightOpen className="h-3.5 w-3.5" aria-hidden="true" />
                        </InspectLink>
                      </div>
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
                    label: t('Error Budget Left'),
                    className: 'font-mono tabular-nums',
                    cell: (item) => (
                      <span
                        title={`${Math.round(item.downtime_budget_remaining_seconds)}s`}
                        className={
                          item.downtime_budget_remaining_seconds < 0
                            ? 'text-rose-800 dark:text-rose-400'
                            : ''
                        }
                      >
                        {formatErrorBudgetSeconds(item.downtime_budget_remaining_seconds)}
                      </span>
                    ),
                  },
                  {
                    label: t('Burn Rate'),
                    cell: (item) => {
                      const br = item.burn_rate;
                      if (!br) {
                        return (
                          <span
                            className="font-mono text-slate-400 dark:text-slate-500"
                            title={t('Burn rate unavailable for historical periods')}
                          >
                            —
                          </span>
                        );
                      }
                      const meta = burnRateSeverityMeta(br.status);
                      const isIdleExhausted = br.status === 'exhausted' && worstBurnRate(br) <= 0;
                      return (
                        <div className="space-y-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span
                              data-burn-status={br.status}
                              title={
                                isIdleExhausted
                                  ? t('Budget Exhausted (no active burn)')
                                  : t(meta.label)
                              }
                              className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase ${meta.badgeClass}`}
                            >
                              {br.status !== 'ok' && !isIdleExhausted && (
                                <Flame className="h-2.5 w-2.5 shrink-0" aria-hidden="true" />
                              )}
                              {t(meta.shortLabel)}
                            </span>
                            {isIdleExhausted && (
                              <span className="text-[10px] font-sans text-slate-500 dark:text-slate-400">
                                {t('No active burn')}
                              </span>
                            )}
                          </div>
                          <div className="flex flex-wrap items-center gap-1 font-mono text-[10px] tabular-nums">
                            <span
                              className={burnMultiplierClass(br.burn_rate_1h)}
                              title={t('1h window: {rate} ({avail}% availability)', {
                                rate: formatBurnRateMultiplier(br.burn_rate_1h),
                                avail: br.avail_1h_pct.toFixed(2),
                              })}
                            >
                              1h {formatBurnRateMultiplier(br.burn_rate_1h)}
                            </span>
                            <span className="text-slate-400" aria-hidden="true">
                              /
                            </span>
                            <span
                              className={burnMultiplierClass(br.burn_rate_6h)}
                              title={t('6h window: {rate} ({avail}% availability)', {
                                rate: formatBurnRateMultiplier(br.burn_rate_6h),
                                avail: br.avail_6h_pct.toFixed(2),
                              })}
                            >
                              6h {formatBurnRateMultiplier(br.burn_rate_6h)}
                            </span>
                            <span className="text-slate-400" aria-hidden="true">
                              /
                            </span>
                            <span
                              className={burnMultiplierClass(br.burn_rate_24h)}
                              title={t('24h window: {rate} ({avail}% availability)', {
                                rate: formatBurnRateMultiplier(br.burn_rate_24h),
                                avail: br.avail_24h_pct.toFixed(2),
                              })}
                            >
                              24h {formatBurnRateMultiplier(br.burn_rate_24h)}
                            </span>
                          </div>
                        </div>
                      );
                    },
                  },
                  {
                    label: t('Forecast'),
                    className: 'font-mono tabular-nums',
                    cell: (item) => {
                      const br = item.burn_rate;
                      if (!br) {
                        return <span className="text-slate-400 dark:text-slate-500">—</span>;
                      }
                      const forecast = formatExhaustionForecast(br);
                      if (!forecast) {
                        return (
                          <span
                            className="text-slate-400 dark:text-slate-500"
                            title={t('No error budget exhaustion projected')}
                          >
                            —
                          </span>
                        );
                      }
                      const meta = burnRateSeverityMeta(br.status);
                      const formattedEta = br.estimated_exhaustion_at
                        ? formatNagiosDate(br.estimated_exhaustion_at, dateFormat)
                        : '—';
                      const tooltip =
                        formattedEta !== '—'
                          ? t('Estimated exhaustion: {timestamp}', { timestamp: formattedEta })
                          : t('Error budget consumed: {pct}%', {
                              pct: Math.max(0, br.error_budget_consumed_pct).toFixed(1),
                            });
                      return (
                        <span
                          title={tooltip}
                          className={`whitespace-nowrap text-[11px] font-medium ${meta.textClass}`}
                        >
                          {show(forecast)}
                        </span>
                      );
                    },
                  },
                  {
                    label: t('Outages'),
                    className: 'font-mono',
                    cell: (item) => (
                      <Link
                        to={outageHistoryPath({
                          host: item.host_name,
                          service: item.service_desc,
                          from: compliance.data?.from,
                          to: compliance.data?.to,
                        })}
                        aria-label={t('Outage history for {object}', {
                          object: objectLabel(item.host_name, item.service_desc),
                        })}
                        className="inline-flex items-center gap-1 rounded-md border border-slate-300 dark:border-slate-700 px-2 py-0.5 text-[11px] font-sans font-medium text-sky-700 hover:bg-slate-100 dark:text-sky-400 dark:hover:bg-slate-800"
                      >
                        <History className="h-3 w-3" aria-hidden="true" />
                        {t('History')}
                      </Link>
                    ),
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
