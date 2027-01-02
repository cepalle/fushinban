// SPDX-License-Identifier: AGPL-3.0-or-later

import { type Message, msg } from '../../i18n/i18n';
import type { DashboardWidget } from './portalWidgets';

/** A dashboard ready to use, to start from. */
export interface DashboardTemplate {
  readonly id: string;
  readonly name: Message;
  readonly description: Message;
  /** Whether it is about one part of the installation, to choose first. */
  readonly needsScope: boolean;
  readonly widgets: readonly DashboardWidget[];
}

function widgets(...items: readonly Omit<DashboardWidget, 'id' | 'title'>[]): readonly DashboardWidget[] {
  return items.map((item, i) => ({ id: `w-${i + 1}`, title: '', ...item }));
}

export const DASHBOARD_TEMPLATES: readonly DashboardTemplate[] = [
  {
    id: 'wall',
    name: msg('Control room'),
    description: msg('The whole installation at a glance, for a screen on the wall.'),
    needsScope: false,
    widgets: widgets(
      { type: 'status', width: 12, height: 0, config: { detail: 'number' } },
      { type: 'problems', width: 7, height: 6, config: { group_by: 'symptom', unhandled: true, limit: 10 } },
      { type: 'status', width: 5, height: 6, config: { detail: 'tiles', level: 'auto', limit: 12 } },
      { type: 'status', width: 12, height: 0, config: { detail: 'mosaic', level: 'host', limit: 500 } },
    ),
  },
  {
    id: 'place',
    name: msg('One team or one site'),
    description: msg('One realm or one group: its hosts, its problems and what changed in it.'),
    needsScope: true,
    widgets: widgets(
      { type: 'status', width: 12, height: 0, config: { detail: 'number' } },
      { type: 'status', width: 6, height: 5, config: { detail: 'mosaic', level: 'host', limit: 500 } },
      { type: 'problems', width: 6, height: 5, config: { group_by: 'symptom', limit: 10 } },
      { type: 'status', width: 6, height: 5, config: { detail: 'table', level: 'check', limit: 15 } },
      { type: 'events', width: 6, height: 5, config: { kind: 'state_change', limit: 20 } },
    ),
  },
  {
    id: 'on-call',
    name: msg('On call'),
    description: msg('Only what nobody has taken care of yet, and the latest events.'),
    needsScope: false,
    widgets: widgets(
      {
        type: 'status',
        width: 12,
        height: 0,
        config: { detail: 'number', figures: ['unhandled', 'hosts_down', 'services_trouble'] },
      },
      { type: 'problems', width: 12, height: 0, config: { group_by: 'symptom', unhandled: true, limit: 20 } },
      { type: 'status', width: 6, height: 5, config: { detail: 'table', level: 'host', show: 'unhandled', limit: 20 } },
      { type: 'events', width: 6, height: 5, config: { kind: 'state_change', limit: 20 } },
    ),
  },
  {
    id: 'blank',
    name: msg('Blank'),
    description: msg('Nothing yet: add the elements you want one by one.'),
    needsScope: false,
    widgets: [],
  },
];
