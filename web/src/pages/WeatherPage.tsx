// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Clock, Cloud, CloudLightning, CloudSun, RefreshCw, Sun } from 'lucide-react';
import { enterpriseApi, type WeatherGroupBy, type WeatherTile } from '../api/enterprise';
import { queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { assertNever } from '../utils/assertNever';
import { type Message, msg, t } from '../i18n/i18n';

const WEATHER_GROUP_VALUES = [
  'realm',
  'hostgroup',
  'servicegroup',
  'business_impact',
] as const satisfies readonly WeatherGroupBy[];

const WEATHER_FILTER_SCHEMA = {
  groupBy: {
    kind: 'enum',
    param: 'group_by',
    values: WEATHER_GROUP_VALUES,
    defaultValue: 'realm',
  },
  realm: { kind: 'string' },
} as const satisfies UrlFilterSchema;

const GROUP_OPTIONS: ReadonlyArray<{ value: WeatherGroupBy; label: Message }> = [
  { value: 'realm', label: msg('By Realm (Multi-Site)') },
  { value: 'hostgroup', label: msg('By Host Group') },
  { value: 'servicegroup', label: msg('By Service Group') },
  { value: 'business_impact', label: msg('By Business Impact') },
];

function isWeatherGroupBy(value: string): value is WeatherGroupBy {
  return (
    value === 'realm' ||
    value === 'hostgroup' ||
    value === 'servicegroup' ||
    value === 'business_impact'
  );
}

function weatherMeta(weather: WeatherTile['weather']) {
  switch (weather) {
    case 'storm':
      return {
        label: t('Storm'),
        icon: CloudLightning,
        border: 'border-rose-500/40 bg-rose-500/10',
        iconColor: 'text-rose-800 dark:text-rose-400',
        bar: 'bg-rose-500',
      };
    case 'cloudy':
      return {
        label: t('Overcast'),
        icon: Cloud,
        border: 'border-violet-500/40 bg-violet-500/10',
        iconColor: 'text-violet-700 dark:text-violet-400',
        bar: 'bg-violet-500',
      };
    case 'partly_cloudy':
      return {
        label: t('Partly Cloudy'),
        icon: CloudSun,
        border: 'border-amber-500/40 bg-amber-500/10',
        iconColor: 'text-amber-800 dark:text-amber-400',
        bar: 'bg-amber-500',
      };
    case 'pending':
      return {
        label: t('Pending'),
        icon: Clock,
        border: 'border-slate-400/40 bg-slate-500/10',
        iconColor: 'text-slate-600 dark:text-slate-400',
        bar: 'bg-slate-400',
      };
    case 'sun':
      return {
        label: t('Clear'),
        icon: Sun,
        border: 'border-emerald-500/40 bg-emerald-500/10',
        iconColor: 'text-emerald-800 dark:text-emerald-400',
        bar: 'bg-emerald-500',
      };
    default:
      return assertNever(weather, 'WeatherTile.weather');
  }
}

function tileTargetLink(tile: WeatherTile): string {
  switch (tile.group_by) {
    case 'realm':
      return `/hosts?realm=${encodeURIComponent(tile.key)}`;
    case 'hostgroup':
      return `/hosts?hostgroup=${encodeURIComponent(tile.key)}`;
    case 'servicegroup':
      return `/services?servicegroup=${encodeURIComponent(tile.key)}`;
    case 'business_impact':
      return '/problems';
    default:
      return assertNever(tile.group_by, 'WeatherTile.group_by');
  }
}

export const WeatherPage: React.FC = () => {
  const { filters, setFilter } = useUrlSyncedFilters(WEATHER_FILTER_SCHEMA);
  const { groupBy } = filters;
  const realmFilter = filters.realm.trim().toLowerCase();
  const refetchInterval = useFallbackRefetchInterval(15_000);

  const query = useQuery({
    queryKey: [...queryKeys.weather, groupBy],
    queryFn: () => enterpriseApi.weather(groupBy),
    refetchInterval,
  });

  const allTiles = query.data?.tiles ?? [];
  const tiles = realmFilter && groupBy === 'realm'
    ? allTiles.filter((t) => t.key.toLowerCase() === realmFilter)
    : allTiles;

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="inline-flex items-center gap-2 text-2xl font-bold tracking-tight">
            <CloudSun className="h-6 w-6 text-sky-500" aria-hidden="true" />
            {t('Service Weather')}
          </h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('At-a-glance health weather across realms, host groups, service groups, and business impact tiers.')}
          </p>
        </div>
        <div className="flex items-center gap-2">
          <select
            aria-label={t('Group weather tiles by')}
            value={groupBy}
            onChange={(e) => {
              if (isWeatherGroupBy(e.target.value)) {
                setFilter('groupBy', e.target.value);
              }
            }}
            className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-1.5 text-xs"
          >
            {GROUP_OPTIONS.map((opt) => (
              <option key={opt.value} value={opt.value}>
                {t(opt.label)}
              </option>
            ))}
          </select>
          <button
            type="button"
            onClick={() => void query.refetch()}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />
            {t('Refresh')}
          </button>
        </div>
      </div>

      <QueryStateGuard
        isLoading={query.isLoading}
        isError={query.isError}
        error={query.error}
        hasData={Boolean(query.data)}
        loadingLabel={t('Loading service weather…')}
        title={t('Unable to load service weather')}
        onRetry={() => void query.refetch()}
      >
        {tiles.length === 0 ? (
          <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-10 text-center text-sm text-slate-600 dark:text-slate-400">
            {t('No monitored objects found for this grouping.')}
          </div>
        ) : (
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-3">
            {tiles.map((tile) => {
              const meta = weatherMeta(tile.weather);
              const Icon = meta.icon;
              const pendingTotal = (tile.hosts_pending ?? 0) + (tile.services_pending ?? 0);
              const handledTotal = tile.handled_problems ?? 0;
              return (
                <Link
                  key={`${tile.group_by}:${tile.key}`}
                  to={tileTargetLink(tile)}
                  className={`block rounded-2xl border p-5 transition-transform hover:-translate-y-0.5 ${meta.border}`}
                >
                  <div className="flex items-start justify-between gap-3">
                    <div className="min-w-0">
                      <div className="text-[11px] font-mono uppercase tracking-wide text-slate-600 dark:text-slate-400">
                        {meta.label} · {tile.worst_state}
                      </div>
                      <h2 className="mt-1 truncate text-lg font-bold">{tile.key}</h2>
                    </div>
                    <Icon className={`h-9 w-9 shrink-0 ${meta.iconColor}`} aria-hidden="true" />
                  </div>

                  <div className="mt-4">
                    <div className="flex items-center justify-between text-xs font-mono">
                      <span>{t('Health')}</span>
                      <span className="font-semibold tabular-nums">{tile.health_pct.toFixed(1)}%</span>
                    </div>
                    <div className="mt-1.5 h-2 overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                      <div
                        className={`h-full rounded-full ${meta.bar}`}
                        style={{ width: `${Math.max(0, Math.min(100, tile.health_pct))}%` }}
                      />
                    </div>
                  </div>

                  <div className="mt-4 grid grid-cols-3 gap-2 text-center text-[11px] font-mono">
                    <div className="rounded-lg bg-white/60 dark:bg-slate-950/40 px-2 py-1.5">
                      <div className="font-bold text-slate-900 dark:text-slate-100">
                        {tile.hosts_up}/{tile.hosts_total}
                      </div>
                      <div className="text-slate-600 dark:text-slate-400">{t('Hosts UP')}</div>
                    </div>
                    <div className="rounded-lg bg-white/60 dark:bg-slate-950/40 px-2 py-1.5">
                      <div className="font-bold text-slate-900 dark:text-slate-100">
                        {tile.services_ok}/{tile.services_total}
                      </div>
                      <div className="text-slate-600 dark:text-slate-400">{t('Services OK')}</div>
                    </div>
                    <div className="rounded-lg bg-white/60 dark:bg-slate-950/40 px-2 py-1.5">
                      <div className="font-bold text-rose-800 dark:text-rose-400">
                        {tile.root_problems}
                      </div>
                      <div className="text-slate-600 dark:text-slate-400">{t('Root Causes')}</div>
                    </div>
                  </div>

                  {(pendingTotal > 0 || handledTotal > 0 || tile.acknowledged > 0 || tile.in_downtime > 0) && (
                    <div className="mt-3 flex flex-wrap gap-1.5 text-[10px] font-mono">
                      {pendingTotal > 0 && (
                        <span className="rounded bg-slate-500/15 px-1.5 py-0.5 text-slate-600 dark:text-slate-300">
                          PENDING: {pendingTotal}
                        </span>
                      )}
                      {tile.acknowledged > 0 && (
                        <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 text-emerald-800 dark:text-emerald-400">
                          ACK: {tile.acknowledged}
                        </span>
                      )}
                      {tile.in_downtime > 0 && (
                        <span className="rounded bg-sky-500/15 px-1.5 py-0.5 text-sky-800 dark:text-sky-400">
                          DT: {tile.in_downtime}
                        </span>
                      )}
                      {handledTotal > 0 && tile.weather === 'partly_cloudy' && (
                        <span className="rounded bg-amber-500/15 px-1.5 py-0.5 text-amber-800 dark:text-amber-400">
                          {t('Handled ({count})', { count: handledTotal })}
                        </span>
                      )}
                    </div>
                  )}
                </Link>
              );
            })}
          </div>
        )}
      </QueryStateGuard>
    </div>
  );
};
