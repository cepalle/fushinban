// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useReducer } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ShieldAlert, UserPlus } from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import type { AuthUser, UserRole } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { RoleBadge } from '../components/users/RoleBadge';
import { UserModals } from '../components/users/UserModals';
import { UsersTable } from '../components/users/UsersTable';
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
  const users = usersData ?? [];

  const [modal, dispatchModal] = useReducer(usersModalReducer, INITIAL_USERS_MODAL_MODEL);

  const closeModal = useCallback(() => {
    dispatchModal({ type: 'request_close' });
  }, []);

  const handleCreate = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (modal.tag !== 'create') return;
    const { username, displayName, role, contactName, canManageConfig, password } = modal;
    dispatchModal({ type: 'submit_start' });
    try {
      await api.createUser({
        username: username.trim(),
        display_name: displayName.trim() || username.trim(),
        role,
        ...(contactName.trim() ? { contact_name: contactName.trim() } : {}),
        ...(canManageConfig ? { can_manage_config: true } : {}),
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

  const handleUpdate = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (modal.tag !== 'edit') return;
    const { target, displayName, role, contactName, canManageConfig, password } = modal;
    dispatchModal({ type: 'submit_start' });
    try {
      const nextContact = contactName.trim();
      const prevContact = target.contact_name ?? '';
      await api.updateUser(target.id, {
        role,
        display_name: displayName.trim(),
        ...(nextContact !== prevContact ? { contact_name: nextContact } : {}),
        ...(canManageConfig !== Boolean(target.can_manage_config)
          ? { can_manage_config: canManageConfig }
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
          <UserPlus className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('New User')}
        </button>
      </div>

      <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
        {(['admin', 'operator', 'viewer'] as const).map((r) => (
          <div
            key={r}
            className="rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-1.5"
          >
            <div className="flex items-center justify-between">
              <RoleBadge role={r} />
              <span className="font-mono text-lg font-bold tabular-nums">{roleCounts[r]}</span>
            </div>
            <p className="text-xs text-slate-600 dark:text-slate-400">{t(ROLE_DESCRIPTIONS[r])}</p>
          </div>
        ))}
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
          users={users}
          onEdit={(target) => dispatchModal({ type: 'open_edit', target })}
          onDelete={(target) => dispatchModal({ type: 'open_delete', target })}
        />
      </QueryStateGuard>

      <UserModals
        modal={modal}
        dispatch={dispatchModal}
        onClose={closeModal}
        onCreate={(e) => {
          void handleCreate(e);
        }}
        onUpdate={(e) => {
          void handleUpdate(e);
        }}
        onDelete={() => {
          void handleDelete();
        }}
      />
    </div>
  );
};
