// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  SavedView,
  SavedViewKind,
  ShareAccess,
  ShareScope,
} from '../../api/enterprise';
import { assertNever } from '../../utils/assertNever';

export function isSavedViewKind(value: string): value is SavedViewKind {
  return value === 'portal' || value === 'weather' || value === 'events' || value === 'list';
}

export function isShareScope(value: string): value is ShareScope {
  return value === 'private' || value === 'groups' || value === 'all';
}

export function isShareAccess(value: string): value is ShareAccess {
  return value === 'view' || value === 'edit';
}

export function launchPathFor(view: SavedView): string {
  const f = view.filters;
  const qs = new URLSearchParams();
  for (const [k, v] of Object.entries(f)) {
    if (typeof v === 'string' && v.trim()) qs.set(k, v.trim());
  }
  const suffix = qs.toString() ? `?${qs.toString()}` : '';
  switch (view.kind) {
    case 'weather':
      return `/weather${suffix}`;
    case 'events':
      return `/events${suffix}`;
    case 'list':
      return `/services${suffix}`;
    case 'portal':
      return `/portals?view=${encodeURIComponent(view.id)}`;
    default:
      return assertNever(view.kind, 'SavedViewKind');
  }
}

function shareAccessLabel(access: ShareAccess): string {
  switch (access) {
    case 'view':
      return 'view';
    case 'edit':
      return 'edit';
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
      return 'Private';
    case 'groups': {
      const groups = (view.share_groups ?? []).join(', ');
      return `Groups: ${groups || 'team'} (${accessText})`;
    }
    case 'all':
      return `All teams (${accessText})`;
    default:
      return assertNever(scope, 'ShareScope');
  }
}
