// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { AuthUser } from '../api/types';
import { show } from '../i18n/i18n';
import { describeEffectiveScope, filterUsers } from './userScopeSummary';

describe('userScopeSummary', () => {
  const users: AuthUser[] = [
    { id: 1, username: 'admin', display_name: 'Cluster Admin', role: 'admin' },
    {
      id: 2,
      username: 'alice',
      display_name: 'Alice Ops',
      role: 'operator',
      contact_name: 'team-web',
      can_manage_config: true,
    },
    { id: 3, username: 'bob', display_name: 'Bob Viewer', role: 'viewer' },
  ];

  it('filters users by role and search across username, display name, and contact scope', () => {
    expect(filterUsers(users, 'all', '')).toHaveLength(3);
    expect(filterUsers(users, 'operator', '').map((u) => u.username)).toEqual(['alice']);
    expect(filterUsers(users, 'all', 'team-web').map((u) => u.username)).toEqual(['alice']);
    expect(filterUsers(users, 'viewer', 'bob').map((u) => u.username)).toEqual(['bob']);
    expect(filterUsers(users, 'admin', 'bob')).toEqual([]);
  });

  it('describes effective RBAC scope and disables delegated config editing when invalid', () => {
    const adminScope = describeEffectiveScope('admin', 'team-web', true);
    expect(adminScope.delegationDisabled).toBe(true);
    expect(adminScope.delegationReason).not.toBeNull();
    expect(show(adminScope.scopeSummary)).toContain('Unrestricted administrator');

    const unscopedOp = describeEffectiveScope('operator', '', true);
    expect(unscopedOp.delegationDisabled).toBe(true);
    expect(show(unscopedOp.configSummary)).toContain('Read-only configuration');

    const scopedOp = describeEffectiveScope('operator', 'team-web', true);
    expect(scopedOp.delegationDisabled).toBe(false);
    expect(scopedOp.delegationReason).toBeNull();
    expect(show(scopedOp.scopeSummary)).toContain('team-web');
    expect(show(scopedOp.configSummary)).toContain('Delegated config editing enabled');

    const scopedViewer = describeEffectiveScope('viewer', 'team-db', false);
    expect(scopedViewer.delegationDisabled).toBe(false);
    expect(show(scopedViewer.scopeSummary)).toContain('Read-only monitoring');
    expect(show(scopedViewer.configSummary)).toContain('No operational commands');
  });
});
