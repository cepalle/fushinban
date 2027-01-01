// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { api } from '../../../api/client';
import { queryKeys } from '../../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../../api/sse';
import { QueryStateGuard } from '../../QueryStateGuard';
import { StateBadge } from '../../StateBadge';
import { t } from '../../../i18n/i18n';

export const ProblemsWidget: React.FC<{ config: Record<string, unknown> }> = ({ config }) => {
  const limit = typeof config.limit === 'number' && config.limit > 0 ? config.limit : 8;
  const refetchInterval = useFallbackRefetchInterval(15_000);
  const q = useQuery({
    queryKey: [...queryKeys.portalProblems, limit],
    queryFn: () => api.problemsPage({ limit }),
    refetchInterval,
  });
  const items = q.data?.items ?? [];

  return (
    <QueryStateGuard
      compact
      isLoading={q.isLoading}
      isError={q.isError}
      error={q.error}
      hasData={q.data !== undefined}
      loadingLabel={t('Loading root problems…')}
      title={t('Unable to verify root problems')}
      onRetry={() => void q.refetch()}
    >
      {items.length === 0 ? (
        <div className="text-xs text-emerald-800 dark:text-emerald-400">
          {t('All clear — no open root problems.')}
        </div>
      ) : (
        <ul className="space-y-1.5 text-xs">
          {items.map((p) => (
            <li
              key={`${p.object_type}:${p.host_name}:${p.service_desc ?? ''}`}
              className="flex items-center justify-between gap-2 rounded-lg border border-slate-200 dark:border-slate-800 px-2.5 py-1.5"
            >
              <div className="min-w-0 truncate font-mono">
                <Link
                  to={`/hosts/${encodeURIComponent(p.host_name)}`}
                  className="font-semibold hover:underline"
                >
                  {p.host_name}
                </Link>
                {p.service_desc ? <span className="text-slate-600 dark:text-slate-400"> / {p.service_desc}</span> : null}
              </div>
              <StateBadge state={p.state} />
            </li>
          ))}
        </ul>
      )}
    </QueryStateGuard>
  );
};
