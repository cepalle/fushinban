// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { WeatherTile } from '../api/enterprise';
import { show } from '../i18n/i18n';
import {
  countWeatherKinds,
  filterAndSortWeatherTiles,
  formatWeatherTileTitle,
  isWeatherDensity,
  isWeatherFilterKind,
  isWeatherSortKey,
} from './weatherView';

function makeTile(overrides: Partial<WeatherTile> & { key: string }): WeatherTile {
  return {
    group_by: 'realm',
    weather: 'sun',
    worst_state: 'OK',
    health_pct: 100,
    hosts_total: 10,
    hosts_up: 10,
    hosts_down: 0,
    services_total: 20,
    services_ok: 20,
    services_warning: 0,
    services_critical: 0,
    services_unknown: 0,
    root_problems: 0,
    acknowledged: 0,
    in_downtime: 0,
    max_business_impact: 3,
    ...overrides,
  };
}

describe('weatherView', () => {
  it('validates sort, filter, and density type guards', () => {
    expect(isWeatherSortKey('worst')).toBe(true);
    expect(isWeatherSortKey('root_causes')).toBe(true);
    expect(isWeatherSortKey('health')).toBe(true);
    expect(isWeatherSortKey('name')).toBe(true);
    expect(isWeatherSortKey('unknown')).toBe(false);

    expect(isWeatherFilterKind('storm')).toBe(true);
    expect(isWeatherFilterKind('')).toBe(true);
    expect(isWeatherFilterKind('rain')).toBe(false);

    expect(isWeatherDensity('compact')).toBe(true);
    expect(isWeatherDensity('comfortable')).toBe(true);
    expect(isWeatherDensity('wide')).toBe(false);
  });

  it('formats Business Impact digits into human-readable tier labels', () => {
    expect(show(formatWeatherTileTitle({ group_by: 'business_impact', key: '5' }))).toBe('BI 5 — Critical');
    expect(show(formatWeatherTileTitle({ group_by: 'business_impact', key: '4' }))).toBe('BI 4 — High');
    expect(show(formatWeatherTileTitle({ group_by: 'business_impact', key: '3' }))).toBe('BI 3 — Medium');
    expect(show(formatWeatherTileTitle({ group_by: 'business_impact', key: '2' }))).toBe('BI 2 — Low');
    expect(show(formatWeatherTileTitle({ group_by: 'business_impact', key: '1' }))).toBe('BI 1 — Minimal');
    expect(show(formatWeatherTileTitle({ group_by: 'business_impact', key: '0' }))).toBe('BI 0 — None');
    expect(show(formatWeatherTileTitle({ group_by: 'realm', key: 'eu-west' }))).toBe('eu-west');
  });

  it('counts weather kinds, filters by search/problems/weather, and sorts deterministically', () => {
    const tiles = [
      makeTile({ key: 'us-east', weather: 'sun', health_pct: 100, root_problems: 0 }),
      makeTile({ key: 'eu-west', weather: 'storm', health_pct: 62.5, root_problems: 3, services_critical: 4 }),
      makeTile({ key: 'ap-south', weather: 'partly_cloudy', health_pct: 88.0, root_problems: 1, services_warning: 2 }),
      makeTile({ key: 'dmz-edge', weather: 'cloudy', health_pct: 75.0, root_problems: 5, services_unknown: 1 }),
    ];

    expect(countWeatherKinds(tiles)).toEqual({
      storm: 1,
      cloudy: 1,
      partly_cloudy: 1,
      pending: 0,
      sun: 1,
    });

    // Worst first: storm -> cloudy -> partly_cloudy -> sun
    expect(
      filterAndSortWeatherTiles(tiles, {
        groupBy: 'realm',
        q: '',
        weatherFilter: '',
        problemsOnly: false,
        sort: 'worst',
      }).map((t) => t.key),
    ).toEqual(['eu-west', 'dmz-edge', 'ap-south', 'us-east']);

    // Root causes descending
    expect(
      filterAndSortWeatherTiles(tiles, {
        groupBy: 'realm',
        q: '',
        weatherFilter: '',
        problemsOnly: true,
        sort: 'root_causes',
      }).map((t) => t.key),
    ).toEqual(['dmz-edge', 'eu-west', 'ap-south']);

    // Health ascending
    expect(
      filterAndSortWeatherTiles(tiles, {
        groupBy: 'realm',
        q: '',
        weatherFilter: '',
        problemsOnly: false,
        sort: 'health',
      }).map((t) => t.key),
    ).toEqual(['eu-west', 'dmz-edge', 'ap-south', 'us-east']);

    // Name search + weather kind filter
    expect(
      filterAndSortWeatherTiles(tiles, {
        groupBy: 'realm',
        q: 'west',
        weatherFilter: 'storm',
        problemsOnly: false,
        sort: 'name',
      }).map((t) => t.key),
    ).toEqual(['eu-west']);

    // Search matches BI label text (e.g., "critical")
    const biTiles = [
      makeTile({ key: '5', group_by: 'business_impact', weather: 'storm', root_problems: 1 }),
      makeTile({ key: '2', group_by: 'business_impact', weather: 'sun' }),
    ];
    expect(
      filterAndSortWeatherTiles(biTiles, {
        groupBy: 'business_impact',
        q: 'critical',
        weatherFilter: '',
        problemsOnly: false,
        sort: 'worst',
      }).map((t) => t.key),
    ).toEqual(['5']);
  });
});
