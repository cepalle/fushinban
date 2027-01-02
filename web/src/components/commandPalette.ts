// SPDX-License-Identifier: AGPL-3.0-or-later

import type { SavedView } from '../api/enterprise';
import {
  hostStateName,
  serviceStateName,
  type HostStatus,
  type ProblemSummary,
  type ServiceStatus,
} from '../api/types';
import { explorePath } from '../explore/selection';
import {
  encodeTarget,
  inspectObject,
  parseTarget,
  type InspectTarget,
} from './inspector/inspectTarget';
import { type DisplayText, type Message, msg, phrase } from '../i18n/i18n';
import { assertNever } from '../utils/assertNever';
import { objectPath } from '../utils/objectLink';

export const PALETTE_RECENT_STORAGE_KEY = 'fushinban_command_palette_recent';
const MAX_RECENT_ITEMS = 6;

/** Per-user localStorage key so recent object names never leak across users sharing a browser. */
export function recentStorageKey(username?: string): string {
  const clean = username?.trim();
  return clean ? `${PALETTE_RECENT_STORAGE_KEY}:${clean}` : PALETTE_RECENT_STORAGE_KEY;
}

export type PaletteMode = 'all' | 'actions' | 'problems' | 'groups' | 'dashboards';

export interface ParsedPaletteQuery {
  readonly mode: PaletteMode;
  readonly term: string;
  readonly raw: string;
}

export type PaletteActionId =
  | 'toggle_theme'
  | 'toggle_wall_mode'
  | 'switch_locale'
  | 'toggle_sidebar'
  | 'show_shortcuts'
  | 'refresh_data';

export type PaletteEntryKind =
  | 'action'
  | 'problem'
  | 'page'
  | 'dashboard'
  | 'realm'
  | 'hostgroup'
  | 'servicegroup'
  | 'host'
  | 'service';

export type PaletteSectionId =
  | 'recent'
  | 'problems'
  | 'actions'
  | 'pages'
  | 'dashboards'
  | 'groups'
  | 'hosts'
  | 'services';

export const PALETTE_SECTION_LABELS: Readonly<Record<PaletteSectionId, Message>> = {
  recent: msg('Recent'),
  problems: msg('Unhandled Problems'),
  actions: msg('Quick Actions'),
  pages: msg('Pages'),
  dashboards: msg('Dashboards'),
  groups: msg('Groups & Realms'),
  hosts: msg('Hosts'),
  services: msg('Services'),
};

export const PALETTE_KIND_LABELS: Readonly<Record<PaletteEntryKind, Message>> = {
  action: msg('action'),
  problem: msg('problem'),
  page: msg('page'),
  dashboard: msg('dashboard'),
  realm: msg('realm'),
  hostgroup: msg('hostgroup'),
  servicegroup: msg('servicegroup'),
  host: msg('host'),
  service: msg('service'),
};

export type PaletteEntryTarget =
  | { readonly kind: 'navigate'; readonly to: string }
  | { readonly kind: 'action'; readonly actionId: PaletteActionId };

export interface PaletteEntry {
  readonly key: string;
  readonly section: PaletteSectionId;
  readonly kind: PaletteEntryKind;
  readonly title: DisplayText;
  readonly subtitle?: DisplayText;
  readonly state?: string;
  readonly target: PaletteEntryTarget;
  readonly inspectTarget?: InspectTarget;
  readonly searchableText?: string;
}

export interface PaletteSection {
  readonly id: PaletteSectionId;
  readonly label: Message;
  readonly items: readonly PaletteEntry[];
}

export interface RecentPaletteItem {
  readonly key: string;
  readonly kind: Exclude<PaletteEntryKind, 'action'>;
  readonly title: string;
  readonly subtitle?: string;
  readonly to: string;
  readonly inspectEncoded?: string;
}

export interface TextHighlightSegment {
  readonly text: string;
  readonly matched: boolean;
}

export interface PaletteNavItem {
  readonly to: string;
  readonly label: Message;
  readonly translatedLabel: string;
}

export interface PaletteActionContext {
  readonly isDark: boolean;
  readonly wallMode: boolean;
  readonly locale: 'en' | 'fr';
  readonly sidebarCollapsed: boolean;
  readonly hasThemeToggle: boolean;
  readonly hasSidebarToggle: boolean;
  readonly hasShortcutsToggle: boolean;
}

export interface PaletteFilterGroups {
  readonly realms: readonly string[];
  readonly hostGroups: readonly string[];
  readonly serviceGroups: readonly string[];
}

export interface BuildPaletteSectionsInput {
  readonly query: string;
  readonly navItems: readonly PaletteNavItem[];
  readonly actions: PaletteActionContext;
  readonly recent: readonly RecentPaletteItem[];
  readonly problems: readonly ProblemSummary[];
  readonly dashboards: readonly SavedView[];
  readonly groups: PaletteFilterGroups;
  readonly hosts: readonly HostStatus[];
  readonly services: readonly ServiceStatus[];
  readonly translate: (text: DisplayText) => string;
}

export interface PaletteModel {
  readonly query: string;
  readonly activeIndex: number;
  readonly activeKey: string | null;
  readonly recent: readonly RecentPaletteItem[];
}

export type PaletteMsg =
  | { readonly type: 'open'; readonly recent: readonly RecentPaletteItem[] }
  | { readonly type: 'set_query'; readonly query: string }
  | { readonly type: 'move_next'; readonly keys: readonly string[] }
  | { readonly type: 'move_prev'; readonly keys: readonly string[] }
  | { readonly type: 'hover_index'; readonly index: number; readonly keys: readonly string[] }
  | { readonly type: 'clamp_index'; readonly total: number }
  | { readonly type: 'set_recent'; readonly recent: readonly RecentPaletteItem[] };

export function createPaletteModel(
  recent: readonly RecentPaletteItem[] = [],
): PaletteModel {
  return {
    query: '',
    activeIndex: 0,
    activeKey: null,
    recent,
  };
}

/** Resolves the active entry by stable key first so async section loads never hijack selection. */
export function resolveActivePaletteIndex(
  model: PaletteModel,
  keys: readonly string[],
): number {
  if (keys.length === 0) return -1;
  if (model.activeKey !== null) {
    const byKey = keys.indexOf(model.activeKey);
    if (byKey >= 0) return byKey;
  }
  return Math.min(Math.max(0, model.activeIndex), keys.length - 1);
}

export function updatePaletteModel(
  model: PaletteModel,
  message: PaletteMsg,
): PaletteModel {
  switch (message.type) {
    case 'open':
      return {
        query: '',
        activeIndex: 0,
        activeKey: null,
        recent: message.recent,
      };
    case 'set_query':
      return {
        ...model,
        query: message.query,
        activeIndex: 0,
        activeKey: null,
      };
    case 'move_next': {
      const total = message.keys.length;
      if (total <= 0) return { ...model, activeIndex: 0, activeKey: null };
      const current = resolveActivePaletteIndex(model, message.keys);
      const next = (current + 1) % total;
      return { ...model, activeIndex: next, activeKey: message.keys[next] ?? null };
    }
    case 'move_prev': {
      const total = message.keys.length;
      if (total <= 0) return { ...model, activeIndex: 0, activeKey: null };
      const current = resolveActivePaletteIndex(model, message.keys);
      const next = (current - 1 + total) % total;
      return { ...model, activeIndex: next, activeKey: message.keys[next] ?? null };
    }
    case 'hover_index': {
      const total = message.keys.length;
      if (message.index < 0 || message.index >= total) return model;
      const nextKey = message.keys[message.index] ?? null;
      if (model.activeIndex === message.index && model.activeKey === nextKey) return model;
      return { ...model, activeIndex: message.index, activeKey: nextKey };
    }
    case 'clamp_index': {
      if (message.total <= 0) {
        return model.activeIndex === 0 && model.activeKey === null
          ? model
          : { ...model, activeIndex: 0, activeKey: null };
      }
      const next = Math.min(model.activeIndex, message.total - 1);
      return next === model.activeIndex ? model : { ...model, activeIndex: next };
    }
    case 'set_recent':
      return { ...model, recent: message.recent };
    default:
      return assertNever(message, 'PaletteMsg');
  }
}

/**
 * Parses operator prefix modes:
 * - `>` quick actions
 * - `!` unhandled root problems
 * - `g:` realms / hostgroups / servicegroups
 * - `d:` or `v:` dashboards / saved views
 */
export function parsePaletteQuery(rawQuery: string): ParsedPaletteQuery {
  const trimmedStart = rawQuery.trimStart();
  if (trimmedStart.startsWith('>')) {
    return {
      mode: 'actions',
      term: trimmedStart.slice(1).trim(),
      raw: rawQuery,
    };
  }
  if (trimmedStart.startsWith('!')) {
    return {
      mode: 'problems',
      term: trimmedStart.slice(1).trim(),
      raw: rawQuery,
    };
  }
  if (/^g:/i.test(trimmedStart)) {
    return {
      mode: 'groups',
      term: trimmedStart.slice(2).trim(),
      raw: rawQuery,
    };
  }
  if (/^[dv]:/i.test(trimmedStart)) {
    return {
      mode: 'dashboards',
      term: trimmedStart.slice(2).trim(),
      raw: rawQuery,
    };
  }
  return {
    mode: 'all',
    term: trimmedStart.trim(),
    raw: rawQuery,
  };
}

/**
 * Scores a candidate string against a normalized query term.
 * Higher score ranks earlier; 0 means no match.
 */
export function scorePaletteText(candidate: string, term: string): number {
  const q = term.trim().toLowerCase();
  if (!q) return 1;
  const text = candidate.toLowerCase();
  if (text === q) return 100;
  if (text.startsWith(q)) return 80;
  const idx = text.indexOf(q);
  if (idx < 0) return 0;
  const prev = text[idx - 1];
  if (prev === ' ' || prev === '/' || prev === '-' || prev === '_' || prev === ':') {
    return 60;
  }
  return 40;
}

/**
 * Splits `text` into matched / unmatched segments for safe React highlighting
 * (zero `dangerouslySetInnerHTML`).
 */
export function highlightMatchSegments(
  text: string,
  term: string,
): readonly TextHighlightSegment[] {
  const q = term.trim();
  if (!q || !text) {
    return [{ text, matched: false }];
  }
  const lowerText = text.toLowerCase();
  const lowerQ = q.toLowerCase();
  const segments: TextHighlightSegment[] = [];
  let cursor = 0;
  let found = lowerText.indexOf(lowerQ, cursor);
  while (found >= 0) {
    if (found > cursor) {
      segments.push({ text: text.slice(cursor, found), matched: false });
    }
    segments.push({ text: text.slice(found, found + q.length), matched: true });
    cursor = found + q.length;
    found = lowerText.indexOf(lowerQ, cursor);
  }
  if (cursor < text.length) {
    segments.push({ text: text.slice(cursor), matched: false });
  }
  return segments.length > 0 ? segments : [{ text, matched: false }];
}

function buildQuickActions(ctx: PaletteActionContext): readonly PaletteEntry[] {
  const list: PaletteEntry[] = [];
  if (ctx.hasThemeToggle) {
    list.push({
      key: 'action:toggle_theme',
      section: 'actions',
      kind: 'action',
      title: ctx.isDark ? phrase('Switch to light theme') : phrase('Switch to dark theme'),
      subtitle: phrase('Toggle Dark / Light Theme'),
      target: { kind: 'action', actionId: 'toggle_theme' },
      searchableText: 'theme dark light appearance mode',
    });
  }
  list.push({
    key: 'action:toggle_wall_mode',
    section: 'actions',
    kind: 'action',
    title: ctx.wallMode ? phrase('Exit Wall Mode') : phrase('Wall Mode'),
    subtitle: phrase('Toggle full-screen NOC Wall Mode'),
    target: { kind: 'action', actionId: 'toggle_wall_mode' },
    searchableText: 'wall mode tv fullscreen noc display',
  });
  list.push({
    key: 'action:switch_locale',
    section: 'actions',
    kind: 'action',
    title:
      ctx.locale === 'fr'
        ? phrase('Switch language to English')
        : phrase('Switch language to French'),
    subtitle: phrase('Switch EN / FR'),
    target: { kind: 'action', actionId: 'switch_locale' },
    searchableText: 'language locale en fr english french langue francais anglais',
  });
  if (ctx.hasSidebarToggle) {
    list.push({
      key: 'action:toggle_sidebar',
      section: 'actions',
      kind: 'action',
      title: ctx.sidebarCollapsed ? phrase('Expand sidebar') : phrase('Collapse sidebar'),
      subtitle: phrase('Toggle sidebar rail'),
      target: { kind: 'action', actionId: 'toggle_sidebar' },
      searchableText: 'sidebar rail navigation collapse expand menu',
    });
  }
  if (ctx.hasShortcutsToggle) {
    list.push({
      key: 'action:show_shortcuts',
      section: 'actions',
      kind: 'action',
      title: phrase('Keyboard Shortcuts'),
      subtitle: phrase('Show keyboard shortcuts'),
      target: { kind: 'action', actionId: 'show_shortcuts' },
      searchableText: 'shortcuts keyboard help keys ?',
    });
  }
  list.push({
    key: 'action:refresh_data',
    section: 'actions',
    kind: 'action',
    title: phrase('Refresh Data'),
    subtitle: phrase('Reload active monitoring queries'),
    target: { kind: 'action', actionId: 'refresh_data' },
    searchableText: 'refresh reload sync data queries',
  });
  return list;
}

function rankEntries(
  entries: readonly PaletteEntry[],
  term: string,
  translate: (text: DisplayText) => string,
  limit?: number,
): readonly PaletteEntry[] {
  const q = term.trim();
  if (!q) {
    return limit !== undefined ? entries.slice(0, limit) : entries;
  }
  const scored: Array<{ readonly entry: PaletteEntry; readonly score: number; readonly order: number }> = [];
  entries.forEach((entry, order) => {
    const titleText = translate(entry.title);
    const subtitleText = entry.subtitle !== undefined ? translate(entry.subtitle) : '';
    const best = Math.max(
      scorePaletteText(titleText, q),
      subtitleText ? Math.floor(scorePaletteText(subtitleText, q) * 0.85) : 0,
      entry.searchableText ? Math.floor(scorePaletteText(entry.searchableText, q) * 0.75) : 0,
    );
    if (best > 0) {
      scored.push({ entry, score: best, order });
    }
  });
  scored.sort((a, b) => b.score - a.score || a.order - b.order);
  const ranked = scored.map((item) => item.entry);
  return limit !== undefined ? ranked.slice(0, limit) : ranked;
}

function buildGroupEntries(groups: PaletteFilterGroups): readonly PaletteEntry[] {
  return [
    ...groups.realms.map(
      (realm): PaletteEntry => ({
        key: `realm:${realm}`,
        section: 'groups',
        kind: 'realm',
        title: realm,
        subtitle: phrase('Realm'),
        target: { kind: 'navigate', to: explorePath({ realm }) },
        inspectTarget: { kind: 'group', selection: { realm } },
        searchableText: `realm ${realm}`,
      }),
    ),
    ...groups.hostGroups.map(
      (hostgroup): PaletteEntry => ({
        key: `hostgroup:${hostgroup}`,
        section: 'groups',
        kind: 'hostgroup',
        title: hostgroup,
        subtitle: phrase('Host group'),
        target: { kind: 'navigate', to: explorePath({ hostgroup }) },
        inspectTarget: { kind: 'group', selection: { hostgroup } },
        searchableText: `hostgroup host group ${hostgroup}`,
      }),
    ),
    ...groups.serviceGroups.map(
      (servicegroup): PaletteEntry => ({
        key: `servicegroup:${servicegroup}`,
        section: 'groups',
        kind: 'servicegroup',
        title: servicegroup,
        subtitle: phrase('Service group'),
        target: { kind: 'navigate', to: explorePath({ servicegroup }) },
        inspectTarget: { kind: 'group', selection: { servicegroup } },
        searchableText: `servicegroup service group ${servicegroup}`,
      }),
    ),
  ];
}

function buildDashboardEntries(dashboards: readonly SavedView[]): readonly PaletteEntry[] {
  return dashboards
    .filter((view) => view.kind === 'portal')
    .map(
      (view): PaletteEntry => ({
        key: `dashboard:${view.id}`,
        section: 'dashboards',
        kind: 'dashboard',
        title: view.name,
        subtitle: view.owner,
        target: { kind: 'navigate', to: `/portals?view=${encodeURIComponent(view.id)}` },
        searchableText: `dashboard portal ${view.name} ${view.owner}`,
      }),
    );
}

function buildProblemEntries(problems: readonly ProblemSummary[]): readonly PaletteEntry[] {
  return problems.map((p): PaletteEntry => {
    const label = p.service_desc ? `${p.host_name} / ${p.service_desc}` : p.host_name;
    return {
      key: `problem:${p.object_type}:${p.host_name}/${p.service_desc ?? ''}`,
      section: 'problems',
      kind: 'problem',
      title: label,
      subtitle: p.output || p.realm,
      state: p.state,
      target: { kind: 'navigate', to: objectPath(p.host_name, p.service_desc) },
      inspectTarget: inspectObject(p.host_name, p.service_desc),
      searchableText: `${label} ${p.realm} ${p.state} ${p.output}`,
    };
  });
}

function buildPageEntries(navItems: readonly PaletteNavItem[]): readonly PaletteEntry[] {
  return navItems.map(
    (item): PaletteEntry => ({
      key: `page:${item.to}`,
      section: 'pages',
      kind: 'page',
      title: item.translatedLabel,
      subtitle: item.to,
      target: { kind: 'navigate', to: item.to },
      searchableText: `${item.translatedLabel} ${item.to}`,
    }),
  );
}

function buildHostEntries(hosts: readonly HostStatus[]): readonly PaletteEntry[] {
  return hosts.map(
    (h): PaletteEntry => ({
      key: `host:${h.name}`,
      section: 'hosts',
      kind: 'host',
      title: h.name,
      subtitle: h.address || h.realm,
      state: hostStateName(h.state),
      target: { kind: 'navigate', to: `/hosts/${encodeURIComponent(h.name)}` },
      inspectTarget: inspectObject(h.name),
      searchableText: `${h.name} ${h.alias} ${h.address} ${h.realm}`,
    }),
  );
}

function buildServiceEntries(services: readonly ServiceStatus[]): readonly PaletteEntry[] {
  return services.map(
    (s): PaletteEntry => ({
      key: `service:${s.host_name}/${s.description}`,
      section: 'services',
      kind: 'service',
      title: `${s.host_name} / ${s.description}`,
      subtitle: s.realm || s.output,
      state: serviceStateName(s.state),
      target: {
        kind: 'navigate',
        to: `/services/${encodeURIComponent(s.host_name)}/${encodeURIComponent(s.description)}`,
      },
      inspectTarget: inspectObject(s.host_name, s.description),
      searchableText: `${s.host_name} ${s.description} ${s.realm} ${s.output}`,
    }),
  );
}

function buildRecentEntries(recent: readonly RecentPaletteItem[]): readonly PaletteEntry[] {
  return recent.map((item): PaletteEntry => {
    const inspectTarget = item.inspectEncoded ? parseTarget(item.inspectEncoded) ?? undefined : undefined;
    return {
      key: `recent:${item.key}`,
      section: 'recent',
      kind: item.kind,
      title: item.title,
      subtitle: item.subtitle,
      target: { kind: 'navigate', to: item.to },
      ...(inspectTarget ? { inspectTarget } : {}),
    };
  });
}

function pushSection(
  sections: PaletteSection[],
  id: PaletteSectionId,
  items: readonly PaletteEntry[],
): void {
  if (items.length === 0) return;
  sections.push({
    id,
    label: PALETTE_SECTION_LABELS[id],
    items,
  });
}

/**
 * Pure section builder & ranker for the Operator Command Palette.
 */
export function buildPaletteSections(input: BuildPaletteSectionsInput): readonly PaletteSection[] {
  const parsed = parsePaletteQuery(input.query);
  const sections: PaletteSection[] = [];

  switch (parsed.mode) {
    case 'actions': {
      const matched = rankEntries(
        buildQuickActions(input.actions),
        parsed.term,
        input.translate,
      );
      pushSection(sections, 'actions', matched);
      return sections;
    }
    case 'problems': {
      // Server already filtered by `q`, rank client-side so exact/prefix hosts surface first.
      const matched = rankEntries(
        buildProblemEntries(input.problems),
        parsed.term,
        input.translate,
      );
      pushSection(sections, 'problems', matched);
      return sections;
    }
    case 'groups': {
      const matched = rankEntries(
        buildGroupEntries(input.groups),
        parsed.term,
        input.translate,
        24,
      );
      pushSection(sections, 'groups', matched);
      return sections;
    }
    case 'dashboards': {
      const matched = rankEntries(
        buildDashboardEntries(input.dashboards),
        parsed.term,
        input.translate,
        20,
      );
      pushSection(sections, 'dashboards', matched);
      return sections;
    }
    case 'all': {
      if (!parsed.term) {
        pushSection(sections, 'recent', buildRecentEntries(input.recent));
        pushSection(sections, 'pages', buildPageEntries(input.navItems));
        pushSection(sections, 'dashboards', buildDashboardEntries(input.dashboards).slice(0, 5));
        pushSection(sections, 'actions', buildQuickActions(input.actions));
        return sections;
      }
      pushSection(
        sections,
        'pages',
        rankEntries(buildPageEntries(input.navItems), parsed.term, input.translate, 6),
      );
      pushSection(
        sections,
        'dashboards',
        rankEntries(buildDashboardEntries(input.dashboards), parsed.term, input.translate, 5),
      );
      pushSection(
        sections,
        'groups',
        rankEntries(buildGroupEntries(input.groups), parsed.term, input.translate, 6),
      );
      pushSection(sections, 'hosts', buildHostEntries(input.hosts));
      pushSection(sections, 'services', buildServiceEntries(input.services));
      pushSection(
        sections,
        'actions',
        rankEntries(buildQuickActions(input.actions), parsed.term, input.translate, 4),
      );
      return sections;
    }
    default:
      return assertNever(parsed.mode, 'PaletteMode');
  }
}

export function flattenPaletteSections(
  sections: readonly PaletteSection[],
): readonly PaletteEntry[] {
  const flat: PaletteEntry[] = [];
  for (const section of sections) {
    for (const item of section.items) {
      flat.push(item);
    }
  }
  return flat;
}

const VALID_RECENT_KINDS: ReadonlySet<string> = new Set<RecentPaletteItem['kind']>([
  'problem',
  'page',
  'dashboard',
  'realm',
  'hostgroup',
  'servicegroup',
  'host',
  'service',
]);

function isRecentKind(value: unknown): value is RecentPaletteItem['kind'] {
  return typeof value === 'string' && VALID_RECENT_KINDS.has(value);
}

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/**
 * Safely parses persisted recent palette items from JSON without unchecked casts.
 * Enforces leading-slash internal paths (Rule 5 URL allowlist).
 */
export function parseRecentItems(raw: string | null): readonly RecentPaletteItem[] {
  if (!raw) return [];
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return [];
  }
  if (!Array.isArray(parsed)) return [];
  const items: RecentPaletteItem[] = [];
  const seen = new Set<string>();
  for (const entry of parsed) {
    if (!isPlainRecord(entry)) continue;
    const { key, kind, title, subtitle, to, inspectEncoded } = entry;
    if (
      typeof key !== 'string' ||
      !key ||
      !isRecentKind(kind) ||
      typeof title !== 'string' ||
      !title ||
      typeof to !== 'string' ||
      !to.startsWith('/') ||
      to.startsWith('//')
    ) {
      continue;
    }
    if (seen.has(key)) continue;
    seen.add(key);
    const validInspect =
      typeof inspectEncoded === 'string' && parseTarget(inspectEncoded) !== null
        ? inspectEncoded
        : undefined;
    items.push({
      key,
      kind,
      title,
      ...(typeof subtitle === 'string' && subtitle ? { subtitle } : {}),
      to,
      ...(validInspect ? { inspectEncoded: validInspect } : {}),
    });
    if (items.length >= MAX_RECENT_ITEMS) break;
  }
  return items;
}

export function recentItemFromEntry(
  entry: PaletteEntry,
  translate: (text: DisplayText) => string,
): RecentPaletteItem | null {
  if (entry.kind === 'action' || entry.target.kind !== 'navigate') return null;
  const canonicalKey = entry.key.startsWith('recent:') ? entry.key.slice('recent:'.length) : entry.key;
  const subtitle = entry.subtitle !== undefined ? translate(entry.subtitle) : undefined;
  return {
    key: canonicalKey,
    kind: entry.kind,
    title: translate(entry.title),
    ...(subtitle ? { subtitle } : {}),
    to: entry.target.to,
    ...(entry.inspectTarget ? { inspectEncoded: encodeTarget(entry.inspectTarget) } : {}),
  };
}

export function recordRecentItem(
  existing: readonly RecentPaletteItem[],
  item: RecentPaletteItem,
  maxItems = MAX_RECENT_ITEMS,
): readonly RecentPaletteItem[] {
  const deduped = existing.filter((entry) => entry.key !== item.key);
  return [item, ...deduped].slice(0, maxItems);
}

export function serializeRecentItems(items: readonly RecentPaletteItem[]): string {
  return JSON.stringify(items.slice(0, MAX_RECENT_ITEMS));
}
