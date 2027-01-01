// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { pageName } from '../utils/pageTitle';
import {
  NAV_GROUPS,
  isNavItemActive,
  navGroupsFor,
  parseClosedGroups,
  toggleClosedGroup,
} from './navigation';

describe('navigation', () => {
  it('lists every page once, under the title its tab has', () => {
    const items = NAV_GROUPS.flatMap((group) => group.items);
    expect(new Set(items.map((item) => item.to)).size).toBe(items.length);
    for (const item of items) {
      expect(pageName(item.to)).toBe(item.label);
    }
  });

  it('shows the users to administrators only', () => {
    const paths = (isAdmin: boolean) =>
      navGroupsFor(isAdmin).flatMap((group) => group.items.map((item) => item.to));
    expect(paths(true)).toContain('/users');
    expect(paths(false)).not.toContain('/users');
  });

  it('finds the entry of a page below it', () => {
    expect(isNavItemActive('/hosts', '/hosts/web-01')).toBe(true);
    expect(isNavItemActive('/hosts', '/hosts-other')).toBe(false);
    expect(isNavItemActive('/', '/hosts')).toBe(false);
  });

  it('remembers the closed groups and ignores what it does not know', () => {
    expect(parseClosedGroups(null)).toEqual([]);
    expect(parseClosedGroups('administer,gone,monitor')).toEqual(['monitor', 'administer']);
    expect(toggleClosedGroup(['monitor'], 'monitor')).toEqual([]);
    expect(toggleClosedGroup([], 'monitor')).toEqual(['monitor']);
  });
});
