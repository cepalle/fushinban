// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Pencil, Shield, ShieldAlert, Trash2, UserPlus, Users, X } from 'lucide-react';
import { api } from '../api/client';
import type { AuthUser, UserRole } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { useFocusTrap } from '../hooks/useFocusTrap';

const roleBadgeStyles: Record<UserRole, string> = {
  admin: 'border-violet-500/35 bg-violet-500/15 text-violet-700 dark:text-violet-300',
  operator: 'border-sky-500/35 bg-sky-500/15 text-sky-700 dark:text-sky-300',
  viewer: 'border-slate-400/35 bg-slate-500/15 text-slate-700 dark:text-slate-300',
};

const roleDescriptions: Record<UserRole, string> = {
  admin: 'Full cluster control, Arbiter hot reload, discovery scans & Users & RBAC management',
  operator: 'Force checks, acknowledgements, downtimes, comments & passive results',
  viewer: 'Read-only visibility across tactical overview, topology, history, config & Livestatus',
};

function isUserRole(value: string): value is UserRole {
  return value === 'admin' || value === 'operator' || value === 'viewer';
}

const RoleBadge: React.FC<{ role: UserRole }> = ({ role }) => (
  <span
    className={`inline-flex items-center rounded-md border px-2 py-0.5 font-mono text-[11px] font-semibold uppercase tracking-wide ${roleBadgeStyles[role]}`}
  >
    {role}
  </span>
);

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
    queryKey: ['users'],
    queryFn: api.listUsers,
    enabled: isAdmin,
  });
  const users = usersData ?? [];

  const [createOpen, setCreateOpen] = useState(false);
  const [newUsername, setNewUsername] = useState('');
  const [newDisplayName, setNewDisplayName] = useState('');
  const [newRole, setNewRole] = useState<UserRole>('viewer');
  const [newContactName, setNewContactName] = useState('');
  const [newCanManageConfig, setNewCanManageConfig] = useState(false);
  const [newPassword, setNewPassword] = useState('');

  const [editing, setEditing] = useState<AuthUser | null>(null);
  const [editDisplayName, setEditDisplayName] = useState('');
  const [editRole, setEditRole] = useState<UserRole>('viewer');
  const [editContactName, setEditContactName] = useState('');
  const [editCanManageConfig, setEditCanManageConfig] = useState(false);
  const [editPassword, setEditPassword] = useState('');

  const [deleting, setDeleting] = useState<AuthUser | null>(null);

  const [busy, setBusy] = useState(false);
  const [modalError, setModalError] = useState('');

  const createModalRef = useRef<HTMLDivElement | null>(null);
  const editModalRef = useRef<HTMLDivElement | null>(null);
  const deleteModalRef = useRef<HTMLDivElement | null>(null);

  const closeCreate = useCallback(() => {
    if (!busy) setCreateOpen(false);
  }, [busy]);
  const closeEdit = useCallback(() => {
    if (!busy) setEditing(null);
  }, [busy]);
  const closeDelete = useCallback(() => {
    if (!busy) setDeleting(null);
  }, [busy]);

  useFocusTrap(createModalRef, createOpen, closeCreate);
  useFocusTrap(editModalRef, Boolean(editing), closeEdit);
  useFocusTrap(deleteModalRef, Boolean(deleting), closeDelete);

  const openCreate = () => {
    setNewUsername('');
    setNewDisplayName('');
    setNewRole('viewer');
    setNewContactName('');
    setNewCanManageConfig(false);
    setNewPassword('');
    setModalError('');
    setCreateOpen(true);
  };

  const openEdit = (target: AuthUser) => {
    setEditing(target);
    setEditDisplayName(target.display_name);
    setEditRole(target.role);
    setEditContactName(target.contact_name ?? '');
    setEditCanManageConfig(Boolean(target.can_manage_config));
    setEditPassword('');
    setModalError('');
  };

  const openDelete = (target: AuthUser) => {
    setDeleting(target);
    setModalError('');
  };

  const handleCreate = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    setBusy(true);
    setModalError('');
    try {
      await api.createUser({
        username: newUsername.trim(),
        display_name: newDisplayName.trim() || newUsername.trim(),
        role: newRole,
        ...(newContactName.trim() ? { contact_name: newContactName.trim() } : {}),
        ...(newCanManageConfig ? { can_manage_config: true } : {}),
        password: newPassword,
      });
      await qc.invalidateQueries({ queryKey: ['users'] });
      setCreateOpen(false);
    } catch (err) {
      setModalError(err instanceof Error ? err.message : 'Failed to create user');
    } finally {
      setBusy(false);
    }
  };

  const handleUpdate = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!editing) return;
    setBusy(true);
    setModalError('');
    try {
      const nextContact = editContactName.trim();
      const prevContact = editing.contact_name ?? '';
      await api.updateUser(editing.id, {
        role: editRole,
        display_name: editDisplayName.trim(),
        ...(nextContact !== prevContact ? { contact_name: nextContact } : {}),
        ...(editCanManageConfig !== Boolean(editing.can_manage_config)
          ? { can_manage_config: editCanManageConfig }
          : {}),
        ...(editPassword.trim() ? { password: editPassword } : {}),
      });
      await qc.invalidateQueries({ queryKey: ['users'] });
      setEditing(null);
    } catch (err) {
      setModalError(err instanceof Error ? err.message : 'Failed to update user');
    } finally {
      setBusy(false);
    }
  };

  const handleDelete = async () => {
    if (!deleting) return;
    setBusy(true);
    setModalError('');
    try {
      await api.deleteUser(deleting.id);
      await qc.invalidateQueries({ queryKey: ['users'] });
      setDeleting(null);
    } catch (err) {
      setModalError(err instanceof Error ? err.message : 'Failed to delete user');
    } finally {
      setBusy(false);
    }
  };

  if (!isAdmin) {
    return (
      <div className="space-y-6">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">Users &amp; RBAC</h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">
            Role-based access control and operator account management.
          </p>
        </div>

        <div className="rounded-2xl border border-amber-500/30 bg-amber-500/5 p-6 flex items-start gap-4">
          <div className="rounded-xl bg-amber-500/15 p-2.5 text-amber-600 dark:text-amber-400">
            <ShieldAlert className="h-5 w-5" />
          </div>
          <div className="space-y-2">
            <h2 className="text-base font-semibold">Administrator Access Required</h2>
            <p className="text-sm text-slate-600 dark:text-slate-400">
              You are signed in as <span className="font-mono font-semibold text-slate-900 dark:text-slate-200">{user.username}</span>{' '}
              with the <RoleBadge role={user.role} /> role. Managing accounts, role assignments, and password resets is restricted to{' '}
              <span className="font-mono font-semibold">admin</span> users.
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
          <h1 className="text-2xl font-bold tracking-tight">Users &amp; RBAC</h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">
            Manage cluster accounts, role-based access levels, and operator credentials.
          </p>
        </div>
        <button
          type="button"
          onClick={openCreate}
          className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-500"
        >
          <UserPlus className="h-3.5 w-3.5" /> New User
        </button>
      </div>

      <div className="grid gap-3 md:grid-cols-3">
        {(['admin', 'operator', 'viewer'] as const).map((r) => (
          <div
            key={r}
            className="rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-1.5"
          >
            <div className="flex items-center justify-between">
              <RoleBadge role={r} />
              <span className="font-mono text-lg font-bold tabular-nums">{roleCounts[r]}</span>
            </div>
            <p className="text-xs text-slate-500 dark:text-slate-400">{roleDescriptions[r]}</p>
          </div>
        ))}
      </div>

      <QueryStateGuard
        isLoading={isLoading}
        isError={loadIsError}
        error={loadError}
        hasData={usersData !== undefined}
        loadingLabel="Loading users…"
        title="Unable to load cluster users"
        onRetry={() => void refetchUsers()}
      >
      <div className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
        <table className="w-full text-left text-sm">
          <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
            <tr>
              <th className="px-4 py-3">Username</th>
              <th className="px-4 py-3">Display Name</th>
              <th className="px-4 py-3">Role</th>
              <th className="px-4 py-3">Contact Scope</th>
              <th className="px-4 py-3">Created</th>
              <th className="px-4 py-3 text-right">Actions</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
            {users.length === 0 ? (
              <tr>
                <td colSpan={6} className="px-4 py-8 text-center text-slate-400">
                  No users configured.
                </td>
              </tr>
            ) : (
              users.map((u) => {
                const isSelf = u.id === user.id || u.username === user.username;
                return (
                  <tr key={u.id} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                    <td className="px-4 py-3">
                      <div className="flex items-center gap-2">
                        <span className="font-mono text-xs font-bold text-slate-900 dark:text-slate-100">
                          {u.username}
                        </span>
                        {isSelf && (
                          <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-emerald-600 dark:text-emerald-400">
                            you
                          </span>
                        )}
                      </div>
                    </td>
                    <td className="px-4 py-3 text-xs text-slate-700 dark:text-slate-300">{u.display_name || '—'}</td>
                    <td className="px-4 py-3">
                      <RoleBadge role={u.role} />
                    </td>
                    <td className="px-4 py-3 font-mono text-xs text-slate-600 dark:text-slate-300">
                      {u.contact_name ? (
                        <span className="rounded bg-amber-500/15 px-1.5 py-0.5 text-[11px] font-medium text-amber-700 dark:text-amber-300">
                          {u.contact_name}
                        </span>
                      ) : (
                        <span className="text-slate-400">unrestricted</span>
                      )}
                    </td>
                    <td className="px-4 py-3 font-mono text-xs tabular-nums text-slate-500">
                      {u.created_at ? new Date(u.created_at).toLocaleString() : '—'}
                    </td>
                    <td className="px-4 py-3 text-right">
                      <div className="inline-flex items-center gap-1.5">
                        <button
                          type="button"
                          onClick={() => openEdit(u)}
                          className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-xs font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-800"
                        >
                          <Pencil className="h-3 w-3" /> Edit
                        </button>
                        <button
                          type="button"
                          disabled={isSelf}
                          title={isSelf ? 'Cannot delete your own account' : `Delete ${u.username}`}
                          onClick={() => openDelete(u)}
                          className="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 text-xs font-medium text-rose-600 dark:text-rose-300 hover:bg-rose-500/20 disabled:cursor-not-allowed disabled:opacity-40"
                        >
                          <Trash2 className="h-3 w-3" /> Delete
                        </button>
                      </div>
                    </td>
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      </div>
      </QueryStateGuard>

      {/* New User Modal */}
      {createOpen && (
        <div
          role="dialog"
          aria-modal="true"
          aria-labelledby="create-user-title"
          onClick={(e) => {
            if (e.target === e.currentTarget) closeCreate();
          }}
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4 backdrop-blur-xs"
        >
          <div
            ref={createModalRef}
            className="w-full max-w-md rounded-2xl border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 p-5 shadow-2xl"
          >
            <div className="mb-4 flex items-center justify-between">
              <div className="flex items-center gap-2">
                <Users className="h-4 w-4 text-sky-500" />
                <h3 id="create-user-title" className="text-base font-semibold">
                  New User
                </h3>
              </div>
              <button
                type="button"
                disabled={busy}
                onClick={closeCreate}
                className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
                aria-label="Close modal"
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            <form
              onSubmit={(e) => {
                void handleCreate(e);
              }}
              className="space-y-4"
            >
              <div>
                <label htmlFor="new-username" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
                  Username
                </label>
                <input
                  id="new-username"
                  value={newUsername}
                  onChange={(e) => setNewUsername(e.target.value)}
                  required
                  placeholder="jdoe"
                  className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 font-mono text-sm focus:border-sky-500 focus:outline-none"
                />
              </div>

              <div>
                <label htmlFor="new-display-name" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
                  Display Name
                </label>
                <input
                  id="new-display-name"
                  value={newDisplayName}
                  onChange={(e) => setNewDisplayName(e.target.value)}
                  required
                  placeholder="Jane Doe"
                  className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
                />
              </div>

              <div>
                <label htmlFor="new-role" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
                  Role
                </label>
                <select
                  id="new-role"
                  value={newRole}
                  onChange={(e) => {
                    if (isUserRole(e.target.value)) {
                      setNewRole(e.target.value);
                    }
                  }}
                  className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
                >
                  <option value="viewer">viewer</option>
                  <option value="operator">operator</option>
                  <option value="admin">admin</option>
                </select>
              </div>

              <div>
                <label htmlFor="new-contact-name" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
                  Contact scope (optional)
                </label>
                <input
                  id="new-contact-name"
                  value={newContactName}
                  onChange={(e) => setNewContactName(e.target.value)}
                  maxLength={128}
                  placeholder="oncall-sre"
                  className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 font-mono text-sm focus:border-sky-500 focus:outline-none"
                />
                <p className="mt-1 text-[11px] text-slate-500">
                  Restrict visibility to hosts/services assigned to this Shinken contact.
                </p>
              </div>

              <label className="flex items-start gap-2 rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-3 text-xs">
                <input
                  type="checkbox"
                  checked={newCanManageConfig}
                  onChange={(e) => setNewCanManageConfig(e.target.checked)}
                  className="mt-0.5"
                />
                <span>
                  <span className="font-semibold">Delegated config editing</span>
                  <span className="block text-[11px] text-slate-500">
                    Allows this contact-scoped user to edit host and service .cfg files within their own contact scope.
                  </span>
                </span>
              </label>

              <div>
                <label htmlFor="new-password" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
                  Password
                </label>
                <input
                  id="new-password"
                  type="password"
                  value={newPassword}
                  onChange={(e) => setNewPassword(e.target.value)}
                  required
                  minLength={8}
                  maxLength={72}
                  placeholder="Minimum 8 characters"
                  className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
                />
              </div>

              {modalError && (
                <div
                  role="alert"
                  className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-600 dark:text-rose-300"
                >
                  {modalError}
                </div>
              )}

              <div className="flex justify-end gap-2 pt-2">
                <button
                  type="button"
                  disabled={busy}
                  onClick={closeCreate}
                  className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  disabled={busy}
                  className="rounded-lg bg-sky-600 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
                >
                  {busy ? 'Creating…' : 'Create User'}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}

      {/* Edit User Modal */}
      {editing && (
        <div
          role="dialog"
          aria-modal="true"
          aria-labelledby="edit-user-title"
          onClick={(e) => {
            if (e.target === e.currentTarget) closeEdit();
          }}
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4 backdrop-blur-xs"
        >
          <div
            ref={editModalRef}
            className="w-full max-w-md rounded-2xl border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 p-5 shadow-2xl"
          >
            <div className="mb-4 flex items-center justify-between">
              <div className="flex items-center gap-2">
                <Shield className="h-4 w-4 text-sky-500" />
                <div>
                  <h3 id="edit-user-title" className="text-base font-semibold">
                    Edit User
                  </h3>
                  <p className="font-mono text-xs text-slate-500 dark:text-slate-400">{editing.username}</p>
                </div>
              </div>
              <button
                type="button"
                disabled={busy}
                onClick={closeEdit}
                className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
                aria-label="Close modal"
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            <form
              onSubmit={(e) => {
                void handleUpdate(e);
              }}
              className="space-y-4"
            >
              <div>
                <label htmlFor="edit-display-name" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
                  Display Name
                </label>
                <input
                  id="edit-display-name"
                  value={editDisplayName}
                  onChange={(e) => setEditDisplayName(e.target.value)}
                  required
                  className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
                />
              </div>

              <div>
                <label htmlFor="edit-role" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
                  Role
                </label>
                <select
                  id="edit-role"
                  value={editRole}
                  onChange={(e) => {
                    if (isUserRole(e.target.value)) {
                      setEditRole(e.target.value);
                    }
                  }}
                  className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
                >
                  <option value="viewer">viewer</option>
                  <option value="operator">operator</option>
                  <option value="admin">admin</option>
                </select>
              </div>

              <div>
                <label htmlFor="edit-contact-name" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
                  Contact scope (optional)
                </label>
                <input
                  id="edit-contact-name"
                  value={editContactName}
                  onChange={(e) => setEditContactName(e.target.value)}
                  maxLength={128}
                  placeholder="oncall-sre (leave blank for unrestricted)"
                  className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 font-mono text-sm focus:border-sky-500 focus:outline-none"
                />
                <p className="mt-1 text-[11px] text-slate-500">
                  Restrict visibility to hosts/services assigned to this Shinken contact.
                </p>
              </div>

              <label className="flex items-start gap-2 rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-3 text-xs">
                <input
                  type="checkbox"
                  checked={editCanManageConfig}
                  onChange={(e) => setEditCanManageConfig(e.target.checked)}
                  className="mt-0.5"
                />
                <span>
                  <span className="font-semibold">Delegated config editing</span>
                  <span className="block text-[11px] text-slate-500">
                    Allows this contact-scoped user to edit host and service .cfg files within their own contact scope.
                  </span>
                </span>
              </label>

              <div>
                <label htmlFor="edit-password" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
                  Reset Password (optional)
                </label>
                <input
                  id="edit-password"
                  type="password"
                  value={editPassword}
                  onChange={(e) => setEditPassword(e.target.value)}
                  minLength={8}
                  maxLength={72}
                  placeholder="Leave blank to keep current password (8–72 chars)"
                  className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
                />
              </div>

              {modalError && (
                <div
                  role="alert"
                  className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-600 dark:text-rose-300"
                >
                  {modalError}
                </div>
              )}

              <div className="flex justify-end gap-2 pt-2">
                <button
                  type="button"
                  disabled={busy}
                  onClick={closeEdit}
                  className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  disabled={busy}
                  className="rounded-lg bg-sky-600 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
                >
                  {busy ? 'Saving…' : 'Save Changes'}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}

      {/* Delete User Confirmation Modal */}
      {deleting && (
        <div
          role="dialog"
          aria-modal="true"
          aria-labelledby="delete-user-title"
          onClick={(e) => {
            if (e.target === e.currentTarget) closeDelete();
          }}
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4 backdrop-blur-xs"
        >
          <div
            ref={deleteModalRef}
            className="w-full max-w-sm rounded-2xl border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 p-5 shadow-2xl space-y-4"
          >
            <div className="flex items-center justify-between">
              <h3 id="delete-user-title" className="text-base font-semibold text-rose-600 dark:text-rose-400">
                Delete User
              </h3>
              <button
                type="button"
                disabled={busy}
                onClick={closeDelete}
                className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
                aria-label="Close modal"
              >
                <X className="h-4 w-4" />
              </button>
            </div>
            <p className="text-sm text-slate-600 dark:text-slate-300">
              Permanently remove user <span className="font-mono font-semibold">{deleting.username}</span>? Their active sessions will no longer be valid.
            </p>
            {modalError && (
              <div
                role="alert"
                className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-600 dark:text-rose-300"
              >
                {modalError}
              </div>
            )}
            <div className="flex justify-end gap-2">
              <button
                type="button"
                disabled={busy}
                onClick={closeDelete}
                className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
              >
                Cancel
              </button>
              <button
                type="button"
                disabled={busy}
                onClick={() => void handleDelete()}
                className="rounded-lg bg-rose-600 px-4 py-1.5 text-xs font-semibold text-white hover:bg-rose-500 disabled:opacity-50"
              >
                {busy ? 'Deleting…' : 'Confirm Delete'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
};
