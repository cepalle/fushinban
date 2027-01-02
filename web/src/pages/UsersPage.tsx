// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useMemo, useReducer, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Search, ShieldAlert, UserPlus } from 'lucide-react';
import { ApiError, api, getErrorMessage } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import type { AuthUser, UserRole } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { RoleBadge } from '../components/users/RoleBadge';
import { UserModals } from '../components/users/UserModals';
import { UsersTable } from '../components/users/UsersTable';
import { filterUsers, type UserRoleFilter } from '../utils/userScopeSummary';
import {
  INITIAL_USERS_MODAL_MODEL,
  usersModalReducer,
  type UsersModalModel,
} from './usersModalMachine';
import { Trans } from '../i18n/Trans';
import { type Message, msg, t } from '../i18n/i18n';

export type { UsersModalModel };

const ROLE_DESCRIPTIONS: Record<UserRole, Message> = {
  admin: msg('Full cluster control, Arbiter hot reload, discovery scans & Users & RBAC management'),
  operator: msg('Force checks, acknowledgements, downtimes, comments & passive results'),
  viewer: msg('Read-only visibility across tactical overview, topology, history, config & Livestatus'),
};

export const UsersPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const isAdmin = user.role === 'admin';

  const {
    data: usersData,
    isLoading,
    isError: loadIsError,
    error: loadError,
    refetch: refetchUsers,
  } = useQuery({
    queryKey: queryKeys.users,
    queryFn: api.listUsers,
    enabled: isAdmin,
  });
  const users = useMemo(() => usersData ?? [], [usersData]);

  const { data: contactOptions = [] } = useQuery({
    queryKey: queryKeys.configContacts,
    queryFn: async () => {
      try {
        return await api.getConfigContacts();
      } catch (err) {
        if (err instanceof ApiError && (err.status === 404 || err.status === 405)) {
          return [];
        }
        return [];
      }
    },
    enabled: isAdmin,
  });

  const [roleFilter, setRoleFilter] = useState<UserRoleFilter>('all');
  const [search, setSearch] = useState('');
  const [modal, dispatchModal] = useReducer(usersModalReducer, INITIAL_USERS_MODAL_MODEL);

  const filteredUsers = useMemo(
    () => filterUsers(users, roleFilter, search),
    [users, roleFilter, search],
  );

  const closeModal = useCallback(() => {
    dispatchModal({ type: 'request_close' });
  }, []);

  const handleCreate = async (
    e: React.SubmitEvent<HTMLFormElement>,
    resolvedContactName?: string,
  ) => {
    e.preventDefault();
    if (modal.tag !== 'create') return;
    const { username, displayName, role, contactName, canManageConfig, password } = modal;
    const trimmedContact = (resolvedContactName ?? contactName).trim();
    const effectiveCanManageConfig =
      role !== 'admin' && trimmedContact !== '' && canManageConfig;
    dispatchModal({ type: 'submit_start' });
    try {
      await api.createUser({
        username: username.trim(),
        display_name: displayName.trim() || username.trim(),
        role,
        ...(trimmedContact ? { contact_name: trimmedContact } : {}),
        ...(effectiveCanManageConfig ? { can_manage_config: true } : {}),
        password,
      });
      await qc.invalidateQueries({ queryKey: queryKeys.users });
      dispatchModal({ type: 'submit_succeeded' });
    } catch (err) {
      dispatchModal({
        type: 'submit_failed',
        error: getErrorMessage(err, t('Failed to create user')),
      });
    }
  };

  const handleUpdate = async (
    e: React.SubmitEvent<HTMLFormElement>,
    resolvedContactName?: string,
  ) => {
    e.preventDefault();
    if (modal.tag !== 'edit') return;
    const { target, displayName, role, contactName, canManageConfig, password } = modal;
    const nextContact = (resolvedContactName ?? contactName).trim();
    const prevContact = target.contact_name ?? '';
    const effectiveCanManageConfig =
      role !== 'admin' && nextContact !== '' && canManageConfig;
    dispatchModal({ type: 'submit_start' });
    try {
      await api.updateUser(target.id, {
        role,
        display_name: displayName.trim(),
        ...(nextContact !== prevContact ? { contact_name: nextContact } : {}),
        ...(effectiveCanManageConfig !== Boolean(target.can_manage_config)
          ? { can_manage_config: effectiveCanManageConfig }
          : {}),
        ...(password.trim() ? { password } : {}),
      });
      await qc.invalidateQueries({ queryKey: queryKeys.users });
      dispatchModal({ type: 'submit_succeeded' });
    } catch (err) {
      dispatchModal({
        type: 'submit_failed',
        error: getErrorMessage(err, t('Failed to update user')),
      });
    }
  };

  const handleDelete = async () => {
    if (modal.tag !== 'delete') return;
    const targetId = modal.target.id;
    dispatchModal({ type: 'submit_start' });
    try {
      await api.deleteUser(targetId);
      await qc.invalidateQueries({ queryKey: queryKeys.users });
      dispatchModal({ type: 'submit_succeeded' });
    } catch (err) {
      dispatchModal({
        type: 'submit_failed',
        error: getErrorMessage(err, t('Failed to delete user')),
      });
    }
  };

  if (!isAdmin) {
    return (
      <div className="space-y-6">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('Users & RBAC')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Role-based access control and operator account management.')}
          </p>
        </div>

        <div className="rounded-2xl border border-amber-500/30 bg-amber-500/5 p-6 flex items-start gap-4">
          <div className="rounded-xl bg-amber-500/15 p-2.5 text-amber-800 dark:text-amber-400">
            <ShieldAlert className="h-5 w-5" aria-hidden="true" />
          </div>
          <div className="space-y-2">
            <h2 className="text-base font-semibold">{t('Administrator Access Required')}</h2>
            <p className="text-sm text-slate-600 dark:text-slate-400">
              <Trans
                message={msg('You are signed in as {name} with the {role} role. Managing accounts, role assignments, and password resets is restricted to {admin} users.')}
                values={{
                  name: (
                    <span className="font-mono font-semibold text-slate-900 dark:text-slate-200">
                      {user.username}
                    </span>
                  ),
                  role: <RoleBadge role={user.role} />,
                  admin: <span className="font-mono font-semibold">admin</span>,
                }}
              />
            </p>
          </div>
        </div>
      </div>
    );
  }

  const roleCounts: Record<UserRole, number> = {
    admin: users.filter((u) => u.role === 'admin').length,
    operator: users.filter((u) => u.role === 'operator').length,
    viewer: users.filter((u) => u.role === 'viewer').length,
  };

  const hasFilters = roleFilter !== 'all' || search.trim() !== '';

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('Users & RBAC')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Manage cluster accounts, role-based access levels, and operator credentials.')}
          </p>
        </div>
        <button
          type="button"
          onClick={() => dispatchModal({ type: 'open_create' })}
          className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800"
        >
          <UserPlus className="h-3.5 w-3.5" aria-hidden="true" /> {t('New User')}
        </button>
      </div>

      <div
        role="group"
        aria-label={t('Filter users by role')}
        className="grid grid-cols-1 gap-3 md:grid-cols-3"
      >
        {(['admin', 'operator', 'viewer'] as const).map((r) => {
          const active = roleFilter === r;
          return (
            <button
              key={r}
              type="button"
              aria-pressed={active}
              onClick={() => setRoleFilter((prev) => (prev === r ? 'all' : r))}
              className={`rounded-xl border p-4 text-left space-y-1.5 transition-colors ${
                active
                  ? 'border-sky-500 bg-sky-500/10 ring-1 ring-sky-500 dark:bg-sky-500/15'
                  : 'border-slate-200 bg-white hover:border-sky-500/50 dark:border-slate-800 dark:bg-slate-900/70'
              }`}
            >
              <div className="flex items-center justify-between">
                <RoleBadge role={r} />
                <span className="font-mono text-lg font-bold tabular-nums">{roleCounts[r]}</span>
              </div>
              <p className="text-xs text-slate-600 dark:text-slate-400">{t(ROLE_DESCRIPTIONS[r])}</p>
            </button>
          );
        })}
      </div>

      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="relative w-full max-w-sm">
          <Search
            className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-slate-400"
            aria-hidden="true"
          />
          <input
            type="search"
            aria-label={t('Search users')}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder={t('Filter by username, name, or contact…')}
            className="h-8 w-full rounded-lg border border-slate-300 bg-white pl-8 pr-3 text-xs focus:border-sky-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900"
          />
        </div>
        {hasFilters && (
          <div className="flex items-center gap-3 text-xs">
            <span className="font-mono text-slate-600 tabular-nums dark:text-slate-400">
              {t('Showing {shown} of {total} users', {
                shown: filteredUsers.length,
                total: users.length,
              })}
            </span>
            <button
              type="button"
              onClick={() => {
                setRoleFilter('all');
                setSearch('');
              }}
              className="font-medium text-sky-700 hover:underline dark:text-sky-400"
            >
              {t('Clear filters')}
            </button>
          </div>
        )}
      </div>

      <QueryStateGuard
        isLoading={isLoading}
        isError={loadIsError}
        error={loadError}
        hasData={usersData !== undefined}
        loadingLabel={t('Loading users…')}
        title={t('Unable to load cluster users')}
        onRetry={() => void refetchUsers()}
      >
        <UsersTable
          currentUser={user}
          users={filteredUsers}
          emptyLabel={hasFilters ? t('No users match the active filters.') : undefined}
          onEdit={(target) => dispatchModal({ type: 'open_edit', target })}
          onDelete={(target) => dispatchModal({ type: 'open_delete', target })}
        />
      </QueryStateGuard>

      <UserModals
        modal={modal}
        contactOptions={contactOptions}
        dispatch={dispatchModal}
        onClose={closeModal}
        onCreate={(e, resolvedContact) => {
          void handleCreate(e, resolvedContact);
        }}
        onUpdate={(e, resolvedContact) => {
          void handleUpdate(e, resolvedContact);
        }}
        onDelete={() => {
          void handleDelete();
        }}
      />
    </div>
  );
};
