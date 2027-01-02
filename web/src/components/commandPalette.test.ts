// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { SavedView } from '../api/enterprise';
import type { HostStatus, ProblemSummary, ServiceStatus } from '../api/types';
import { msg, show } from '../i18n/i18n';
import {
  buildPaletteSections,
  createPaletteModel,
  flattenPaletteSections,
  highlightMatchSegments,
  parsePaletteQuery,
  parseRecentItems,
  recentItemFromEntry,
  recordRecentItem,
  scorePaletteText,
  serializeRecentItems,
  updatePaletteModel,
  type PaletteActionContext,
  type PaletteNavItem,
} from './commandPalette';

const DEFAULT_ACTIONS: PaletteActionContext = {
  isDark: true,
  wallMode: false,
  locale: 'en',
  sidebarCollapsed: false,
  hasThemeToggle: true,
  hasSidebarToggle: true,
  hasShortcutsToggle: true,
};

const NAV_ITEMS: readonly PaletteNavItem[] = [
  { to: '/', label: msg('Overview'), translatedLabel: 'Overview' },
  { to: '/problems', label: msg('Root Problems'), translatedLabel: 'Root Problems' },
  { to: '/hosts', label: msg('Hosts'), translatedLabel: 'Hosts' },
];

const DASHBOARDS: readonly SavedView[] = [
  {
    id: 'noc-wall',
    name: 'NOC Control Room',
    kind: 'portal',
    owner: 'alice',
    shared: true,
    filters: {},
    layout: {},
    created_at: '2027-01-01T00:00:00Z',
    updated_at: '2027-01-01T00:00:00Z',
  },
  {
    id: 'saved-filter-1',
    name: 'List Filter Should Be Excluded',
    kind: 'list',
    owner: 'alice',
    shared: false,
    filters: {},
    layout: {},
    created_at: '2027-01-01T00:00:00Z',
    updated_at: '2027-01-01T00:00:00Z',
  },
];

const SAMPLE_PROBLEM: ProblemSummary = {
  object_type: 'service',
  host_name: 'payment-gw-01',
  service_desc: 'TLS Cert',
  realm: 'EU-West',
  state: 'CRITICAL',
  state_type: 1,
  output: 'Certificate expires in 1 day',
  acknowledged: false,
  in_downtime: false,
  flapping: false,
  business_impact: 5,
  effective_business_impact: 5,
  impacts: ['checkout-01'],
  problem_started_at: '2027-01-02T07:00:00Z',
};

const SAMPLE_HOST: HostStatus = {
  name: 'edge-gw-01',
  alias: 'Edge Gateway',
  address: '10.1.0.1',
  realm: 'EU-West',
  state: 0,
  state_type: 1,
  attempt: 1,
  max_attempts: 3,
  output: 'OK',
  acknowledged: false,
  in_downtime: false,
  flapping: false,
  active_checks_enabled: true,
  passive_checks_enabled: true,
  notifications_enabled: true,
  business_impact: 3,
  effective_business_impact: 3,
  is_problem: false,
  is_impact: false,
  latency_ms: 1,
  execution_time_ms: 5,
  percent_state_change: 0,
  updated_at: '2027-01-02T07:00:00Z',
};

const SAMPLE_SERVICE: ServiceStatus = {
  host_name: 'edge-gw-01',
  description: 'HTTPS',
  display_name: 'HTTPS',
  realm: 'EU-West',
  state: 2,
  state_type: 1,
  attempt: 3,
  max_attempts: 3,
  output: 'Connection refused',
  acknowledged: false,
  in_downtime: false,
  flapping: false,
  active_checks_enabled: true,
  passive_checks_enabled: true,
  notifications_enabled: true,
  business_impact: 4,
  effective_business_impact: 4,
  is_problem: true,
  is_impact: false,
  latency_ms: 2,
  execution_time_ms: 10,
  percent_state_change: 0,
  updated_at: '2027-01-02T07:00:00Z',
};

describe('parsePaletteQuery', () => {
  it('parses >, !, g:, d: prefix modes and normal queries', () => {
    expect(parsePaletteQuery('')).toEqual({ mode: 'all', term: '', raw: '' });
    expect(parsePaletteQuery('  > theme ')).toEqual({
      mode: 'actions',
      term: 'theme',
      raw: '  > theme ',
    });
    expect(parsePaletteQuery('!payment')).toEqual({
      mode: 'problems',
      term: 'payment',
      raw: '!payment',
    });
    expect(parsePaletteQuery('G: eu-west')).toEqual({
      mode: 'groups',
      term: 'eu-west',
      raw: 'G: eu-west',
    });
    expect(parsePaletteQuery('d:NOC')).toEqual({
      mode: 'dashboards',
      term: 'NOC',
      raw: 'd:NOC',
    });
    expect(parsePaletteQuery('edge-gw')).toEqual({
      mode: 'all',
      term: 'edge-gw',
      raw: 'edge-gw',
    });
  });
});

describe('scorePaletteText & highlightMatchSegments', () => {
  it('ranks exact > prefix > word boundary > substring > no match', () => {
    expect(scorePaletteText('hosts', 'hosts')).toBe(100);
    expect(scorePaletteText('hosts-eu', 'hosts')).toBe(80);
    expect(scorePaletteText('eu/hosts', 'hosts')).toBe(60);
    expect(scorePaletteText('myhosts', 'hosts')).toBe(40);
    expect(scorePaletteText('services', 'hosts')).toBe(0);
  });

  it('splits matched substrings case-insensitively without HTML injection', () => {
    expect(highlightMatchSegments('edge-gw-01', 'GW')).toEqual([
      { text: 'edge-', matched: false },
      { text: 'gw', matched: true },
      { text: '-01', matched: false },
    ]);
    expect(highlightMatchSegments('<b>raw</b>', 'raw')).toEqual([
      { text: '<b>', matched: false },
      { text: 'raw', matched: true },
      { text: '</b>', matched: false },
    ]);
    expect(highlightMatchSegments('edge-gw-01', '')).toEqual([
      { text: 'edge-gw-01', matched: false },
    ]);
  });
});

describe('buildPaletteSections', () => {
  const baseInput = {
    navItems: NAV_ITEMS,
    actions: DEFAULT_ACTIONS,
    recent: [],
    problems: [SAMPLE_PROBLEM],
    dashboards: DASHBOARDS,
    groups: {
      realms: ['EU-West', 'US-East'],
      hostGroups: ['web-tier'],
      serviceGroups: ['databases'],
    },
    hosts: [SAMPLE_HOST],
    services: [SAMPLE_SERVICE],
    translate: show,
  };

  it('returns only matching Quick Actions in > mode', () => {
    const sections = buildPaletteSections({ ...baseInput, query: '>wall' });
    expect(sections).toHaveLength(1);
    expect(sections[0]?.id).toBe('actions');
    expect(sections[0]?.items.map((i) => i.key)).toEqual(['action:toggle_wall_mode']);
  });

  it('returns only Unhandled Problems with inspectTarget in ! mode', () => {
    const sections = buildPaletteSections({ ...baseInput, query: '!payment' });
    expect(sections).toHaveLength(1);
    expect(sections[0]?.id).toBe('problems');
    expect(sections[0]?.items[0]?.inspectTarget).toEqual({
      kind: 'object',
      host: 'payment-gw-01',
      service: 'TLS Cert',
    });
  });

  it('returns realms, hostgroups, and servicegroups with group inspectTarget in g: mode', () => {
    const sections = buildPaletteSections({ ...baseInput, query: 'g:web' });
    expect(sections).toHaveLength(1);
    expect(sections[0]?.id).toBe('groups');
    expect(sections[0]?.items[0]).toMatchObject({
      kind: 'hostgroup',
      title: 'web-tier',
      inspectTarget: { kind: 'group', selection: { hostgroup: 'web-tier' } },
    });
  });

  it('returns only portal dashboards (excluding list filters) in d: mode', () => {
    const sections = buildPaletteSections({ ...baseInput, query: 'd:' });
    expect(sections).toHaveLength(1);
    expect(sections[0]?.id).toBe('dashboards');
    expect(sections[0]?.items.map((i) => i.title)).toEqual(['NOC Control Room']);
  });

  it('groups empty query into recent, pages, dashboards, and quick actions', () => {
    const sections = buildPaletteSections({
      ...baseInput,
      query: '',
      recent: [
        {
          key: 'host:edge-gw-01',
          kind: 'host',
          title: 'edge-gw-01',
          to: '/hosts/edge-gw-01',
          inspectEncoded: 'object?host=edge-gw-01',
        },
      ],
    });
    expect(sections.map((s) => s.id)).toEqual(['recent', 'pages', 'dashboards', 'actions']);
    expect(sections[0]?.items[0]?.inspectTarget).toEqual({
      kind: 'object',
      host: 'edge-gw-01',
    });
    expect(flattenPaletteSections(sections).length).toBeGreaterThan(4);
  });
});

describe('Palette TEA reducer & recent persistence', () => {
  it('cycles active index by stable key cleanly and resets on query/open', () => {
    const keys = ['k-0', 'k-1', 'k-2'];
    let model = createPaletteModel();
    model = updatePaletteModel(model, { type: 'move_next', keys });
    expect(model.activeIndex).toBe(1);
    expect(model.activeKey).toBe('k-1');
    model = updatePaletteModel(model, { type: 'move_prev', keys });
    expect(model.activeIndex).toBe(0);
    expect(model.activeKey).toBe('k-0');
    model = updatePaletteModel(model, { type: 'move_prev', keys });
    expect(model.activeIndex).toBe(2);
    expect(model.activeKey).toBe('k-2');
    model = updatePaletteModel(model, { type: 'clamp_index', total: 2 });
    expect(model.activeIndex).toBe(1);
    model = updatePaletteModel(model, { type: 'set_query', query: '>dark' });
    expect(model.activeIndex).toBe(0);
    expect(model.activeKey).toBeNull();
    expect(model.query).toBe('>dark');
  });

  it('validates persisted recent JSON, rejects unsafe URLs, deduplicates, and caps length', () => {
    const raw = JSON.stringify([
      {
        key: 'host:web-01',
        kind: 'host',
        title: 'web-01',
        to: '/hosts/web-01',
        inspectEncoded: 'object?host=web-01',
      },
      {
        key: 'evil:1',
        kind: 'page',
        title: 'Evil',
        to: 'javascript:alert(1)',
      },
      {
        key: 'evil:2',
        kind: 'page',
        title: 'Protocol-relative',
        to: '//evil.example/x',
      },
      {
        key: 'bad-kind',
        kind: 'action',
        title: 'Not navigable',
        to: '/hosts',
      },
    ]);
    const parsed = parseRecentItems(raw);
    expect(parsed).toEqual([
      {
        key: 'host:web-01',
        kind: 'host',
        title: 'web-01',
        to: '/hosts/web-01',
        inspectEncoded: 'object?host=web-01',
      },
    ]);

    const next = recordRecentItem(
      parsed,
      {
        key: 'host:web-02',
        kind: 'host',
        title: 'web-02',
        to: '/hosts/web-02',
      },
      2,
    );
    expect(next.map((i) => i.key)).toEqual(['host:web-02', 'host:web-01']);

    const roundTrip = parseRecentItems(serializeRecentItems(next));
    expect(roundTrip).toEqual(next);

    const sections = buildPaletteSections({
      query: 'edge-gw',
      navItems: [],
      actions: DEFAULT_ACTIONS,
      recent: [],
      problems: [],
      dashboards: [],
      groups: { realms: [], hostGroups: [], serviceGroups: [] },
      hosts: [SAMPLE_HOST],
      services: [],
      translate: show,
    });
    const hostEntry = sections[0]?.items[0];
    expect(hostEntry).toBeDefined();
    expect(hostEntry ? recentItemFromEntry(hostEntry, show) : null).toEqual({
      key: 'host:edge-gw-01',
      kind: 'host',
      title: 'edge-gw-01',
      subtitle: '10.1.0.1',
      to: '/hosts/edge-gw-01',
      inspectEncoded: 'object?host=edge-gw-01',
    });
  });
});
