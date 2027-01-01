// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQuery } from '@tanstack/react-query';
import { enterpriseApi } from '../../../api/enterprise';
import { queryKeys } from '../../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../../api/sse';
import { QueryStateGuard } from '../../QueryStateGuard';
import { parseWeatherGroupBy } from '../portalWidgets';
import { t } from '../../../i18n/i18n';

export const WeatherWidget: React.FC<{ config: Record<string, unknown> }> = ({ config }) => {
  const groupBy = parseWeatherGroupBy(config.group_by);
  const refetchInterval = useFallbackRefetchInterval(20_000);
  const q = useQuery({
    queryKey: [...queryKeys.portalWeather, groupBy],
    queryFn: () => enterpriseApi.weather(groupBy),
    refetchInterval,
  });
  const tiles = q.data?.tiles ?? [];

  return (
    <QueryStateGuard
      compact
      isLoading={q.isLoading}
      isError={q.isError}
      error={q.error}
      hasData={q.data !== undefined}
      loadingLabel={t('Loading weather…')}
      title={t('Unable to load service weather')}
      onRetry={() => void q.refetch()}
    >
      {tiles.length === 0 ? (
        <div className="text-xs text-slate-600 dark:text-slate-400">{t('No tiles available.')}</div>
      ) : (
        <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
          {tiles.slice(0, 6).map((tile) => (
            <div
              key={tile.key}
              className="flex items-center justify-between rounded-xl border border-slate-200 dark:border-slate-800 px-3 py-2 text-xs"
            >
              <div className="min-w-0">
                <div className="truncate font-semibold">{tile.key}</div>
                <div className="font-mono text-[10px] uppercase text-slate-600 dark:text-slate-400">
                  {t('{weather} · {count} root', { weather: tile.weather.replace('_', ' '), count: tile.root_problems })}
                </div>
              </div>
              <span className="font-mono font-bold tabular-nums">{tile.health_pct.toFixed(0)}%</span>
            </div>
          ))}
        </div>
      )}
    </QueryStateGuard>
  );
};
