// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { BarChart3, Download, RefreshCw } from 'lucide-react';
import { api } from '../api/client';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { buildAvailabilityCsv, downloadCsvFile } from '../utils/bulkActions';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';

type ReportTab = 'availability' | 'summary' | 'histogram';

const RANGES: ReadonlyArray<{ value: string; label: string }> = [
  { value: '24h', label: 'Last 24h' },
  { value: '7d', label: 'Last 7d' },
  { value: '30d', label: 'Last 30d' },
];

const HISTOGRAM_SERIES: ReadonlyArray<{ key: string; color: string; label: string }> = [
  { key: 'CRITICAL', color: '#f43f5e', label: 'CRITICAL' },
  { key: 'DOWN', color: '#e11d48', label: 'DOWN' },
  { key: 'UNREACHABLE', color: '#f97316', label: 'UNREACHABLE' },
  { key: 'WARNING', color: '#f59e0b', label: 'WARNING' },
  { key: 'UNKNOWN', color: '#8b5cf6', label: 'UNKNOWN' },
  { key: 'OK', color: '#10b981', label: 'OK' },
  { key: 'UP', color: '#059669', label: 'UP' },
];

export const ReportsPage: React.FC = () => {
  const [dateFormat] = useDateFormat();
  const [tab, setTab] = useState<ReportTab>('availability');
  const [range, setRange] = useState('24h');
  const [includeSoft, setIncludeSoft] = useState(false);
  const [bucket, setBucket] = useState<'hour' | 'day'>('hour');

  const availQuery = useQuery({
    queryKey: ['reports', 'availability', range, includeSoft],
    queryFn: () => api.availabilityReport({ from: range, include_soft: includeSoft }),
    enabled: tab === 'availability',
  });

  const summaryQuery = useQuery({
    queryKey: ['reports', 'summary', range],
    queryFn: () => api.alertSummaryReport({ from: range, limit: 50 }),
    enabled: tab === 'summary',
  });

  const histQuery = useQuery({
    queryKey: ['reports', 'histogram', range, bucket],
    queryFn: () => api.histogramReport({ from: range, bucket }),
    enabled: tab === 'histogram',
  });

  const maxBucketTotal = Math.max(
    1,
    ...(histQuery.data?.buckets.map((b) => b.total) ?? [0]),
  );

  const handleRefresh = () => {
    if (tab === 'availability') void availQuery.refetch();
    else if (tab === 'summary') void summaryQuery.refetch();
    else void histQuery.refetch();
  };

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="inline-flex items-center gap-2 text-2xl font-bold tracking-tight">
            <BarChart3 className="h-6 w-6 text-sky-500" aria-hidden="true" />
            Reports &amp; SLA
          </h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">
            Nagios 4 availability percentages, top alert producers, and alert frequency histograms.
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <div
            role="tablist"
            aria-label="Report type"
            className="flex rounded-lg border border-slate-300 dark:border-slate-700 p-0.5 text-xs"
          >
            {(
              [
                ['availability', 'Availability / SLA'],
                ['summary', 'Alert Summary'],
                ['histogram', 'Histogram'],
              ] as const
            ).map(([id, label]) => (
              <button
                key={id}
                type="button"
                role="tab"
                aria-selected={tab === id}
                onClick={() => setTab(id)}
                className={`rounded-md px-3 py-1.5 font-medium ${
                  tab === id ? 'bg-sky-600 text-white' : 'text-slate-500 dark:text-slate-400'
                }`}
              >
                {label}
              </button>
            ))}
          </div>

          <select
            aria-label="Report range"
            value={range}
            onChange={(e) => setRange(e.target.value)}
            className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-1.5 text-xs"
          >
            {RANGES.map((r) => (
              <option key={r.value} value={r.value}>
                {r.label}
              </option>
            ))}
          </select>

          <button
            type="button"
            onClick={handleRefresh}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" /> Refresh
          </button>
        </div>
      </div>

      {tab === 'availability' && (
        <div className="space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <label className="inline-flex items-center gap-1.5 text-xs font-medium text-slate-600 dark:text-slate-400">
              <input
                type="checkbox"
                checked={includeSoft}
                onChange={(e) => setIncludeSoft(e.target.checked)}
              />
              Include SOFT states
            </label>
            <button
              type="button"
              disabled={!availQuery.data || availQuery.data.items.length === 0}
              onClick={() => {
                if (!availQuery.data) return;
                downloadCsvFile(
                  `shinken-availability-${range}.csv`,
                  buildAvailabilityCsv(availQuery.data.items),
                );
              }}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
            >
              <Download className="h-3.5 w-3.5" aria-hidden="true" /> Export CSV
            </button>
          </div>

          <QueryStateGuard
            isLoading={availQuery.isLoading}
            isError={availQuery.isError}
            error={availQuery.error}
            hasData={availQuery.data !== undefined}
            loadingLabel="Computing availability…"
            title="Unable to load availability report"
            onRetry={() => void availQuery.refetch()}
          >
            <div className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
              <table className="w-full text-left text-xs">
                <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                  <tr>
                    <th className="px-4 py-2.5">Target</th>
                    <th className="px-4 py-2.5">SLA %</th>
                    <th className="px-4 py-2.5">Breakdown</th>
                    <th className="px-4 py-2.5">OK / UP</th>
                    <th className="px-4 py-2.5">WARN</th>
                    <th className="px-4 py-2.5">CRIT / DOWN</th>
                    <th className="px-4 py-2.5">Downtime</th>
                    <th className="px-4 py-2.5">Indeterminate</th>
                  </tr>
                </thead>
                <tbody className="font-mono tabular-nums">
                  {availQuery.data?.items.length === 0 ? (
                    <tr>
                      <td colSpan={8} className="py-10 text-center font-sans text-slate-500">
                        No monitored objects found in this window.
                      </td>
                    </tr>
                  ) : (
                    availQuery.data?.items.map((item) => {
                      const okPct =
                        item.object_type === 'host'
                          ? (item.state_percent.UP ?? 0)
                          : (item.state_percent.OK ?? 0);
                      const warnPct = item.state_percent.WARNING ?? 0;
                      const critPct =
                        item.object_type === 'host'
                          ? (item.state_percent.DOWN ?? 0)
                          : (item.state_percent.CRITICAL ?? 0);
                      const key = `${item.object_type}:${item.host_name}/${item.service_desc ?? ''}`;
                      return (
                        <tr
                          key={key}
                          className="border-b border-slate-200 dark:border-slate-800/70"
                        >
                          <td className="px-4 py-2.5 font-semibold text-sky-600 dark:text-sky-400">
                            {item.host_name}
                            {item.service_desc ? ` / ${item.service_desc}` : ''}
                          </td>
                          <td className="px-4 py-2.5 font-semibold">
                            {item.availability_percent.toFixed(2)}%
                          </td>
                          <td className="px-4 py-2.5 min-w-[140px]">
                            <div className="flex h-2.5 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                              <div
                                className="bg-emerald-500"
                                style={{ width: `${okPct}%` }}
                              />
                              <div
                                className="bg-amber-500"
                                style={{ width: `${warnPct}%` }}
                              />
                              <div
                                className="bg-rose-500"
                                style={{ width: `${critPct}%` }}
                              />
                              <div
                                className="bg-sky-400"
                                style={{ width: `${item.scheduled_downtime_percent}%` }}
                              />
                            </div>
                          </td>
                          <td className="px-4 py-2.5 text-emerald-600 dark:text-emerald-400">
                            {okPct.toFixed(2)}%
                          </td>
                          <td className="px-4 py-2.5 text-amber-600 dark:text-amber-400">
                            {warnPct.toFixed(2)}%
                          </td>
                          <td className="px-4 py-2.5 text-rose-600 dark:text-rose-400">
                            {critPct.toFixed(2)}%
                          </td>
                          <td className="px-4 py-2.5 text-sky-600 dark:text-sky-400">
                            {item.scheduled_downtime_percent.toFixed(2)}%
                          </td>
                          <td className="px-4 py-2.5 text-slate-500">
                            {item.indeterminate_percent.toFixed(2)}%
                          </td>
                        </tr>
                      );
                    })
                  )}
                </tbody>
              </table>
            </div>
          </QueryStateGuard>
        </div>
      )}

      {tab === 'summary' && (
        <QueryStateGuard
          isLoading={summaryQuery.isLoading}
          isError={summaryQuery.isError}
          error={summaryQuery.error}
          hasData={summaryQuery.data !== undefined}
          loadingLabel="Aggregating alerts…"
          title="Unable to load alert summary"
          onRetry={() => void summaryQuery.refetch()}
        >
          <div className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
            <table className="w-full text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Target</th>
                  <th className="px-4 py-2.5">Total</th>
                  <th className="px-4 py-2.5">HARD</th>
                  <th className="px-4 py-2.5">SOFT</th>
                  <th className="px-4 py-2.5">Severity Breakdown</th>
                  <th className="px-4 py-2.5">Last Alert</th>
                </tr>
              </thead>
              <tbody className="font-mono tabular-nums">
                {summaryQuery.data?.items.length === 0 ? (
                  <tr>
                    <td colSpan={6} className="py-10 text-center font-sans text-slate-500">
                      No alerts recorded in this window.
                    </td>
                  </tr>
                ) : (
                  summaryQuery.data?.items.map((item) => (
                    <tr
                      key={`${item.object_type}:${item.host_name}/${item.service_desc ?? ''}`}
                      className="border-b border-slate-200 dark:border-slate-800/70"
                    >
                      <td className="px-4 py-2.5 font-semibold text-sky-600 dark:text-sky-400">
                        {item.host_name}
                        {item.service_desc ? ` / ${item.service_desc}` : ''}
                      </td>
                      <td className="px-4 py-2.5 font-bold">{item.total_alerts}</td>
                      <td className="px-4 py-2.5 text-rose-600 dark:text-rose-400">
                        {item.hard_alerts}
                      </td>
                      <td className="px-4 py-2.5 text-amber-600 dark:text-amber-400">
                        {item.soft_alerts}
                      </td>
                      <td className="px-4 py-2.5">
                        <div className="flex flex-wrap gap-1">
                          {Object.entries(item.counts).map(([st, n]) => (
                            <span
                              key={st}
                              className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 text-[10px]"
                            >
                              {st}: {n}
                            </span>
                          ))}
                        </div>
                      </td>
                      <td className="px-4 py-2.5 text-slate-500">
                        {item.last_alert_at ? formatNagiosDate(item.last_alert_at, dateFormat) : '—'}
                      </td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          </div>
        </QueryStateGuard>
      )}

      {tab === 'histogram' && (
        <div className="space-y-3">
          <div className="flex items-center gap-2 text-xs">
            <span className="text-slate-500">Bucket:</span>
            <select
              aria-label="Histogram bucket size"
              value={bucket}
              onChange={(e) => setBucket(e.target.value as 'hour' | 'day')}
              className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1 text-xs"
            >
              <option value="hour">Hour</option>
              <option value="day">Day</option>
            </select>
          </div>

          <QueryStateGuard
            isLoading={histQuery.isLoading}
            isError={histQuery.isError}
            error={histQuery.error}
            hasData={histQuery.data !== undefined}
            loadingLabel="Building histogram…"
            title="Unable to load histogram report"
            onRetry={() => void histQuery.refetch()}
          >
            <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
              {histQuery.data && histQuery.data.buckets.length > 0 ? (
                <>
                  <svg
                    viewBox={`0 0 ${Math.max(100, histQuery.data.buckets.length * 14)} 140`}
                    role="img"
                    aria-label="Alert histogram chart"
                    className="h-56 w-full"
                    data-testid="reports-histogram-svg"
                  >
                    {histQuery.data.buckets.map((b, idx) => {
                      const x = idx * 14 + 2;
                      let yCursor = 128;
                      return (
                        <g key={b.label}>
                          {HISTOGRAM_SERIES.map((s) => {
                            const count = b.counts[s.key] ?? 0;
                            if (count <= 0) return null;
                            const h = (count / maxBucketTotal) * 116;
                            yCursor -= h;
                            return (
                              <rect
                                key={s.key}
                                x={x}
                                y={yCursor}
                                width={10}
                                height={h}
                                fill={s.color}
                              >
                                <title>{`${b.label} · ${s.label}: ${count}`}</title>
                              </rect>
                            );
                          })}
                        </g>
                      );
                    })}
                  </svg>
                  <div className="flex flex-wrap gap-3 text-[11px] font-mono text-slate-500">
                    {HISTOGRAM_SERIES.map((s) => (
                      <span key={s.key} className="inline-flex items-center gap-1.5">
                        <span
                          className="h-2.5 w-2.5 rounded-xs"
                          style={{ backgroundColor: s.color }}
                        />
                        {s.label}
                      </span>
                    ))}
                    <span className="ml-auto">Total transitions: {histQuery.data.total}</span>
                  </div>
                </>
              ) : (
                <div className="py-10 text-center text-xs text-slate-500">
                  No state transitions in this window.
                </div>
              )}
            </div>
          </QueryStateGuard>
        </div>
      )}
    </div>
  );
};
