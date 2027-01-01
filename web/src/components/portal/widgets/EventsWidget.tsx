// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQuery } from '@tanstack/react-query';
import { enterpriseApi } from '../../../api/enterprise';
import { queryKeys } from '../../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../../api/sse';
import { QueryStateGuard } from '../../QueryStateGuard';
import { StateBadge } from '../../StateBadge';
import { t } from '../../../i18n/i18n';

export const EventsWidget: React.FC<{ config: Record<string, unknown> }> = ({ config }) => {
  const limit = typeof config.limit === 'number' && config.limit > 0 ? config.limit : 10;
  const unhandled = Boolean(config.unhandled);
  const kind = typeof config.kind === 'string' ? config.kind : undefined;
  const refetchInterval = useFallbackRefetchInterval(15_000);
  const q = useQuery({
    queryKey: [...queryKeys.portalEvents, limit, unhandled, kind ?? ''],
    queryFn: () =>
      enterpriseApi.events({ limit, unhandled: unhandled || undefined, kind: kind || undefined }),
    refetchInterval,
  });
  const events = q.data?.events ?? [];

  return (
    <QueryStateGuard
      compact
      isLoading={q.isLoading}
      isError={q.isError}
      error={q.error}
      hasData={q.data !== undefined}
      loadingLabel={t('Loading events…')}
      title={t('Unable to load recent events')}
      onRetry={() => void q.refetch()}
    >
      {events.length === 0 ? (
        <div className="text-xs text-slate-600 dark:text-slate-400">{t('No recent events.')}</div>
      ) : (
        <ul className="space-y-1.5 text-xs">
          {events.slice(0, limit).map((ev) => (
            <li
              key={ev.id}
              className="flex items-center justify-between gap-2 border-b border-slate-100 dark:border-slate-800/70 pb-1 last:border-0"
            >
              <div className="min-w-0 truncate font-mono">
                <span className="font-semibold">{ev.host_name}</span>
                {ev.service_desc ? <span className="text-slate-600 dark:text-slate-400">/{ev.service_desc}</span> : null}
                <span className="ml-2 font-sans text-slate-600 dark:text-slate-400">{ev.message}</span>
              </div>
              <StateBadge state={ev.state} />
            </li>
          ))}
        </ul>
      )}
    </QueryStateGuard>
  );
};
