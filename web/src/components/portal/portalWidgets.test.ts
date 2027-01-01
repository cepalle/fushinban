// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it } from 'vitest';
import type { PerfdataBatchSeries, SavedView } from '../../api/enterprise';
import { setLocale } from '../../i18n/i18n';
import {
  computeMultiSeriesGeometry,
  extractWidgets,
  formatBatchTargetsInput,
  parseBatchTargets,
  parsePortalWidgetType,
  parseWeatherGroupBy,
  widgetTitle,
} from './portalWidgets';

function makeView(layout: Record<string, unknown>): SavedView {
  return {
    id: 'view-1',
    name: 'NOC Wall',
    kind: 'portal',
    owner: 'alice',
    shared: true,
    filters: {},
    layout,
    created_at: '2027-01-01T00:00:00Z',
    updated_at: '2027-01-01T00:00:00Z',
  };
}

describe('widget titles', () => {
  afterEach(() => setLocale('en'));

  it('saves them in English and translates only those nobody changed', async () => {
    await setLocale('fr');
    const [counters] = extractWidgets(makeView({}));
    if (!counters) throw new Error('expected the default widgets');
    expect(counters.title).toBe('Infrastructure Overview');
    expect(widgetTitle(counters)).toBe('Vue de l’infrastructure');
    expect(widgetTitle({ ...counters, title: 'Service Weather' })).toBe('Service Weather');
  });
});

describe('portalWidgets', () => {
  it('validates widgets via Zod, drops malformed/unknown types, and falls back to defaults when empty', () => {
    const view = makeView({
      widgets: [
        null,
        42,
        { id: 'bad', type: 'not_a_widget', title: 'Bad' },
        { id: 'w1', type: 'weather', title: 'Regional Weather', span: 2, config: { group_by: 'hostgroup' } },
        { type: 'problems', span: 99, config: 'invalid' },
      ],
    });
    expect(extractWidgets(view)).toEqual([
      { id: 'w1', type: 'weather', title: 'Regional Weather', span: 2, config: { group_by: 'hostgroup' } },
      { id: 'w-5', type: 'problems', title: 'Active Root Problems', span: 1, config: {} },
    ]);

    const emptyDefaults = extractWidgets(makeView({ widgets: [{ type: 'unknown' }] }));
    expect(emptyDefaults.map((w) => w.type)).toEqual(['counters', 'weather', 'problems']);
  });

  it('validates WeatherGroupBy and PortalWidgetType safely without unchecked casts', () => {
    expect(parseWeatherGroupBy('realm')).toBe('realm');
    expect(parseWeatherGroupBy('hostgroup')).toBe('hostgroup');
    expect(parseWeatherGroupBy('servicegroup')).toBe('servicegroup');
    expect(parseWeatherGroupBy('business_impact')).toBe('business_impact');
    expect(parseWeatherGroupBy('invalid')).toBe('realm');
    expect(parseWeatherGroupBy(123)).toBe('realm');

    expect(parsePortalWidgetType('multi_perfdata')).toBe('multi_perfdata');
    expect(parsePortalWidgetType('bogus', 'events')).toBe('events');
  });

  it('parses and formats string, object-array, and mixed multi-perfdata targets', () => {
    expect(parseBatchTargets('web-01/HTTP/time\nweb-02/HTTP, db-01')).toEqual([
      { host: 'web-01', service: 'HTTP', metric: 'time' },
      { host: 'web-02', service: 'HTTP', metric: undefined },
      { host: 'db-01', service: undefined, metric: undefined },
    ]);

    const arrayTargets = [
      { host: 'web-01', service: 'HTTP', metric: 'time', label: 'Web 1' },
      { host: 'web-02', service: 'HTTP' },
      { host: '   ' },
      'db-01/PG/conn',
      null,
    ];
    expect(parseBatchTargets(arrayTargets)).toEqual([
      { host: 'web-01', service: 'HTTP', metric: 'time', label: 'Web 1' },
      { host: 'web-02', service: 'HTTP', metric: undefined, label: undefined },
      { host: 'db-01', service: 'PG', metric: 'conn' },
    ]);

    expect(formatBatchTargetsInput(arrayTargets)).toBe(
      'web-01/HTTP/time\nweb-02/HTTP\ndb-01/PG/conn',
    );
    expect(formatBatchTargetsInput('web-01/HTTP/time')).toBe('web-01/HTTP/time');
    expect(formatBatchTargetsInput(null)).toBe('');
  });

  it('computes multi-series geometry cleanly with finite loops, skipping invalid points and handling large series without stack overflow', () => {
    expect(computeMultiSeriesGeometry([])).toBeNull();
    expect(
      computeMultiSeriesGeometry([
        {
          host: 'web-01',
          metric: 'rta',
          label: 'web-01',
          points: [
            { time: 'not-a-date', host_name: 'web-01', metric: 'rta', value: 1 },
            { time: '2027-01-01T00:00:00Z', host_name: 'web-01', metric: 'rta', value: Number.NaN },
          ],
        },
      ]),
    ).toBeNull();

    const series: PerfdataBatchSeries[] = [
      {
        host: 'web-01',
        service: 'HTTP',
        metric: 'time',
        label: 'web-01 / HTTP (time)',
        points: [
          { time: '2027-01-01T00:00:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'time', value: 10 },
          { time: '2027-01-01T00:10:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'time', value: 20 },
        ],
      },
    ];
    const geo = computeMultiSeriesGeometry(series);
    expect(geo).not.toBeNull();
    expect(geo?.polylines).toEqual([
      {
        key: 'web-01/HTTP/time',
        label: 'web-01 / HTTP (time)',
        color: '#0ea5e9',
        points: '10.0,118.0 410.0,14.0',
      },
    ]);

    // Large array (> 150k points would overflow Math.min(...arr) on V8) completes cleanly
    const hugePoints = Array.from({ length: 160_000 }, (_, i) => ({
      time: new Date(1_800_000_000_000 + i * 1000).toISOString(),
      host_name: 'web-01',
      metric: 'cpu',
      value: i % 100,
    }));
    const hugeGeo = computeMultiSeriesGeometry([
      { host: 'web-01', metric: 'cpu', label: 'cpu', points: hugePoints },
    ]);
    expect(hugeGeo).not.toBeNull();
    expect(hugeGeo?.minValue).toBe(0);
    expect(hugeGeo?.maxValue).toBe(99);
    expect(hugeGeo?.polylines).toHaveLength(1);
  });
});
