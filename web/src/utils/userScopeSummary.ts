// SPDX-License-Identifier: AGPL-3.0-or-later

import type { AuthUser, UserRole } from '../api/types';
import { type Phrase, phrase } from '../i18n/i18n';
import { assertNever } from './assertNever';

export type UserRoleFilter = 'all' | UserRole;

/** Filters cluster users by optional role filter and search text across username, display name, and contact scope. */
export function filterUsers(
  users: readonly AuthUser[],
  roleFilter: UserRoleFilter,
  query: string,
): AuthUser[] {
  const needle = query.trim().toLowerCase();
  return users.filter((u) => {
    if (roleFilter !== 'all' && u.role !== roleFilter) return false;
    if (!needle) return true;
    return (
      u.username.toLowerCase().includes(needle) ||
      u.display_name.toLowerCase().includes(needle) ||
      (u.contact_name ?? '').toLowerCase().includes(needle) ||
      u.role.toLowerCase().includes(needle)
    );
  });
}

export interface EffectiveScopeDescription {
  readonly scopeSummary: Phrase;
  readonly configSummary: Phrase;
  readonly delegationDisabled: boolean;
  readonly delegationReason: Phrase | null;
}

/**
 * Pure RBAC policy summary explaining what a user's selected role, contact scope,
 * and delegated config flag permit, and whether delegated config editing is applicable.
 */
export function describeEffectiveScope(
  role: UserRole,
  contactName: string,
  canManageConfig: boolean,
): EffectiveScopeDescription {
  const contact = contactName.trim();

  switch (role) {
    case 'admin':
      return {
        scopeSummary: contact
          ? phrase('Unrestricted administrator access (contact scope "{contact}" does not restrict admin actions).', {
              contact,
            })
          : phrase('Unrestricted administrator access across all hosts, services, users, and cluster settings.'),
        configSummary: phrase('Full configuration editing, hot reload, packs, discovery, and retention control.'),
        delegationDisabled: true,
        delegationReason: phrase('Admins already have full configuration editing access.'),
      };
    case 'operator': {
      const delegationDisabled = contact === '';
      return {
        scopeSummary: contact
          ? phrase('Operator commands (recheck, ack, downtime, comments) scoped to hosts/services assigned to contact "{contact}".', {
              contact,
            })
          : phrase('Operator commands (recheck, ack, downtime, comments) across all monitored hosts and services.'),
        configSummary:
          !delegationDisabled && canManageConfig
            ? phrase('Delegated config editing enabled for host/service files within contact "{contact}" scope.', {
                contact,
              })
            : phrase('Read-only configuration visibility (no .cfg editing rights).'),
        delegationDisabled,
        delegationReason: delegationDisabled
          ? phrase('Assign a contact scope first to enable delegated config editing.')
          : null,
      };
    }
    case 'viewer': {
      const delegationDisabled = contact === '';
      return {
        scopeSummary: contact
          ? phrase('Read-only monitoring visibility scoped to hosts/services assigned to contact "{contact}".', {
              contact,
            })
          : phrase('Read-only monitoring visibility across all hosts, services, topology, and history.'),
        configSummary:
          !delegationDisabled && canManageConfig
            ? phrase('Delegated config editing enabled for host/service files within contact "{contact}" scope.', {
                contact,
              })
            : phrase('No operational commands and no configuration editing rights.'),
        delegationDisabled,
        delegationReason: delegationDisabled
          ? phrase('Assign a contact scope first to enable delegated config editing.')
          : null,
      };
    }
    default:
      return assertNever(role, 'UserRole');
  }
}
