// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import {
  Clock,
  Cloud,
  CloudLightning,
  CloudSun,
  PanelRightOpen,
  RefreshCw,
  Search,
  Sun,
} from 'lucide-react';
import { enterpriseApi, type WeatherGroupBy, type WeatherTile } from '../api/enterprise';
import { queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { SegmentedControl } from '../components/SegmentedControl';
import { WallModeButton } from '../components/WallModeButton';
import { InspectLink } from '../components/inspector/InspectLink';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { explorePath, narrowSelection } from '../explore/selection';
import { assertNever } from '../utils/assertNever';
import {
  WEATHER_DENSITY_STORAGE_KEY,
  WEATHER_FILTER_VALUES,
  WEATHER_SORT_VALUES,
  countWeatherKinds,
  filterAndSortWeatherTiles,
  formatWeatherTileTitle,
  isWeatherDensity,
  isWeatherSortKey,
  type WeatherDensity,
  type WeatherKind,
  type WeatherSortKey,
} from '../utils/weatherView';
import { type Message, msg, show, t } from '../i18n/i18n';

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
  q: { kind: 'string' },
  weather: { kind: 'enum', values: WEATHER_FILTER_VALUES, defaultValue: '' },
  problemsOnly: { kind: 'boolean', param: 'problems' },
  sort: { kind: 'enum', values: WEATHER_SORT_VALUES, defaultValue: 'worst' },
} as const satisfies UrlFilterSchema;

const GROUP_OPTIONS: ReadonlyArray<{ value: WeatherGroupBy; label: Message }> = [
  { value: 'realm', label: msg('By Realm (Multi-Site)') },
  { value: 'hostgroup', label: msg('By Host Group') },
  { value: 'servicegroup', label: msg('By Service Group') },
  { value: 'business_impact', label: msg('By Business Impact') },
];

const SORT_OPTIONS: ReadonlyArray<{ value: WeatherSortKey; label: Message }> = [
  { value: 'worst', label: msg('Worst first') },
  { value: 'root_causes', label: msg('Root causes') },
  { value: 'health', label: msg('Health %') },
  { value: 'name', label: msg('Name') },
];

function isWeatherGroupBy(value: string): value is WeatherGroupBy {
  return (
    value === 'realm' ||
    value === 'hostgroup' ||
    value === 'servicegroup' ||
    value === 'business_impact'
  );
}

function readStoredDensity(): WeatherDensity {
  try {
    const raw = localStorage.getItem(WEATHER_DENSITY_STORAGE_KEY);
    return isWeatherDensity(raw) ? raw : 'comfortable';
  } catch {
    return 'comfortable';
  }
}

function weatherMeta(weather: WeatherTile['weather']) {
  switch (weather) {
    case 'storm':
      return {
        label: t('Storm'),
        icon: CloudLightning,
        border: 'border-rose-500/40 bg-rose-500/10',
        pillActive: 'border-rose-500 bg-rose-500/20 text-rose-900 dark:text-rose-200',
        pillIdle: 'border-rose-500/30 bg-rose-500/5 text-rose-800 dark:text-rose-300 hover:bg-rose-500/15',
        iconColor: 'text-rose-800 dark:text-rose-400',
        bar: 'bg-rose-500',
      };
    case 'cloudy':
      return {
        label: t('Overcast'),
        icon: Cloud,
        border: 'border-violet-500/40 bg-violet-500/10',
        pillActive: 'border-violet-500 bg-violet-500/20 text-violet-900 dark:text-violet-200',
        pillIdle: 'border-violet-500/30 bg-violet-500/5 text-violet-800 dark:text-violet-300 hover:bg-violet-500/15',
        iconColor: 'text-violet-700 dark:text-violet-400',
        bar: 'bg-violet-500',
      };
    case 'partly_cloudy':
      return {
        label: t('Partly Cloudy'),
        icon: CloudSun,
        border: 'border-amber-500/40 bg-amber-500/10',
        pillActive: 'border-amber-500 bg-amber-500/20 text-amber-900 dark:text-amber-200',
        pillIdle: 'border-amber-500/30 bg-amber-500/5 text-amber-800 dark:text-amber-300 hover:bg-amber-500/15',
        iconColor: 'text-amber-800 dark:text-amber-400',
        bar: 'bg-amber-500',
      };
    case 'pending':
      return {
        label: t('Pending'),
        icon: Clock,
        border: 'border-slate-400/40 bg-slate-500/10',
        pillActive: 'border-slate-500 bg-slate-500/20 text-slate-900 dark:text-slate-100',
        pillIdle: 'border-slate-400/30 bg-slate-500/5 text-slate-700 dark:text-slate-300 hover:bg-slate-500/15',
        iconColor: 'text-slate-600 dark:text-slate-400',
        bar: 'bg-slate-400',
      };
    case 'sun':
      return {
        label: t('Clear'),
        icon: Sun,
        border: 'border-emerald-500/40 bg-emerald-500/10',
        pillActive: 'border-emerald-500 bg-emerald-500/20 text-emerald-900 dark:text-emerald-200',
        pillIdle: 'border-emerald-500/30 bg-emerald-500/5 text-emerald-800 dark:text-emerald-300 hover:bg-emerald-500/15',
        iconColor: 'text-emerald-800 dark:text-emerald-400',
        bar: 'bg-emerald-500',
      };
    default:
      return assertNever(weather, 'WeatherTile.weather');
  }
}

export const WeatherPage: React.FC = () => {
  const { filters, setFilter, setFilters } = useUrlSyncedFilters(WEATHER_FILTER_SCHEMA);
  const { groupBy, q, weather, problemsOnly, sort } = filters;
  const realmFilter = filters.realm.trim().toLowerCase();
  const [density, setDensityState] = useState<WeatherDensity>(readStoredDensity);
  const refetchInterval = useFallbackRefetchInterval(15_000);

  const setDensity = (next: WeatherDensity) => {
    setDensityState(next);
    try {
      localStorage.setItem(WEATHER_DENSITY_STORAGE_KEY, next);
    } catch {
      // ignore storage quota errors
    }
  };

  const query = useQuery({
    queryKey: [...queryKeys.weather, groupBy],
    queryFn: () => enterpriseApi.weather(groupBy),
    refetchInterval,
  });

  const allTiles = useMemo(() => query.data?.tiles ?? [], [query.data?.tiles]);
  const realmScopedTiles = useMemo(
    () =>
      realmFilter && groupBy === 'realm'
        ? allTiles.filter((tile) => tile.key.toLowerCase() === realmFilter)
        : allTiles,
    [allTiles, realmFilter, groupBy],
  );
  const weatherCounts = useMemo(() => countWeatherKinds(realmScopedTiles), [realmScopedTiles]);
  const tiles = useMemo(
    () =>
      filterAndSortWeatherTiles(allTiles, {
        groupBy,
        realm: filters.realm,
        q,
        weatherFilter: weather,
        problemsOnly,
        sort,
      }),
    [allTiles, groupBy, filters.realm, q, weather, problemsOnly, sort],
  );

  const summaryKinds: readonly WeatherKind[] =
    weatherCounts.pending > 0 || weather === 'pending'
      ? ['storm', 'cloudy', 'partly_cloudy', 'pending', 'sun']
      : ['storm', 'cloudy', 'partly_cloudy', 'sun'];

  const hasLocalFilters = Boolean(q.trim() || weather || problemsOnly);
  const compact = density === 'compact';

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
        <div className="flex flex-wrap items-center gap-2">
          <select
            aria-label={t('Group weather tiles by')}
            value={groupBy}
            onChange={(e) => {
              if (isWeatherGroupBy(e.target.value)) {
                setFilter('groupBy', e.target.value);
              }
            }}
            className="h-8 rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 text-xs"
          >
            {GROUP_OPTIONS.map((opt) => (
              <option key={opt.value} value={opt.value}>
                {t(opt.label)}
              </option>
            ))}
          </select>
          <WallModeButton />
          <button
            type="button"
            onClick={() => void query.refetch()}
            className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />
            {t('Refresh')}
          </button>
        </div>
      </div>

      {/* Weather Summary Strip + NOC Filter Toolbar */}
      <div className="space-y-3 rounded-xl border border-slate-200 bg-white p-3 dark:border-slate-800 dark:bg-slate-900/70">
        <div
          role="group"
          aria-label={t('Filter weather tiles by condition')}
          className="flex flex-wrap items-center gap-2"
        >
          {summaryKinds.map((kind) => {
            const meta = weatherMeta(kind);
            const Icon = meta.icon;
            const active = weather === kind;
            return (
              <button
                key={kind}
                type="button"
                aria-pressed={active}
                onClick={() => setFilter('weather', active ? '' : kind)}
                className={`inline-flex items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium transition-colors ${
                  active ? meta.pillActive : meta.pillIdle
                }`}
              >
                <Icon className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                <span className="font-mono font-bold tabular-nums">{weatherCounts[kind]}</span>
                <span>{meta.label}</span>
              </button>
            );
          })}
          {hasLocalFilters && (
            <button
              type="button"
              onClick={() => setFilters({ q: '', weather: '', problemsOnly: false })}
              className="ml-auto text-xs font-medium text-sky-700 hover:underline dark:text-sky-400"
            >
              {t('Clear filters')}
            </button>
          )}
        </div>

        <div className="flex flex-wrap items-center justify-between gap-2.5">
          <div className="flex flex-wrap items-center gap-2">
            <div className="relative w-full sm:w-56">
              <Search className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
              <input
                type="search"
                aria-label={t('Filter weather tiles')}
                value={q}
                onChange={(e) => setFilter('q', e.target.value)}
                placeholder={t('Filter by name…')}
                className="h-8 w-full rounded-lg border border-slate-300 bg-slate-50 pl-8 pr-3 text-xs focus:border-sky-500 focus:outline-none dark:border-slate-700 dark:bg-slate-950"
              />
            </div>

            <button
              type="button"
              aria-pressed={problemsOnly}
              onClick={() => setFilter('problemsOnly', !problemsOnly)}
              className={`h-8 rounded-lg border px-3 text-xs font-medium transition-colors ${
                problemsOnly
                  ? 'border-rose-500/50 bg-rose-500/15 text-rose-800 dark:text-rose-300'
                  : 'border-slate-300 bg-slate-50 text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-950 dark:text-slate-300 dark:hover:bg-slate-800'
              }`}
            >
              {t('Problems only')}
            </button>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <select
              aria-label={t('Sort weather tiles')}
              value={sort}
              onChange={(e) => {
                if (isWeatherSortKey(e.target.value)) {
                  setFilter('sort', e.target.value);
                }
              }}
              className="h-8 rounded-lg border border-slate-300 bg-slate-50 px-2.5 text-xs dark:border-slate-700 dark:bg-slate-950"
            >
              {SORT_OPTIONS.map((opt) => (
                <option key={opt.value} value={opt.value}>
                  {t(opt.label)}
                </option>
              ))}
            </select>

            <SegmentedControl<WeatherDensity>
              label={t('Weather tile density')}
              value={density}
              onChange={setDensity}
              segments={[
                { value: 'compact', label: t('Compact') },
                { value: 'comfortable', label: t('Comfortable') },
              ]}
            />
          </div>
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
            {realmScopedTiles.length > 0 && hasLocalFilters
              ? t('No weather tiles match the active filters.')
              : t('No monitored objects found for this grouping.')}
          </div>
        ) : (
          <div
            className={
              compact
                ? 'grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4'
                : 'grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-3'
            }
          >
            {tiles.map((tile) => {
              const meta = weatherMeta(tile.weather);
              const Icon = meta.icon;
              const pendingTotal = (tile.hosts_pending ?? 0) + (tile.services_pending ?? 0);
              const handledTotal = tile.handled_problems ?? 0;
              const selection = narrowSelection({}, tile.group_by, tile.key);
              const title = show(formatWeatherTileTitle(tile));
              return (
                <div
                  key={`${tile.group_by}:${tile.key}`}
                  data-testid={`weather-tile-${tile.key}`}
                  className={`relative rounded-2xl border transition-transform hover:-translate-y-0.5 has-[[aria-current]]:ring-2 has-[[aria-current]]:ring-sky-500 ${
                    compact ? 'p-3.5' : 'p-5'
                  } ${meta.border}`}
                >
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0 flex-1">
                      <div className="text-[11px] font-mono uppercase tracking-wide text-slate-600 dark:text-slate-400">
                        {meta.label} · {tile.worst_state}
                      </div>
                      <h2 className={`mt-1 truncate font-bold ${compact ? 'text-sm' : 'text-lg'}`}>
                        <Link
                          to={explorePath(selection)}
                          className="after:absolute after:inset-0 after:rounded-2xl hover:underline"
                        >
                          {title}
                        </Link>
                      </h2>
                    </div>
                    <div className="flex shrink-0 items-center gap-1.5">
                      <Icon
                        className={`${compact ? 'h-6 w-6' : 'h-8 w-8'} shrink-0 ${meta.iconColor}`}
                        aria-hidden="true"
                      />
                      <InspectLink
                        target={{ kind: 'group', selection }}
                        aria-label={t('Details of {name}', { name: title })}
                        title={t('Details')}
                        className="relative z-10 -mr-1 rounded-lg p-1.5 text-slate-700 hover:bg-white/60 dark:text-slate-300 dark:hover:bg-slate-900/70"
                      >
                        <PanelRightOpen className="h-4 w-4" aria-hidden="true" />
                      </InspectLink>
                    </div>
                  </div>

                  <div className={compact ? 'mt-2.5' : 'mt-4'}>
                    <div className="flex items-center justify-between text-xs font-mono">
                      <span>{t('Health')}</span>
                      <span className="font-semibold tabular-nums">{tile.health_pct.toFixed(1)}%</span>
                    </div>
                    <div className="mt-1 h-2 overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                      <div
                        className={`h-full rounded-full ${meta.bar}`}
                        style={{ width: `${Math.max(0, Math.min(100, tile.health_pct))}%` }}
                      />
                    </div>
                  </div>

                  <div
                    className={`${compact ? 'mt-2.5 gap-1.5 text-[10px]' : 'mt-4 gap-2 text-[11px]'} grid grid-cols-3 text-center font-mono`}
                  >
                    <div className={`rounded-lg bg-white/60 dark:bg-slate-950/40 ${compact ? 'px-1.5 py-1' : 'px-2 py-1.5'}`}>
                      <div className="font-bold text-slate-900 dark:text-slate-100 tabular-nums">
                        {tile.hosts_up}/{tile.hosts_total}
                      </div>
                      <div className="text-slate-600 dark:text-slate-400">{t('Hosts UP')}</div>
                    </div>
                    <div className={`rounded-lg bg-white/60 dark:bg-slate-950/40 ${compact ? 'px-1.5 py-1' : 'px-2 py-1.5'}`}>
                      <div className="font-bold text-slate-900 dark:text-slate-100 tabular-nums">
                        {tile.services_ok}/{tile.services_total}
                      </div>
                      <div className="text-slate-600 dark:text-slate-400">{t('Services OK')}</div>
                    </div>
                    <div className={`rounded-lg bg-white/60 dark:bg-slate-950/40 ${compact ? 'px-1.5 py-1' : 'px-2 py-1.5'}`}>
                      <div className="font-bold text-rose-800 dark:text-rose-400 tabular-nums">
                        {tile.root_problems}
                      </div>
                      <div className="text-slate-600 dark:text-slate-400">{t('Root Causes')}</div>
                    </div>
                  </div>

                  {(pendingTotal > 0 || handledTotal > 0 || tile.acknowledged > 0 || tile.in_downtime > 0) && (
                    <div className={`${compact ? 'mt-2' : 'mt-3'} flex flex-wrap gap-1.5 text-[10px] font-mono`}>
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
                </div>
              );
            })}
          </div>
        )}
      </QueryStateGuard>
    </div>
  );
};
