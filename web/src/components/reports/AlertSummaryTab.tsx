// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { AlertSummaryReport } from '../../api/types';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { QueryStateGuard } from '../QueryStateGuard';
import { DataTable } from '../DataTable';
import { InspectLink } from '../inspector/InspectLink';
import { inspectObject } from '../inspector/inspectTarget';
import { objectLabel } from '../../utils/objectLink';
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
        <DataTable
          items={data?.items ?? []}
          rowKey={(item) => `${item.object_type}:${item.host_name}/${item.service_desc ?? ''}`}
          empty={t('No alerts recorded in this window.')}
          rowClassName="font-mono tabular-nums"
          columns={[
            {
              label: t('Target'),
              card: 'title',
              cell: (item) => (
                <InspectLink
                  target={inspectObject(item.host_name, item.service_desc)}
                  className="font-semibold text-sky-700 hover:underline dark:text-sky-400"
                >
                  {objectLabel(item.host_name, item.service_desc)}
                </InspectLink>
              ),
            },
            { label: t('Total'), className: 'font-bold', cell: (item) => item.total_alerts },
            {
              label: 'HARD',
              className: 'text-rose-800 dark:text-rose-400',
              cell: (item) => item.hard_alerts,
            },
            {
              label: 'SOFT',
              className: 'text-amber-800 dark:text-amber-400',
              cell: (item) => item.soft_alerts,
            },
            {
              label: t('Severity Breakdown'),
              cell: (item) => (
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
              ),
            },
            {
              label: t('Last Alert'),
              className: 'text-slate-600 dark:text-slate-400',
              cell: (item) => item.last_alert_at ? formatNagiosDate(item.last_alert_at, dateFormat) : '—',
            },
          ]}
        />
      </div>
    </QueryStateGuard>
  );
};
