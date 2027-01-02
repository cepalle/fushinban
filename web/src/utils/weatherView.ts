// SPDX-License-Identifier: AGPL-3.0-or-later

import type { WeatherGroupBy, WeatherTile } from '../api/enterprise';
import { type DisplayText, phrase } from '../i18n/i18n';
import { assertNever } from './assertNever';

export type WeatherKind = WeatherTile['weather'];
export type WeatherFilterKind = '' | WeatherKind;

export const WEATHER_FILTER_VALUES = [
  '',
  'storm',
  'cloudy',
  'partly_cloudy',
  'pending',
  'sun',
] as const satisfies readonly WeatherFilterKind[];

export const WEATHER_SORT_VALUES = ['worst', 'root_causes', 'health', 'name'] as const;
export type WeatherSortKey = (typeof WEATHER_SORT_VALUES)[number];

export type WeatherDensity = 'comfortable' | 'compact';

export const WEATHER_DENSITY_STORAGE_KEY = 'fushinban_weather_density';

export const WEATHER_SEVERITY_RANK: Readonly<Record<WeatherKind, number>> = {
  storm: 0,
  cloudy: 1,
  partly_cloudy: 2,
  pending: 3,
  sun: 4,
};

export function isWeatherSortKey(value: string): value is WeatherSortKey {
  return (
    value === 'worst' ||
    value === 'root_causes' ||
    value === 'health' ||
    value === 'name'
  );
}

export function isWeatherFilterKind(value: string): value is WeatherFilterKind {
  return (
    value === '' ||
    value === 'storm' ||
    value === 'cloudy' ||
    value === 'partly_cloudy' ||
    value === 'pending' ||
    value === 'sun'
  );
}

export function isWeatherDensity(value: unknown): value is WeatherDensity {
  return value === 'comfortable' || value === 'compact';
}

export function countWeatherKinds(
  tiles: readonly WeatherTile[],
): Readonly<Record<WeatherKind, number>> {
  const counts: Record<WeatherKind, number> = {
    storm: 0,
    cloudy: 0,
    partly_cloudy: 0,
    pending: 0,
    sun: 0,
  };
  for (const tile of tiles) {
    counts[tile.weather] += 1;
  }
  return counts;
}

/**
 * Formats a weather tile's display heading, replacing raw Business Impact digits
 * (`0`..`5`) with readable tier labels such as `BI 5 — Critical`.
 */
export function formatWeatherTileTitle(
  tile: Pick<WeatherTile, 'group_by' | 'key'>,
): DisplayText {
  if (tile.group_by !== 'business_impact') return tile.key;
  const trimmed = tile.key.trim();
  switch (trimmed) {
    case '5':
      return phrase('BI 5 — Critical');
    case '4':
      return phrase('BI 4 — High');
    case '3':
      return phrase('BI 3 — Medium');
    case '2':
      return phrase('BI 2 — Low');
    case '1':
      return phrase('BI 1 — Minimal');
    case '0':
      return phrase('BI 0 — None');
    default:
      return phrase('BI {tier}', { tier: trimmed });
  }
}

/** Plain-English searchable token for BI tier matching in client search. */
function biSearchLabel(key: string): string {
  switch (key.trim()) {
    case '5':
      return 'bi 5 critical';
    case '4':
      return 'bi 4 high';
    case '3':
      return 'bi 3 medium';
    case '2':
      return 'bi 2 low';
    case '1':
      return 'bi 1 minimal';
    case '0':
      return 'bi 0 none';
    default:
      return `bi ${key.trim().toLowerCase()}`;
  }
}

export function tileHasProblems(tile: WeatherTile): boolean {
  return (
    tile.root_problems > 0 ||
    tile.hosts_down > 0 ||
    tile.services_critical > 0 ||
    tile.services_warning > 0 ||
    tile.services_unknown > 0 ||
    tile.weather === 'storm' ||
    tile.weather === 'cloudy' ||
    tile.weather === 'partly_cloudy'
  );
}

export interface WeatherViewOptions {
  readonly groupBy: WeatherGroupBy;
  readonly realm?: string;
  readonly q: string;
  readonly weatherFilter: WeatherFilterKind;
  readonly problemsOnly: boolean;
  readonly sort: WeatherSortKey;
}

/** Filters tiles by realm (when grouped by realm), search query, problems-only toggle, and weather kind, then sorts. */
export function filterAndSortWeatherTiles(
  tiles: readonly WeatherTile[],
  options: WeatherViewOptions,
): WeatherTile[] {
  const realmNeedle = (options.realm ?? '').trim().toLowerCase();
  const qNeedle = options.q.trim().toLowerCase();

  const filtered = tiles.filter((tile) => {
    if (realmNeedle && options.groupBy === 'realm' && tile.key.toLowerCase() !== realmNeedle) {
      return false;
    }
    if (options.weatherFilter && tile.weather !== options.weatherFilter) {
      return false;
    }
    if (options.problemsOnly && !tileHasProblems(tile)) {
      return false;
    }
    if (qNeedle) {
      const hay =
        tile.group_by === 'business_impact'
          ? `${tile.key.toLowerCase()} ${biSearchLabel(tile.key)}`
          : tile.key.toLowerCase();
      if (!hay.includes(qNeedle)) return false;
    }
    return true;
  });

  return [...filtered].sort((a, b) => compareWeatherTiles(a, b, options.sort));
}

function compareWeatherTiles(a: WeatherTile, b: WeatherTile, sort: WeatherSortKey): number {
  switch (sort) {
    case 'worst': {
      const rankDiff = WEATHER_SEVERITY_RANK[a.weather] - WEATHER_SEVERITY_RANK[b.weather];
      if (rankDiff !== 0) return rankDiff;
      const rootDiff = b.root_problems - a.root_problems;
      if (rootDiff !== 0) return rootDiff;
      const healthDiff = a.health_pct - b.health_pct;
      if (healthDiff !== 0) return healthDiff;
      return a.key.localeCompare(b.key, undefined, { numeric: true });
    }
    case 'root_causes': {
      const rootDiff = b.root_problems - a.root_problems;
      if (rootDiff !== 0) return rootDiff;
      const rankDiff = WEATHER_SEVERITY_RANK[a.weather] - WEATHER_SEVERITY_RANK[b.weather];
      if (rankDiff !== 0) return rankDiff;
      const healthDiff = a.health_pct - b.health_pct;
      if (healthDiff !== 0) return healthDiff;
      return a.key.localeCompare(b.key, undefined, { numeric: true });
    }
    case 'health': {
      const healthDiff = a.health_pct - b.health_pct;
      if (healthDiff !== 0) return healthDiff;
      const rankDiff = WEATHER_SEVERITY_RANK[a.weather] - WEATHER_SEVERITY_RANK[b.weather];
      if (rankDiff !== 0) return rankDiff;
      return a.key.localeCompare(b.key, undefined, { numeric: true });
    }
    case 'name':
      return a.key.localeCompare(b.key, undefined, { numeric: true });
    default:
      return assertNever(sort, 'WeatherSortKey');
  }
}
