// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { widgetPath, widgetRange, widgetSelection } from './widgetLink';
import type { DashboardWidget } from './portalWidgets';

function widget(type: DashboardWidget['type'], config: DashboardWidget['config'] = {}, scope?: DashboardWidget['scope']): DashboardWidget {
  return { id: 'w-1', type, title: '', width: 6, height: 0, config, ...(scope ? { scope } : {}) };
}

const layout = { scope: {}, range: '6h', widgets: [] } as const;

describe('what an element is about', () => {
  it('adds its own place to that of the dashboard', () => {
    expect(widgetSelection(widget('status', {}, { hostgroup: 'db' }), { realm: 'Paris' })).toEqual({ realm: 'Paris', hostgroup: 'db' });
  });

  it('follows the period of the reader, then its own, then that of the dashboard', () => {
    const own = widget('multi_perfdata', { from: '7d' });
    expect(widgetRange(own, layout, '1h')).toBe('1h');
    expect(widgetRange(own, layout, undefined)).toBe('7d');
    expect(widgetRange(widget('events', { from: '7d' }), layout, undefined)).toBe('6h');
  });
});

describe('the page that says more', () => {
  const place = { realm: 'Paris' };

  it('keeps the place and what the element shows', () => {
    expect(widgetPath(widget('status', { detail: 'number' }), place, 'hostgroup')).toBe('/explore?realm=Paris');
    expect(widgetPath(widget('status', { detail: 'table', show: 'unhandled' }), place, 'host')).toBe(
      '/explore?by=host&realm=Paris&show=unhandled',
    );
    expect(widgetPath(widget('problems'), place, 'host')).toBe('/problems?realm=Paris');
    expect(widgetPath(widget('events', { kind: 'state_change', state: 'DOWN' }), place, 'host')).toBe(
      '/events?realm=Paris&kind=state_change&state=DOWN',
    );
  });

  it('is none for a note and for measures, which open what they come from', () => {
    expect(widgetPath(widget('markdown_note'), place, 'host')).toBeUndefined();
    expect(widgetPath(widget('multi_perfdata'), place, 'host')).toBeUndefined();
  });
});
