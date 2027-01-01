// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQuery } from '@tanstack/react-query';
import { api } from '../../../api/client';
import { queryKeys } from '../../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../../api/sse';
import { QueryStateGuard } from '../../QueryStateGuard';
import { t } from '../../../i18n/i18n';

export const CountersWidget: React.FC = () => {
  const refetchInterval = useFallbackRefetchInterval(15_000);
  const q = useQuery({
    queryKey: queryKeys.overview,
    queryFn: () => api.overview(),
    refetchInterval,
  });

  return (
    <QueryStateGuard
      compact
      isLoading={q.isLoading}
      isError={q.isError}
      error={q.error}
      hasData={q.data !== undefined}
      loadingLabel={t('Loading KPIs…')}
      title={t('Unable to load cluster KPIs')}
      onRetry={() => void q.refetch()}
    >
      {q.data && (() => {
        const o = q.data;
        const hostsUp = o.hosts_by_state.UP ?? 0;
        const servicesOk = o.services_by_state.OK ?? 0;
        const servicesWarn = o.services_by_state.WARNING ?? 0;
        return (
          <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-4 font-mono">
            <div className="rounded-xl bg-emerald-500/10 border border-emerald-500/25 p-3">
              <div className="text-[10px] uppercase text-emerald-800 dark:text-emerald-400">
                {t('Hosts UP')}
              </div>
              <div className="mt-1 text-xl font-bold">
                {hostsUp}/{o.total_hosts}
              </div>
            </div>
            <div className="rounded-xl bg-emerald-500/10 border border-emerald-500/25 p-3">
              <div className="text-[10px] uppercase text-emerald-800 dark:text-emerald-400">
                {t('Services OK')}
              </div>
              <div className="mt-1 text-xl font-bold">
                {servicesOk}/{o.total_services}
              </div>
            </div>
            <div className="rounded-xl bg-amber-500/10 border border-amber-500/25 p-3">
              <div className="text-[10px] uppercase text-amber-800 dark:text-amber-400">
                {t('Warnings')}
              </div>
              <div className="mt-1 text-xl font-bold">{servicesWarn}</div>
            </div>
            <div className="rounded-xl bg-rose-500/10 border border-rose-500/25 p-3">
              <div className="text-[10px] uppercase text-rose-800 dark:text-rose-400">
                {t('Root Problems')}
              </div>
              <div className="mt-1 text-xl font-bold">{o.root_problems}</div>
            </div>
          </div>
        );
      })()}
    </QueryStateGuard>
  );
};
