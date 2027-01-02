// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { BarChart3, RefreshCw, X } from 'lucide-react';
import { api } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import { queryKeys } from '../api/queryKeys';
import { AlertSummaryTab } from '../components/reports/AlertSummaryTab';
import { AvailabilityTab } from '../components/reports/AvailabilityTab';
import { HistogramTab, type HistogramBucketSize } from '../components/reports/HistogramTab';
import { SlaComplianceTab, type SlaTrendTarget } from '../components/reports/SlaComplianceTab';
import { HelpLink } from '../components/HelpLink';
import { TabBar } from '../components/TabBar';
import { tabPanelProps } from '../components/tabBarLogic';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { assertNever } from '../utils/assertNever';
import { type Message, msg, t } from '../i18n/i18n';

const RANGES: ReadonlyArray<{ value: string; label: Message }> = [
  { value: '24h', label: msg('Last 24h') },
  { value: '7d', label: msg('Last 7d') },
  { value: '30d', label: msg('Last 30d') },
];

const SLA_WINDOWS: ReadonlyArray<{ value: string; label: Message }> = [
  { value: '', label: msg('Object default (fushinban_sla_window)') },
  { value: '24h', label: msg('Rolling 24h') },
  { value: '7d', label: msg('Rolling 7d') },
  { value: '30d', label: msg('Rolling 30d') },
  { value: 'month', label: msg('This month (calendar)') },
  { value: 'quarter', label: msg('This quarter (calendar)') },
  { value: 'year', label: msg('This year (calendar)') },
];

const DEFAULT_SLA_TARGET_PCT = 99.5;

const REPORTS_URL_SCHEMA = {
  tab: {
    kind: 'enum',
    values: ['availability', 'compliance', 'summary', 'histogram'],
    defaultValue: 'availability',
  },
  from: { kind: 'string', defaultValue: '24h' },
  to: { kind: 'string', defaultValue: '' },
  host: { kind: 'string', defaultValue: '' },
  service: { kind: 'string', defaultValue: '' },
  sla_target: { kind: 'string', defaultValue: '' },
  window: { kind: 'string', defaultValue: '' },
  include_soft: { kind: 'boolean', defaultValue: false },
  bucket: { kind: 'enum', values: ['hour', 'day'], defaultValue: 'hour' },
} as const satisfies UrlFilterSchema;

function parseSlaTarget(raw: string): number | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const parsed = Number(trimmed);
  return Number.isFinite(parsed) && parsed > 0 && parsed <= 100 ? parsed : null;
}

export const ReportsPage: React.FC = () => {
  const { filters, setFilter, setFilters } = useUrlSyncedFilters(REPORTS_URL_SCHEMA);
  const {
    tab,
    from: range,
    to,
    host,
    service,
    sla_target: rawSlaTarget,
    window: slaWindow,
    include_soft: includeSoft,
    bucket,
  } = filters;

  const [lastSlaTargetPct, setLastSlaTargetPct] = useState(DEFAULT_SLA_TARGET_PCT);
  const [selectedTrendTarget, setSelectedTrendTarget] = useState<SlaTrendTarget | null>(null);

  const parsedSlaTarget = parseSlaTarget(rawSlaTarget);
  const simulateDefaultTarget = parsedSlaTarget !== null;
  const slaTargetPct = parsedSlaTarget ?? lastSlaTargetPct;

  const debouncedHost = useDebouncedValue(host.trim(), 200);
  const debouncedService = useDebouncedValue(service.trim(), 200);
  const effectiveTo = to.trim() || undefined;
  const hasExplicitComplianceRange = Boolean(effectiveTo);
  const isPresetRange = RANGES.some((r) => r.value === range);

  const handleToggleSimulateDefaultTarget = (checked: boolean) => {
    if (checked) {
      setFilter('sla_target', String(lastSlaTargetPct));
    } else {
      setFilter('sla_target', '');
    }
  };

  const handleChangeSlaTargetPct = (pct: number) => {
    setLastSlaTargetPct(pct);
    setFilter('sla_target', String(pct));
  };

  const availQuery = useQuery({
    queryKey: [
      ...queryKeys.reportAvailability,
      range,
      effectiveTo ?? '',
      debouncedHost,
      debouncedService,
      includeSoft,
    ],
    queryFn: () =>
      api.availabilityReport({
        from: range,
        to: effectiveTo,
        host: debouncedHost || undefined,
        service: debouncedService || undefined,
        include_soft: includeSoft,
      }),
    enabled: tab === 'availability',
  });

  const complianceQuery = useQuery({
    queryKey: [
      ...queryKeys.slaCompliance,
      slaWindow,
      hasExplicitComplianceRange ? range : '',
      effectiveTo ?? '',
      debouncedHost,
      debouncedService,
      simulateDefaultTarget,
      slaTargetPct,
      includeSoft,
    ],
    queryFn: () =>
      enterpriseApi.slaCompliance({
        window: slaWindow || undefined,
        from: hasExplicitComplianceRange ? range : undefined,
        to: hasExplicitComplianceRange ? effectiveTo : undefined,
        host: debouncedHost || undefined,
        service: debouncedService || undefined,
        target_pct: simulateDefaultTarget ? slaTargetPct : undefined,
        include_soft: includeSoft,
      }),
    enabled: tab === 'compliance',
  });

  const trendHost = selectedTrendTarget?.host ?? (debouncedHost || undefined);
  const trendService =
    selectedTrendTarget !== null
      ? selectedTrendTarget.service
      : debouncedService || undefined;

  const effectiveTrendWindow = slaWindow || (hasExplicitComplianceRange && ['24h', '7d', '30d', '90d'].includes(range) ? range : '30d');

  const trendQuery = useQuery({
    queryKey: [
      ...queryKeys.slaTrend,
      effectiveTrendWindow,
      trendHost ?? '',
      trendService ?? '',
    ],
    queryFn: () =>
      enterpriseApi.slaTrend({
        window: effectiveTrendWindow,
        host: trendHost,
        service: trendService,
      }),
    enabled: tab === 'compliance',
  });

  const summaryQuery = useQuery({
    queryKey: [...queryKeys.reportSummary, range, effectiveTo ?? ''],
    queryFn: () => api.alertSummaryReport({ from: range, to: effectiveTo, limit: 50 }),
    enabled: tab === 'summary',
  });

  const histQuery = useQuery({
    queryKey: [...queryKeys.reportHistogram, range, effectiveTo ?? '', bucket],
    queryFn: () => api.histogramReport({ from: range, to: effectiveTo, bucket }),
    enabled: tab === 'histogram',
  });

  const handleRefresh = () => {
    switch (tab) {
      case 'availability':
        void availQuery.refetch();
        return;
      case 'compliance':
        void complianceQuery.refetch();
        void trendQuery.refetch();
        return;
      case 'summary':
        void summaryQuery.refetch();
        return;
      case 'histogram':
        void histQuery.refetch();
        return;
      default:
        return assertNever(tab, 'ReportTab');
    }
  };

  const showObjectFilters = tab === 'availability' || tab === 'compliance';
  const hasScopedFilters = Boolean(host.trim() || service.trim() || effectiveTo);

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <div className="flex items-center gap-2">
            <h1 className="inline-flex items-center gap-2 text-2xl font-bold tracking-tight">
              <BarChart3 className="h-6 w-6 text-sky-500" aria-hidden="true" />
              {t('Reports & SLA')}
            </h1>
            <HelpLink
              page="compatibility"
              anchor={{ en: 'names-of-fushinban', fr: 'noms-propres-à-fushinban' }}
              topic={t('Reports & SLA')}
            />
          </div>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Nagios 4 availability percentages, top alert producers, and alert frequency histograms.')}
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <TabBar
            label={t('Report type')}
            idPrefix="reports"
            activeId={tab}
            onChange={(id) => setFilter('tab', id, { replace: false })}
            tabs={[
              { id: 'availability', label: t('Availability / SLA') },
              { id: 'compliance', label: t('SLA Compliance') },
              { id: 'summary', label: t('Alert Summary') },
              { id: 'histogram', label: t('Histogram') },
            ]}
          />

          {tab === 'compliance' ? (
            <select
              aria-label={t('SLA window')}
              value={slaWindow}
              onChange={(e) => setFilters({ window: e.target.value, to: '' })}
              className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-1.5 text-xs"
            >
              {SLA_WINDOWS.map((w) => (
                <option key={w.value || 'auto'} value={w.value}>
                  {t(w.label)}
                </option>
              ))}
            </select>
          ) : (
            <select
              aria-label={t('Report range')}
              value={range}
              onChange={(e) => setFilters({ from: e.target.value, to: '' })}
              className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-1.5 text-xs"
            >
              {RANGES.map((r) => (
                <option key={r.value} value={r.value}>
                  {t(r.label)}
                </option>
              ))}
              {!isPresetRange && <option value={range}>{range}</option>}
            </select>
          )}

          <button
            type="button"
            onClick={handleRefresh}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Refresh')}
          </button>
        </div>
      </div>

      {(showObjectFilters || effectiveTo) && (
        <div className="flex flex-wrap items-center gap-2 text-xs">
          {showObjectFilters && (
            <>
              <input
                type="text"
                aria-label={t('Filter by host')}
                value={host}
                onChange={(e) => {
                  setSelectedTrendTarget(null);
                  setFilter('host', e.target.value);
                }}
                placeholder={t('Filter by host…')}
                className="h-8 w-44 rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 font-mono text-xs focus:border-sky-500 focus:outline-none"
              />
              <input
                type="text"
                aria-label={t('Filter by service')}
                value={service}
                onChange={(e) => {
                  setSelectedTrendTarget(null);
                  setFilter('service', e.target.value);
                }}
                placeholder={t('Filter by service…')}
                className="h-8 w-48 rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 font-mono text-xs focus:border-sky-500 focus:outline-none"
              />
            </>
          )}
          {effectiveTo && (
            <span className="inline-flex items-center gap-1 rounded-full border border-sky-500/35 bg-sky-500/10 px-2.5 py-1 font-mono text-[11px] text-sky-800 dark:text-sky-300">
              {range} → {effectiveTo}
              <button
                type="button"
                aria-label={t('Clear custom time range')}
                onClick={() => setFilters({ from: '24h', to: '' })}
                className="rounded-full p-0.5 hover:bg-sky-500/20"
              >
                <X className="h-3 w-3" aria-hidden="true" />
              </button>
            </span>
          )}
          {hasScopedFilters && (
            <button
              type="button"
              onClick={() => {
                setSelectedTrendTarget(null);
                setFilters({ host: '', service: '', from: '24h', to: '' });
              }}
              className="text-xs font-medium text-sky-700 hover:underline dark:text-sky-400"
            >
              {t('Clear filters')}
            </button>
          )}
        </div>
      )}

      <div {...tabPanelProps('reports', tab)}>
        {(() => {
          switch (tab) {
            case 'compliance':
              return (
                <SlaComplianceTab
                  slaWindow={slaWindow}
                  simulateDefaultTarget={simulateDefaultTarget}
                  onToggleSimulateDefaultTarget={handleToggleSimulateDefaultTarget}
                  slaTargetPct={slaTargetPct}
                  onChangeSlaTargetPct={handleChangeSlaTargetPct}
                  includeSoft={includeSoft}
                  onToggleIncludeSoft={(checked) => setFilter('include_soft', checked)}
                  selectedTrendTarget={selectedTrendTarget}
                  onSelectTrendTarget={setSelectedTrendTarget}
                  compliance={{
                    data: complianceQuery.data,
                    isLoading: complianceQuery.isLoading,
                    isError: complianceQuery.isError,
                    error: complianceQuery.error,
                    refetch: complianceQuery.refetch,
                  }}
                  trend={{
                    data: trendQuery.data,
                    isLoading: trendQuery.isLoading,
                    isError: trendQuery.isError,
                    error: trendQuery.error,
                    refetch: trendQuery.refetch,
                  }}
                />
              );
            case 'availability':
              return (
                <AvailabilityTab
                  range={range}
                  includeSoft={includeSoft}
                  onToggleIncludeSoft={(checked) => setFilter('include_soft', checked)}
                  data={availQuery.data}
                  isLoading={availQuery.isLoading}
                  isError={availQuery.isError}
                  error={availQuery.error}
                  onRetry={() => void availQuery.refetch()}
                />
              );
            case 'summary':
              return (
                <AlertSummaryTab
                  data={summaryQuery.data}
                  isLoading={summaryQuery.isLoading}
                  isError={summaryQuery.isError}
                  error={summaryQuery.error}
                  onRetry={() => void summaryQuery.refetch()}
                />
              );
            case 'histogram':
              return (
                <HistogramTab
                  bucket={bucket}
                  onChangeBucket={(next: HistogramBucketSize) => setFilter('bucket', next)}
                  data={histQuery.data}
                  isLoading={histQuery.isLoading}
                  isError={histQuery.isError}
                  error={histQuery.error}
                  onRetry={() => void histQuery.refetch()}
                />
              );
            default:
              return assertNever(tab, 'ReportsPage active tab');
          }
        })()}
      </div>
    </div>
  );
};
