// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQuery } from '@tanstack/react-query';
import { enterpriseApi, type SLAComplianceStatus } from '../../../api/enterprise';
import { queryKeys } from '../../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../../api/sse';
import { type Message, msg, t } from '../../../i18n/i18n';
import { formatHealth } from '../../../utils/numberFormat';
import { objectLabel } from '../../../utils/objectLink';
import { InspectLink } from '../../inspector/InspectLink';
import { inspectObject } from '../../inspector/inspectTarget';
import { QueryStateGuard } from '../../QueryStateGuard';
import { slaConfig } from '../portalWidgets';
import { resolveWidgetRefetch, type WidgetProps } from './widgetProps';

/** The worst first, which is also the order of the figures. */
const STATUSES: readonly SLAComplianceStatus[] = ['breached', 'warning', 'met'];

const STATUS_VIEWS: Readonly<Record<SLAComplianceStatus, { readonly label: Message; readonly text: string }>> = {
  breached: { label: msg('Breached'), text: 'text-rose-800 dark:text-rose-400' },
  warning: { label: msg('At Risk'), text: 'text-amber-800 dark:text-amber-400' },
  met: { label: msg('Met'), text: 'text-emerald-800 dark:text-emerald-400' },
};

/** Service levels: how many hold, and those that do not by name. */
export const SLASummaryWidget: React.FC<WidgetProps> = ({
  config,
  refetchInterval: refreshOverride,
  paused = false,
}) => {
  const { window: period, limit } = slaConfig(config);
  const fallbackInterval = useFallbackRefetchInterval(60_000);
  const query = useQuery({
    queryKey: [...queryKeys.portalSla, period],
    queryFn: () => enterpriseApi.slaCompliance({ window: period || undefined }),
    refetchInterval: resolveWidgetRefetch(refreshOverride, fallbackInterval),
    refetchOnWindowFocus: !paused,
    refetchOnReconnect: !paused,
  });
  const { data } = query;
  const items = STATUSES.flatMap((status) => (data?.items ?? []).filter((item) => item.status === status)).slice(0, limit);

  return (
    <QueryStateGuard
      compact
      isLoading={query.isLoading}
      isError={query.isError}
      error={query.error}
      hasData={data !== undefined}
      loadingLabel={t('Evaluating SLAs…')}
      title={t('Unable to load SLA summary')}
      onRetry={() => void query.refetch()}
    >
      {data && (
        <>
          <div className="grid grid-cols-3 gap-2">
            {STATUSES.map((status) => (
              <div key={status}>
                <div className={`text-2xl font-bold leading-none tabular-nums ${data.summary[status] > 0 ? STATUS_VIEWS[status].text : ''}`}>
                  {data.summary[status]}
                </div>
                <div className="mt-1 text-[11px] text-slate-600 dark:text-slate-400">{t(STATUS_VIEWS[status].label)}</div>
              </div>
            ))}
          </div>
          <ul className="-mx-2">
            {items.map((item) => (
              <li key={`${item.host_name}:${item.service_desc ?? ''}`}>
                <InspectLink
                  target={inspectObject(item.host_name, item.service_desc)}
                  className="group flex items-center justify-between gap-3 rounded-lg px-2 py-1 text-xs hover:bg-slate-100 dark:hover:bg-slate-800/70"
                >
                  <span className="truncate font-mono text-sky-700 group-hover:underline dark:text-sky-400">
                    {objectLabel(item.host_name, item.service_desc)}
                  </span>
                  <span className={`shrink-0 font-semibold tabular-nums ${STATUS_VIEWS[item.status].text}`}>
                    {t(STATUS_VIEWS[item.status].label)} · {formatHealth(item.actual_pct)} / {formatHealth(item.target_pct)}
                  </span>
                </InspectLink>
              </li>
            ))}
          </ul>
        </>
      )}
    </QueryStateGuard>
  );
};
