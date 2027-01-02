// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQuery } from '@tanstack/react-query';
import { Flame } from 'lucide-react';
import { enterpriseApi, type SLAComplianceStatus } from '../../../api/enterprise';
import { queryKeys } from '../../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../../api/sse';
import { type Message, msg, show, t } from '../../../i18n/i18n';
import { formatNagiosDate, useDateFormat } from '../../../utils/dateFormat';
import { formatHealth } from '../../../utils/numberFormat';
import { objectLabel } from '../../../utils/objectLink';
import { InspectLink } from '../../inspector/InspectLink';
import { inspectObject } from '../../inspector/inspectTarget';
import { QueryStateGuard } from '../../QueryStateGuard';
import {
  burnRateSeverityMeta,
  countBurnRateStatuses,
  formatExhaustionForecast,
  isBurnRateAtRisk,
  sortByWorstBurn,
  worstBurnRate,
} from '../../reports/sloBurnRatePure';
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
  const [dateFormat] = useDateFormat();
  const fallbackInterval = useFallbackRefetchInterval(60_000);
  const query = useQuery({
    queryKey: [...queryKeys.portalSla, period],
    queryFn: () => enterpriseApi.slaCompliance({ window: period || undefined }),
    refetchInterval: resolveWidgetRefetch(refreshOverride, fallbackInterval),
    refetchOnWindowFocus: !paused,
    refetchOnReconnect: !paused,
  });
  const { data } = query;
  const sortedItems = sortByWorstBurn(data?.items ?? []);
  const burnCounts = countBurnRateStatuses(sortedItems);
  const items = sortedItems.slice(0, limit);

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
          {burnCounts.atRisk > 0 && (
            <div
              data-testid="sla-widget-burn-banner"
              className={`mt-2 flex items-center gap-1.5 rounded-lg border px-2 py-1 text-[11px] font-semibold ${
                burnCounts.exhausted > 0 || burnCounts.fastBurn > 0
                  ? 'border-rose-500/35 bg-rose-500/10 text-rose-800 dark:text-rose-400'
                  : 'border-amber-500/35 bg-amber-500/10 text-amber-800 dark:text-amber-400'
              }`}
            >
              <Flame className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              <span>
                {burnCounts.atRisk === 1
                  ? t('{count} burning/exhausted SLO', { count: burnCounts.atRisk })
                  : t('{count} burning/exhausted SLOs', { count: burnCounts.atRisk })}
              </span>
            </div>
          )}
          <ul className="-mx-2 mt-2">
            {items.map((item) => {
              const br = item.burn_rate;
              const burningMeta = br && isBurnRateAtRisk(br) ? burnRateSeverityMeta(br.status) : null;
              const isIdleExhausted = br?.status === 'exhausted' && worstBurnRate(br) <= 0;
              const forecast = burningMeta && br ? formatExhaustionForecast(br) : null;
              const formattedEta =
                burningMeta && br?.estimated_exhaustion_at
                  ? formatNagiosDate(br.estimated_exhaustion_at, dateFormat)
                  : '—';
              const etaTooltip =
                formattedEta !== '—'
                  ? t('Estimated exhaustion: {timestamp}', { timestamp: formattedEta })
                  : undefined;

              return (
                <li key={`${item.host_name}:${item.service_desc ?? ''}`}>
                  <InspectLink
                    target={inspectObject(item.host_name, item.service_desc)}
                    className="group flex flex-col gap-0.5 rounded-lg px-2 py-1 text-xs hover:bg-slate-100 dark:hover:bg-slate-800/70"
                  >
                    <div className="flex items-center justify-between gap-3">
                      <span className="truncate font-mono text-sky-700 group-hover:underline dark:text-sky-400">
                        {objectLabel(item.host_name, item.service_desc)}
                      </span>
                      <span className={`shrink-0 font-semibold tabular-nums ${STATUS_VIEWS[item.status].text}`}>
                        {t(STATUS_VIEWS[item.status].label)} · {formatHealth(item.actual_pct)} / {formatHealth(item.target_pct)}
                      </span>
                    </div>
                    {burningMeta && br && (
                      <div className="flex flex-wrap items-center justify-between gap-2 text-[10px]">
                        <span
                          data-burn-status={br.status}
                          title={
                            isIdleExhausted
                              ? t('Budget Exhausted (no active burn)')
                              : t(burningMeta.label)
                          }
                          className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.2 font-mono font-semibold uppercase ${burningMeta.badgeClass}`}
                        >
                          {!isIdleExhausted && (
                            <Flame className="h-2.5 w-2.5 shrink-0" aria-hidden="true" />
                          )}
                          {t(burningMeta.shortLabel)}
                        </span>
                        {forecast && (
                          <span
                            className={`font-mono tabular-nums ${burningMeta.textClass}`}
                            title={etaTooltip}
                          >
                            {show(forecast)}
                          </span>
                        )}
                      </div>
                    )}
                  </InspectLink>
                </li>
              );
            })}
          </ul>
        </>
      )}
    </QueryStateGuard>
  );
};
