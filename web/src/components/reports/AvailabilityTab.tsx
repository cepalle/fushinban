// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Download } from 'lucide-react';
import type { AvailabilityReport } from '../../api/types';
import { buildAvailabilityCsv, downloadCsvFile } from '../../utils/bulkActions';
import { QueryStateGuard } from '../QueryStateGuard';
import { t } from '../../i18n/i18n';

interface Props {
  range: string;
  includeSoft: boolean;
  onToggleIncludeSoft: (checked: boolean) => void;
  data?: AvailabilityReport;
  isLoading: boolean;
  isError: boolean;
  error: unknown;
  onRetry: () => void;
}

export const AvailabilityTab: React.FC<Props> = ({
  range,
  includeSoft,
  onToggleIncludeSoft,
  data,
  isLoading,
  isError,
  error,
  onRetry,
}) => (
  <div className="space-y-3">
    <div className="flex flex-wrap items-center justify-between gap-3">
      <label className="inline-flex items-center gap-1.5 text-xs font-medium text-slate-600 dark:text-slate-400">
        <input
          type="checkbox"
          checked={includeSoft}
          onChange={(e) => onToggleIncludeSoft(e.target.checked)}
        />
        {t('Include SOFT states')}
      </label>
      <button
        type="button"
        disabled={!data || data.items.length === 0}
        onClick={() => {
          if (!data) return;
          downloadCsvFile(`fushinban-availability-${range}.csv`, buildAvailabilityCsv(data.items));
        }}
        className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
      >
        <Download className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Export CSV')}
      </button>
    </div>

    <QueryStateGuard
      isLoading={isLoading}
      isError={isError}
      error={error}
      hasData={data !== undefined}
      loadingLabel={t('Computing availability…')}
      title={t('Unable to load availability report')}
      onRetry={onRetry}
    >
      <div tabIndex={0} className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
        <table className="card-table w-full text-left text-xs">
          <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
            <tr>
              <th className="px-4 py-2.5">{t('Target')}</th>
              <th className="px-4 py-2.5">SLA %</th>
              <th className="px-4 py-2.5">{t('Breakdown')}</th>
              <th className="px-4 py-2.5">OK / UP</th>
              <th className="px-4 py-2.5">WARN</th>
              <th className="px-4 py-2.5">CRIT / DOWN</th>
              <th className="px-4 py-2.5">{t('Downtime')}</th>
              <th className="px-4 py-2.5">{t('Indeterminate')}</th>
            </tr>
          </thead>
          <tbody className="font-mono tabular-nums">
            {data?.items.length === 0 ? (
              <tr>
                <td colSpan={8} className="py-10 text-center font-sans text-slate-600 dark:text-slate-400">
                  {t('No monitored objects found in this window.')}
                </td>
              </tr>
            ) : (
              data?.items.map((item) => {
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
                  <tr key={key} className="border-b border-slate-200 dark:border-slate-800/70">
                    <td data-card="title" className="px-4 py-2.5 font-semibold text-sky-700 dark:text-sky-400">
                      {item.host_name}
                      {item.service_desc ? ` / ${item.service_desc}` : ''}
                    </td>
                    <td data-label="SLA %" className="px-4 py-2.5 font-semibold">
                      {item.availability_percent.toFixed(2)}%
                    </td>
                    <td data-label={t('Breakdown')} className="px-4 py-2.5 min-w-[140px]">
                      <div className="flex h-2.5 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                        <div className="bg-emerald-500" style={{ width: `${okPct}%` }} />
                        <div className="bg-amber-500" style={{ width: `${warnPct}%` }} />
                        <div className="bg-rose-500" style={{ width: `${critPct}%` }} />
                        <div
                          className="bg-sky-400"
                          style={{ width: `${item.scheduled_downtime_percent}%` }}
                        />
                      </div>
                    </td>
                    <td data-label="OK / UP" className="px-4 py-2.5 text-emerald-800 dark:text-emerald-400">
                      {okPct.toFixed(2)}%
                    </td>
                    <td data-label="WARN" className="px-4 py-2.5 text-amber-800 dark:text-amber-400">
                      {warnPct.toFixed(2)}%
                    </td>
                    <td data-label="CRIT / DOWN" className="px-4 py-2.5 text-rose-800 dark:text-rose-400">
                      {critPct.toFixed(2)}%
                    </td>
                    <td data-label={t('Downtime')} className="px-4 py-2.5 text-sky-700 dark:text-sky-400">
                      {item.scheduled_downtime_percent.toFixed(2)}%
                    </td>
                    <td data-label={t('Indeterminate')} className="px-4 py-2.5 text-slate-600 dark:text-slate-400">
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
);
