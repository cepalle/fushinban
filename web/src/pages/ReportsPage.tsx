// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { BarChart3, RefreshCw } from 'lucide-react';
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

const REPORTS_URL_SCHEMA = {
  tab: {
    kind: 'enum',
    values: ['availability', 'compliance', 'summary', 'histogram'],
    defaultValue: 'availability',
  },
} as const satisfies UrlFilterSchema;

export const ReportsPage: React.FC = () => {
  const { filters, setFilter } = useUrlSyncedFilters(REPORTS_URL_SCHEMA);
  const { tab } = filters;
  const [range, setRange] = useState('24h');
  const [includeSoft, setIncludeSoft] = useState(false);
  const [bucket, setBucket] = useState<HistogramBucketSize>('hour');
  const [slaWindow, setSlaWindow] = useState('');
  const [simulateDefaultTarget, setSimulateDefaultTarget] = useState(false);
  const [slaTargetPct, setSlaTargetPct] = useState(99.5);
  const [selectedTrendTarget, setSelectedTrendTarget] = useState<SlaTrendTarget | null>(null);

  const availQuery = useQuery({
    queryKey: [...queryKeys.reportAvailability, range, includeSoft],
    queryFn: () => api.availabilityReport({ from: range, include_soft: includeSoft }),
    enabled: tab === 'availability',
  });

  const complianceQuery = useQuery({
    queryKey: [
      ...queryKeys.slaCompliance,
      slaWindow,
      simulateDefaultTarget,
      slaTargetPct,
      includeSoft,
    ],
    queryFn: () =>
      enterpriseApi.slaCompliance({
        window: slaWindow || undefined,
        target_pct: simulateDefaultTarget ? slaTargetPct : undefined,
        include_soft: includeSoft,
      }),
    enabled: tab === 'compliance',
  });

  const trendQuery = useQuery({
    queryKey: [
      ...queryKeys.slaTrend,
      slaWindow || '30d',
      selectedTrendTarget?.host ?? '',
      selectedTrendTarget?.service ?? '',
    ],
    queryFn: () =>
      enterpriseApi.slaTrend({
        window: slaWindow || '30d',
        host: selectedTrendTarget?.host,
        service: selectedTrendTarget?.service,
      }),
    enabled: tab === 'compliance',
  });

  const summaryQuery = useQuery({
    queryKey: [...queryKeys.reportSummary, range],
    queryFn: () => api.alertSummaryReport({ from: range, limit: 50 }),
    enabled: tab === 'summary',
  });

  const histQuery = useQuery({
    queryKey: [...queryKeys.reportHistogram, range, bucket],
    queryFn: () => api.histogramReport({ from: range, bucket }),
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
              onChange={(e) => setSlaWindow(e.target.value)}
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
              onChange={(e) => setRange(e.target.value)}
              className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-1.5 text-xs"
            >
              {RANGES.map((r) => (
                <option key={r.value} value={r.value}>
                  {t(r.label)}
                </option>
              ))}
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

      <div {...tabPanelProps('reports', tab)}>
        {(() => {
          switch (tab) {
            case 'compliance':
              return (
                <SlaComplianceTab
                  slaWindow={slaWindow}
                  simulateDefaultTarget={simulateDefaultTarget}
                  onToggleSimulateDefaultTarget={setSimulateDefaultTarget}
                  slaTargetPct={slaTargetPct}
                  onChangeSlaTargetPct={setSlaTargetPct}
                  includeSoft={includeSoft}
                  onToggleIncludeSoft={setIncludeSoft}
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
                  onToggleIncludeSoft={setIncludeSoft}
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
                  onChangeBucket={setBucket}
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
