// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { AlertSummaryReport } from '../../api/types';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { QueryStateGuard } from '../QueryStateGuard';
import { t } from '../../i18n/i18n';

interface Props {
  data?: AlertSummaryReport;
  isLoading: boolean;
  isError: boolean;
  error: unknown;
  onRetry: () => void;
}

export const AlertSummaryTab: React.FC<Props> = ({
  data,
  isLoading,
  isError,
  error,
  onRetry,
}) => {
  const [dateFormat] = useDateFormat();

  return (
    <QueryStateGuard
      isLoading={isLoading}
      isError={isError}
      error={error}
      hasData={data !== undefined}
      loadingLabel={t('Aggregating alerts…')}
      title={t('Unable to load alert summary')}
      onRetry={onRetry}
    >
      <div tabIndex={0} className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
        <table className="card-table w-full text-left text-xs">
          <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
            <tr>
              <th className="px-4 py-2.5">{t('Target')}</th>
              <th className="px-4 py-2.5">{t('Total')}</th>
              <th className="px-4 py-2.5">HARD</th>
              <th className="px-4 py-2.5">SOFT</th>
              <th className="px-4 py-2.5">{t('Severity Breakdown')}</th>
              <th className="px-4 py-2.5">{t('Last Alert')}</th>
            </tr>
          </thead>
          <tbody className="font-mono tabular-nums">
            {data?.items.length === 0 ? (
              <tr>
                <td colSpan={6} className="py-10 text-center font-sans text-slate-600 dark:text-slate-400">
                  {t('No alerts recorded in this window.')}
                </td>
              </tr>
            ) : (
              data?.items.map((item) => (
                <tr
                  key={`${item.object_type}:${item.host_name}/${item.service_desc ?? ''}`}
                  className="border-b border-slate-200 dark:border-slate-800/70"
                >
                  <td data-card="title" className="px-4 py-2.5 font-semibold text-sky-700 dark:text-sky-400">
                    {item.host_name}
                    {item.service_desc ? ` / ${item.service_desc}` : ''}
                  </td>
                  <td data-label={t('Total')} className="px-4 py-2.5 font-bold">{item.total_alerts}</td>
                  <td data-label="HARD" className="px-4 py-2.5 text-rose-800 dark:text-rose-400">
                    {item.hard_alerts}
                  </td>
                  <td data-label="SOFT" className="px-4 py-2.5 text-amber-800 dark:text-amber-400">
                    {item.soft_alerts}
                  </td>
                  <td data-label={t('Severity Breakdown')} className="px-4 py-2.5">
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
                  <td data-label={t('Last Alert')} className="px-4 py-2.5 text-slate-600 dark:text-slate-400">
                    {item.last_alert_at ? formatNagiosDate(item.last_alert_at, dateFormat) : '—'}
                  </td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    </QueryStateGuard>
  );
};
