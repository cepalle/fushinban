// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it } from 'vitest';
import { setLocale } from '../../i18n/i18n';
import { DASHBOARD_TEMPLATES } from './dashboardTemplates';
import {
  clampHeight,
  clampWidth,
  decodeScope,
  encodeScope,
  eventsConfig,
  nextWidgetId,
  parseLayoutText,
  problemsConfig,
  readLayout,
  statusConfig,
  widgetTitle,
  writeLayout,
  type DashboardWidget,
} from './portalWidgets';

function widget(patch: Partial<DashboardWidget> = {}): DashboardWidget {
  return { id: 'w-1', type: 'status', title: '', width: 6, height: 0, config: {}, ...patch };
}

describe('a saved dashboard', () => {
  it('reads those of earlier versions: their elements, their halves of a page and their realm', () => {
    const layout = readLayout({
      filters: { realm: 'Paris' },
      layout: {
        widgets: [
          { id: 'a', type: 'counters', title: 'Infrastructure Overview', span: 2, config: {} },
          { id: 'b', type: 'weather', title: 'Our sites', span: 1, config: { group_by: 'hostgroup' } },
          { id: 'c', type: 'problems', title: 'Active Root Problems', config: { limit: 5 } },
        ],
      },
    });
    expect(layout.scope).toEqual({ realm: 'Paris' });
    expect(layout.widgets).toEqual([
      { id: 'a', type: 'status', title: '', width: 12, height: 0, config: { detail: 'number' } },
      { id: 'b', type: 'status', title: 'Our sites', width: 6, height: 0, config: { detail: 'tiles', level: 'hostgroup' } },
      { id: 'c', type: 'problems', title: '', width: 6, height: 0, config: { limit: 5 } },
    ]);
    // One by one is what this element showed then.
    expect(problemsConfig(layout.widgets[2]?.config ?? {})).toMatchObject({ group_by: 'none', limit: 5 });
  });

  it('comes back as it was saved', () => {
    for (const { widgets } of DASHBOARD_TEMPLATES) {
      const layout = { scope: { hostgroup: 'db' }, range: '24h' as const, widgets };
      expect(readLayout({ filters: {}, layout: writeLayout(layout) })).toEqual(layout);
    }
  });

  it('leaves out what it cannot read, and shows something when nothing can be', () => {
    const view = {
      filters: {},
      layout: { widgets: [null, 42, { type: 'not_a_widget' }, { type: 'events', width: 99, height: -3, config: 'x' }] },
    };
    expect(readLayout(view).widgets).toEqual([{ id: 'w-4', type: 'events', title: '', width: 12, height: 0, config: {} }]);
    expect(readLayout({ filters: {}, layout: {} }).widgets.length).toBeGreaterThan(0);
  });

  it('stays empty when it was emptied on purpose', () => {
    expect(readLayout({ filters: {}, layout: { version: 2, widgets: [] } }).widgets).toEqual([]);
  });

  it('gives each element its own identifier', () => {
    const { widgets } = readLayout({ filters: {}, layout: { widgets: [widget(), widget(), widget({ id: 'w-7' })] } });
    expect(new Set(widgets.map(({ id }) => id)).size).toBe(3);
    expect(nextWidgetId(widgets)).toBe('w-8');
    expect(nextWidgetId([])).toBe('w-1');
  });
});

describe('a dashboard as text', () => {
  it('reads what it writes', () => {
    const layout = { scope: {}, range: '7d' as const, widgets: [widget({ scope: { realm: 'Lyon' } })] };
    expect(parseLayoutText(JSON.stringify(writeLayout(layout)))).toEqual({ ok: true, layout });
  });

  it('says what is wrong and where', () => {
    expect(parseLayoutText('{')).toEqual({ ok: false, reason: 'not_json' });
    expect(parseLayoutText('[]')).toEqual({ ok: false, reason: 'no_widgets' });
    expect(parseLayoutText('{"widgets":[{"type":"status"},{"type":"pie"}]}')).toEqual({
      ok: false,
      reason: 'bad_widget',
      position: 2,
    });
  });
});

describe('the settings of an element', () => {
  it('fall back to what makes sense one by one', () => {
    expect(statusConfig({ detail: 'hologram', level: 'hostgroup', limit: 9999 })).toMatchObject({
      detail: 'tiles',
      level: 'hostgroup',
      show: 'all',
      limit: 12,
    });
    expect(statusConfig({ detail: 'mosaic' }).limit).toBe(500);
    expect(statusConfig({ figures: [] }).figures).toHaveLength(6);
    expect(eventsConfig({ kind: 'gossip' })).toMatchObject({ kind: '', limit: 10 });
  });

  it('keep sizes within the page', () => {
    expect([clampWidth(0), clampWidth(6.4), clampWidth(40)]).toEqual([2, 6, 12]);
    expect([clampHeight(-1), clampHeight(40)]).toEqual([0, 12]);
  });
});

describe('the name of an element', () => {
  afterEach(() => setLocale('en'));

  it('is the one someone gave, or what it shows, in the language of the reader', async () => {
    expect(widgetTitle(widget({ title: 'Service Weather' }))).toBe('Service Weather');
    expect(widgetTitle(widget({ config: { detail: 'number' } }))).toBe('Overview');
    expect(widgetTitle(widget({ config: { detail: 'tiles', level: 'auto' } }), 'hostgroup')).toBe('Host groups');
    expect(widgetTitle(widget({ type: 'multi_perfdata', config: { targets: 'db-1/CPU/load' } }))).toBe('load · db-1 / CPU');
    await setLocale('fr');
    expect(widgetTitle(widget({ config: { detail: 'tiles', level: 'host' } }))).toBe('Hôtes');
  });
});

describe('the scope in an address', () => {
  it('reads back what it writes', () => {
    const scope = { realm: 'Île & co', hostgroup: 'a=b' };
    expect(decodeScope(encodeScope(scope))).toEqual(scope);
    expect(encodeScope({})).toBe('');
  });
});
