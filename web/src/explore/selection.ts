// SPDX-License-Identifier: AGPL-3.0-or-later

import { type Message, msg, t } from '../i18n/i18n';
import type { ExploreLevel } from '../api/explore';
import type { GroupDowntimeTargetType } from '../api/types';
import { assertNever } from '../utils/assertNever';

/**
 * A part of the installation, by where its objects belong: the whole of it when empty. The same
 * selection follows the user from a dashboard to the explorer, the lists and the side panel.
 */
export interface Selection {
  readonly realm?: string;
  readonly hostgroup?: string;
  readonly servicegroup?: string;
  readonly check?: string;
  readonly business_impact?: string;
  readonly host?: string;
}

export const SELECTION_FIELDS = [
  'realm',
  'hostgroup',
  'servicegroup',
  'business_impact',
  'check',
  'host',
] as const satisfies readonly (keyof Selection)[];
export type SelectionField = (typeof SELECTION_FIELDS)[number];

/** The name the server gives to what belongs to no group. */
const UNGROUPED = 'ungrouped';

export const LEVEL_LABELS: Readonly<Record<ExploreLevel, Message>> = {
  realm: msg('Realms'),
  hostgroup: msg('Host groups'),
  servicegroup: msg('Service groups'),
  business_impact: msg('Business impacts'),
  check: msg('Checks'),
  host: msg('Hosts'),
  service: msg('Services'),
};

export const FIELD_LABELS: Readonly<Record<SelectionField, Message>> = {
  realm: msg('Realm'),
  hostgroup: msg('Host group'),
  servicegroup: msg('Service group'),
  business_impact: msg('Business impact'),
  check: msg('Check'),
  host: msg('Host'),
};

/** Keeps the known fields that hold something: what comes from an address is not to be trusted. */
export function cleanSelection(raw: Readonly<Record<string, unknown>>): Selection {
  const out: { [K in SelectionField]?: string } = {};
  for (const field of SELECTION_FIELDS) {
    const value = raw[field];
    if (typeof value === 'string' && value.trim() !== '') out[field] = value.trim();
  }
  return out;
}

export function selectionFromParams(params: URLSearchParams): Selection {
  return cleanSelection(Object.fromEntries(params));
}

export function selectionParams(selection: Selection): Record<SelectionField, string | undefined> {
  return {
    realm: selection.realm || undefined,
    hostgroup: selection.hostgroup || undefined,
    servicegroup: selection.servicegroup || undefined,
    business_impact: selection.business_impact || undefined,
    check: selection.check || undefined,
    host: selection.host || undefined,
  };
}

export function isEmptySelection(selection: Selection): boolean {
  return SELECTION_FIELDS.every((field) => !selection[field]);
}

/** The most precise field of a selection, which names it. */
export function deepestField(selection: Selection): SelectionField | undefined {
  return [...SELECTION_FIELDS].reverse().find((field) => selection[field]);
}

/** What both selections hold in common: fields of `inner` win, as it is the more precise one. */
export function combineSelections(outer: Selection, inner: Selection): Selection {
  return cleanSelection({ ...cleanSelection({ ...outer }), ...cleanSelection({ ...inner }) });
}

/** The selection of one element of a level. */
export function narrowSelection(selection: Selection, level: ExploreLevel, key: string): Selection {
  if (level === 'service') return selection;
  return { ...selection, [level]: key };
}

/**
 * The level to look at next, inside an element of `level`: the nearest one that still groups
 * things, hosts before services.
 */
export function levelBelow(level: ExploreLevel, selection: Selection): ExploreLevel {
  switch (level) {
    case 'realm':
      return selection.hostgroup ? 'host' : 'hostgroup';
    case 'hostgroup':
    case 'business_impact':
      return 'host';
    case 'servicegroup':
      return selection.check ? 'host' : 'check';
    case 'check':
    case 'host':
    case 'service':
      return 'service';
  }
}

/** The levels worth a look within a selection: those it already settles are left out. */
export function levelsWithin(selection: Selection): readonly ExploreLevel[] {
  const all: readonly ExploreLevel[] = [
    'realm',
    'hostgroup',
    'servicegroup',
    'business_impact',
    'check',
    'host',
    'service',
  ];
  return all.filter((level) => {
    if (level === 'service') return true;
    if (selection[level]) return false;
    // A host belongs to one realm.
    return !(selection.host && (level === 'realm' || level === 'hostgroup'));
  });
}

/** Names an element of a level as it is shown: the server names what belongs to no group. */
export function elementLabel(level: ExploreLevel | SelectionField, key: string): string {
  if (level === 'business_impact') return t('Business impact {value}', { value: key });
  if (key === UNGROUPED && (level === 'hostgroup' || level === 'servicegroup')) return t('No group');
  return key;
}

/** Names a whole selection: "Paris › web". */
export function selectionLabel(selection: Selection): string {
  const parts = SELECTION_FIELDS.flatMap((field) => {
    const value = selection[field];
    return value ? [elementLabel(field, value)] : [];
  });
  return parts.length === 0 ? t('Whole installation') : parts.join(' › ');
}

export interface ExploreAddressOptions {
  readonly level?: ExploreLevel;
  readonly show?: string;
  readonly state?: string;
}

/** Address of the explorer on a selection. */
export function explorePath(selection: Selection, options: ExploreAddressOptions = {}): string {
  const params = new URLSearchParams();
  if (options.level) params.set('by', options.level);
  for (const field of SELECTION_FIELDS) {
    const value = selection[field];
    if (value) params.set(field, value);
  }
  if (options.show && options.show !== 'all') params.set('show', options.show);
  if (options.state) params.set('state', options.state);
  const search = params.toString();
  return search ? `/explore?${search}` : '/explore';
}

export interface ProblemsPathOptions {
  readonly symptom?: string;
  readonly unhandled?: boolean;
  readonly handled?: boolean;
}

/** Address of the root problems of a selection. */
export function problemsPath(
  selection: Selection,
  symptomOrOptions?: string | ProblemsPathOptions,
): string {
  const params = new URLSearchParams();
  for (const field of SELECTION_FIELDS) {
    const value = selection[field];
    if (value) params.set(field, value);
  }
  if (typeof symptomOrOptions === 'string') {
    if (symptomOrOptions) params.set('symptom', symptomOrOptions);
  } else if (symptomOrOptions) {
    if (symptomOrOptions.symptom) params.set('symptom', symptomOrOptions.symptom);
    if (symptomOrOptions.unhandled) params.set('unhandled', 'true');
    if (symptomOrOptions.handled) params.set('handled', 'true');
  }
  const search = params.toString();
  return search ? `/problems?${search}` : '/problems';
}

export interface GroupDowntimeTarget {
  readonly targetType: GroupDowntimeTargetType;
  readonly targetName: string;
  readonly includeServices: boolean;
}

/**
 * Resolves a `POST /api/v1/downtimes/group` target when `selection` represents a single
 * real hostgroup, servicegroup, or realm (excluding synthetic `ungrouped` and compound scopes).
 */
export function resolveGroupDowntimeTarget(selection: Selection): GroupDowntimeTarget | null {
  const active = SELECTION_FIELDS.flatMap((field) => {
    const value = selection[field]?.trim();
    return value ? [{ field, value }] : [];
  });
  if (active.length !== 1) return null;
  const only = active[0];
  if (!only) return null;
  switch (only.field) {
    case 'hostgroup':
      if (only.value === UNGROUPED) return null;
      return { targetType: 'hostgroup', targetName: only.value, includeServices: true };
    case 'servicegroup':
      if (only.value === UNGROUPED) return null;
      return { targetType: 'servicegroup', targetName: only.value, includeServices: false };
    case 'realm':
      return { targetType: 'realm', targetName: only.value, includeServices: true };
    case 'business_impact':
    case 'check':
    case 'host':
      return null;
    default:
      return assertNever(only.field, 'SelectionField');
  }
}
