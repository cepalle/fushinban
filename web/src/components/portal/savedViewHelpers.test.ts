// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { SavedView } from '../../api/enterprise';
import {
  canDeleteView,
  canEditView,
  hasFilters,
  isViewApplied,
  launchPathFor,
  savedFiltersFor,
  savedViewsOf,
  viewKindLabel,
  type FilteredPage,
} from './savedViewHelpers';

function view(patch: Partial<SavedView>): SavedView {
  return {
    id: 'v1',
    name: 'view',
    kind: 'list',
    owner: 'alice',
    shared: false,
    filters: {},
    layout: {},
    created_at: '2027-01-01T00:00:00Z',
    updated_at: '2027-01-01T00:00:00Z',
    ...patch,
  };
}

describe('saved filters', () => {
  it.each<[FilteredPage, string]>([
    ['hosts', 'Hosts'],
    ['services', 'Services'],
    ['problems', 'Root Problems'],
    ['events', 'Event Console'],
    ['explore', 'Explorer'],
  ])('opens %s again with the same filters', (page, label) => {
    const search = '?q=web+01&state=DOWN&sort=name';
    const saved = view(savedFiltersFor(page, search));
    expect(launchPathFor(saved)).toBe(`/${page}${search}`);
    expect(viewKindLabel(saved)).toBe(label);
    expect(isViewApplied(saved, '?sort=name&state=DOWN&q=web%2001')).toBe(true);
    expect(isViewApplied(saved, '?state=DOWN')).toBe(false);
  });

  it('still opens the services for a list saved before the other lists existed', () => {
    expect(launchPathFor(view({ filters: { realm: 'Europe' } }))).toBe('/services?realm=Europe');
  });

  it('lists the views of a page, those of the user first', () => {
    const views = [
      view({ id: 'other', name: 'a', owner: 'bob', filters: { list: 'hosts' } }),
      view({ id: 'mine-z', name: 'z', filters: { list: 'hosts' } }),
      view({ id: 'mine-b', name: 'b', filters: { list: 'hosts' } }),
      view({ id: 'services', filters: {} }),
      view({ id: 'portal', kind: 'portal' }),
    ];
    expect(savedViewsOf(views, 'hosts', 'alice').map((v) => v.id)).toEqual([
      'mine-b',
      'mine-z',
      'other',
    ]);
    expect(savedViewsOf(views, 'services', 'alice').map((v) => v.id)).toEqual(['services']);
  });
});

describe('the details open beside a list', () => {
  it('are not one of its filters', () => {
    const search = '?q=web&inspect=object%3Fhost%3Dweb-1';
    expect(savedFiltersFor('hosts', search).filters).toEqual({ q: 'web', list: 'hosts' });
    expect(isViewApplied(view({ filters: { q: 'web', list: 'hosts' } }), search)).toBe(true);
    expect(hasFilters('?inspect=object%3Fhost%3Dweb-1')).toBe(false);
    expect(hasFilters(search)).toBe(true);
  });
});

describe('who changes a dashboard', () => {
  const bob = { username: 'bob', role: 'operator' as const };

  it('is its owner, an administrator, or those it is shared with for that', () => {
    expect(canEditView(view({ owner: 'bob' }), bob)).toBe(true);
    expect(canEditView(view({}), { username: 'root', role: 'admin' })).toBe(true);
    expect(canEditView(view({ share_scope: 'all', share_access: 'edit' }), bob)).toBe(true);
    expect(canEditView(view({ share_scope: 'all', share_access: 'view' }), bob)).toBe(false);
    expect(canEditView(view({ share_scope: 'private', share_access: 'edit' }), bob)).toBe(false);
    expect(canDeleteView(view({ share_scope: 'all', share_access: 'edit' }), bob)).toBe(false);
  });
});
