// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  SavedView,
  SavedViewKind,
  ShareAccess,
  ShareScope,
} from '../../api/enterprise';
import { assertNever } from '../../utils/assertNever';
import { msg, t } from '../../i18n/i18n';

export function isSavedViewKind(value: string): value is SavedViewKind {
  return value === 'portal' || value === 'weather' || value === 'events' || value === 'list';
}

export function isShareScope(value: string): value is ShareScope {
  return value === 'private' || value === 'groups' || value === 'all';
}

export function isShareAccess(value: string): value is ShareAccess {
  return value === 'view' || value === 'edit';
}

/** Pages whose filters can be saved as a view. */
export type FilteredPage = 'hosts' | 'services' | 'problems' | 'events';

/**
 * Entry of the filters of a `list` view that says which list it opens. Every view saved before it
 * existed opens the services.
 */
const LIST_KEY = 'list';

function listOf(view: SavedView): 'hosts' | 'services' | 'problems' {
  const list = view.filters[LIST_KEY];
  return list === 'hosts' || list === 'problems' ? list : 'services';
}

function viewQuery(view: SavedView): URLSearchParams {
  const qs = new URLSearchParams();
  for (const [k, v] of Object.entries(view.filters)) {
    if (k !== LIST_KEY && typeof v === 'string' && v.trim()) qs.set(k, v.trim());
  }
  return qs;
}

/** What to store so that a view opens `page` with the filters of `search`. */
export function savedFiltersFor(
  page: FilteredPage,
  search: string,
): { readonly kind: SavedViewKind; readonly filters: Record<string, string> } {
  const filters = Object.fromEntries(new URLSearchParams(search));
  return page === 'events'
    ? { kind: 'events', filters }
    : { kind: 'list', filters: { ...filters, [LIST_KEY]: page } };
}

/** Views that open `page`: those of `username` first, then by name. */
export function savedViewsOf(
  views: readonly SavedView[],
  page: FilteredPage,
  username: string,
): SavedView[] {
  return views
    .filter((v) => (v.kind === 'list' ? listOf(v) === page : v.kind === page))
    .sort(
      (a, b) =>
        Number(b.owner === username) - Number(a.owner === username) ||
        a.name.localeCompare(b.name),
    );
}

/** Whether the filters of `search` are exactly those of a view, in any order. */
export function isViewApplied(view: SavedView, search: string): boolean {
  const current = new URLSearchParams(search);
  const saved = viewQuery(view);
  current.sort();
  saved.sort();
  return current.toString() === saved.toString();
}

const LIST_LABELS = {
  hosts: msg('Hosts'),
  services: msg('Services'),
  problems: msg('Root Problems'),
} as const;

/** What a view opens, in a few words. */
export function viewKindLabel(view: SavedView): string {
  switch (view.kind) {
    case 'portal':
      return t('Portal');
    case 'weather':
      return t('Service Weather');
    case 'events':
      return t('Event Console');
    case 'list':
      return t(LIST_LABELS[listOf(view)]);
    default:
      return assertNever(view.kind, 'SavedViewKind');
  }
}

export function launchPathFor(view: SavedView): string {
  const qs = viewQuery(view);
  const suffix = qs.toString() ? `?${qs.toString()}` : '';
  switch (view.kind) {
    case 'weather':
      return `/weather${suffix}`;
    case 'events':
      return `/events${suffix}`;
    case 'list':
      return `/${listOf(view)}${suffix}`;
    case 'portal':
      return `/portals?view=${encodeURIComponent(view.id)}`;
    default:
      return assertNever(view.kind, 'SavedViewKind');
  }
}

function shareAccessLabel(access: ShareAccess): string {
  switch (access) {
    case 'view':
      return t('view');
    case 'edit':
      return t('edit');
    default:
      return assertNever(access, 'ShareAccess');
  }
}

export function shareBadgeText(view: SavedView): string {
  const scope: ShareScope = view.share_scope ?? (view.shared ? 'all' : 'private');
  const access: ShareAccess = view.share_access ?? 'view';
  const accessText = shareAccessLabel(access);
  switch (scope) {
    case 'private':
      return t('Private');
    case 'groups': {
      const groups = (view.share_groups ?? []).join(', ');
      return t('Groups: {groups} ({access})', { groups: groups || t('team'), access: accessText });
    }
    case 'all':
      return t('All teams ({access})', { access: accessText });
    default:
      return assertNever(scope, 'ShareScope');
  }
}
