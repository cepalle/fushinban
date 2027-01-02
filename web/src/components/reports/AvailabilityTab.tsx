// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Link } from 'react-router-dom';
import { Download, History } from 'lucide-react';
import type { AvailabilityEntry, AvailabilityReport } from '../../api/types';
import { buildAvailabilityCsv, downloadCsvFile } from '../../utils/bulkActions';
import { outageHistoryPath } from '../../utils/chartGeometry';
import { QueryStateGuard } from '../QueryStateGuard';
import { DataTable } from '../DataTable';
import { InspectLink } from '../inspector/InspectLink';
import { inspectObject } from '../inspector/inspectTarget';
import { objectLabel } from '../../utils/objectLink';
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

/** Share of the time in a good, a degraded and a bad state, named apart for hosts and services. */
function stateShares({ object_type, state_percent }: AvailabilityEntry) {
  return object_type === 'host'
    ? { ok: state_percent.UP ?? 0, warning: 0, critical: state_percent.DOWN ?? 0 }
    : {
        ok: state_percent.OK ?? 0,
        warning: state_percent.WARNING ?? 0,
        critical: state_percent.CRITICAL ?? 0,
      };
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
        <DataTable
          items={data?.items ?? []}
          rowKey={(item) => `${item.object_type}:${item.host_name}/${item.service_desc ?? ''}`}
          empty={t('No monitored objects found in this window.')}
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
            {
              label: 'SLA %',
              className: 'font-semibold',
              cell: (item) => `${item.availability_percent.toFixed(2)}%`,
            },
            {
              label: t('Breakdown'),
              className: 'min-w-[140px]',
              cell: (item) => (
                <div className="flex h-2.5 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                  <div className="bg-emerald-500" style={{ width: `${stateShares(item).ok}%` }} />
                  <div className="bg-amber-500" style={{ width: `${stateShares(item).warning}%` }} />
                  <div className="bg-rose-500" style={{ width: `${stateShares(item).critical}%` }} />
                  <div
                    className="bg-sky-400"
                    style={{ width: `${item.scheduled_downtime_percent}%` }}
                  />
                </div>
              ),
            },
            {
              label: 'OK / UP',
              className: 'text-emerald-800 dark:text-emerald-400',
              cell: (item) => `${stateShares(item).ok.toFixed(2)}%`,
            },
            {
              label: 'WARN',
              className: 'text-amber-800 dark:text-amber-400',
              cell: (item) => `${stateShares(item).warning.toFixed(2)}%`,
            },
            {
              label: 'CRIT / DOWN',
              className: 'text-rose-800 dark:text-rose-400',
              cell: (item) => `${stateShares(item).critical.toFixed(2)}%`,
            },
            {
              label: t('Downtime'),
              className: 'text-sky-700 dark:text-sky-400',
              cell: (item) => `${item.scheduled_downtime_percent.toFixed(2)}%`,
            },
            {
              label: t('Indeterminate'),
              className: 'text-slate-600 dark:text-slate-400',
              cell: (item) => `${item.indeterminate_percent.toFixed(2)}%`,
            },
            {
              label: t('Outages'),
              cell: (item) => (
                <Link
                  to={outageHistoryPath({
                    host: item.host_name,
                    service: item.service_desc,
                    from: data?.from,
                    to: data?.to,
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
    </QueryStateGuard>
  </div>
);
