// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQuery } from '@tanstack/react-query';
import { enterpriseApi } from '../../../api/enterprise';
import { queryKeys } from '../../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../../api/sse';
import { QueryStateGuard } from '../../QueryStateGuard';
import { t } from '../../../i18n/i18n';

export const SLASummaryWidget: React.FC<{ config: Record<string, unknown> }> = ({ config }) => {
  const win = typeof config.window === 'string' ? config.window : '';
  const refetchInterval = useFallbackRefetchInterval(60_000);
  const q = useQuery({
    queryKey: [...queryKeys.portalSla, win],
    queryFn: () => enterpriseApi.slaCompliance({ window: win || undefined }),
    refetchInterval,
  });

  return (
    <QueryStateGuard
      compact
      isLoading={q.isLoading}
      isError={q.isError}
      error={q.error}
      hasData={q.data !== undefined}
      loadingLabel={t('Evaluating SLAs…')}
      title={t('Unable to load SLA summary')}
      onRetry={() => void q.refetch()}
    >
      {q.data && (
        <div className="space-y-2.5 text-xs">
          <div className="grid grid-cols-3 gap-2 font-mono text-center">
            <div className="rounded-lg bg-emerald-500/10 py-1.5 text-emerald-800 dark:text-emerald-400">
              <div className="font-bold">{q.data.summary.met}</div>
              <div className="text-[10px]">{t('Met')}</div>
            </div>
            <div className="rounded-lg bg-amber-500/10 py-1.5 text-amber-800 dark:text-amber-400">
              <div className="font-bold">{q.data.summary.warning}</div>
              <div className="text-[10px]">{t('At Risk')}</div>
            </div>
            <div className="rounded-lg bg-rose-500/10 py-1.5 text-rose-800 dark:text-rose-400">
              <div className="font-bold">{q.data.summary.breached}</div>
              <div className="text-[10px]">{t('Breached')}</div>
            </div>
          </div>
          {q.data.items.slice(0, 4).map((it) => (
            <div
              key={`${it.host_name}:${it.service_desc ?? ''}`}
              className="flex items-center justify-between font-mono"
            >
              <span className="truncate">
                {it.host_name}
                {it.service_desc ? ` / ${it.service_desc}` : ''}
              </span>
              <span className={it.status === 'breached' ? 'text-rose-800 dark:text-rose-400 font-bold' : 'text-emerald-800 dark:text-emerald-400'}>
                {it.actual_pct.toFixed(2)}% / {it.target_pct.toFixed(2)}%
              </span>
            </div>
          ))}
        </div>
      )}
    </QueryStateGuard>
  );
};
