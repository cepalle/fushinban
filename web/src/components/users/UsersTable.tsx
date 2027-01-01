// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Pencil, Trash2 } from 'lucide-react';
import type { AuthUser } from '../../api/types';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { RoleBadge } from './RoleBadge';
import { t } from '../../i18n/i18n';

interface UsersTableProps {
  currentUser: AuthUser;
  users: readonly AuthUser[];
  onEdit: (target: AuthUser) => void;
  onDelete: (target: AuthUser) => void;
}

export const UsersTable: React.FC<UsersTableProps> = ({
  currentUser,
  users,
  onEdit,
  onDelete,
}) => {
  const [dateFormat] = useDateFormat();

  return (
    <div tabIndex={0} className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
      <table className="card-table w-full text-left text-sm">
        <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
          <tr>
            <th className="px-4 py-3">{t('Username')}</th>
            <th className="px-4 py-3">{t('Display Name')}</th>
            <th className="px-4 py-3">{t('Role')}</th>
            <th className="px-4 py-3">{t('Contact Scope')}</th>
            <th className="px-4 py-3">{t('Created')}</th>
            <th className="px-4 py-3 text-right">{t('Actions')}</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
          {users.length === 0 ? (
            <tr>
              <td colSpan={6} className="px-4 py-8 text-center text-slate-600 dark:text-slate-400">
                {t('No users configured.')}
              </td>
            </tr>
          ) : (
            users.map((u) => {
              const isSelf = u.id === currentUser.id || u.username === currentUser.username;
              return (
                <tr key={u.id} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                  <td data-card="title" className="px-4 py-3">
                    <div className="flex items-center gap-2">
                      <span className="font-mono text-xs font-bold text-slate-900 dark:text-slate-100">
                        {u.username}
                      </span>
                      {isSelf && (
                        <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-emerald-800 dark:text-emerald-400">
                          {t('you')}
                        </span>
                      )}
                    </div>
                  </td>
                  <td data-label={t('Display Name')} className="px-4 py-3 text-xs text-slate-700 dark:text-slate-300">
                    {u.display_name || '—'}
                  </td>
                  <td data-label={t('Role')} className="px-4 py-3">
                    <RoleBadge role={u.role} />
                  </td>
                  <td data-label={t('Contact Scope')} className="px-4 py-3 font-mono text-xs text-slate-600 dark:text-slate-300">
                    {u.contact_name ? (
                      <span className="rounded bg-amber-500/15 px-1.5 py-0.5 text-[11px] font-medium text-amber-800 dark:text-amber-300">
                        {u.contact_name}
                      </span>
                    ) : (
                      <span className="text-slate-600 dark:text-slate-400">{t('unrestricted')}</span>
                    )}
                  </td>
                  <td data-label={t('Created')} className="px-4 py-3 font-mono text-xs tabular-nums text-slate-600 dark:text-slate-400">
                    {formatNagiosDate(u.created_at, dateFormat)}
                  </td>
                  <td data-card="actions" className="px-4 py-3 text-right">
                    <div className="inline-flex items-center gap-1.5">
                      <button
                        type="button"
                        onClick={() => onEdit(u)}
                        className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-xs font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-800"
                      >
                        <Pencil className="h-3 w-3" aria-hidden="true" />{' '}{t('Edit')}
                      </button>
                      <button
                        type="button"
                        disabled={isSelf}
                        title={
                          isSelf ? t('Cannot delete your own account') : t('Delete {name}', { name: u.username })
                        }
                        onClick={() => onDelete(u)}
                        className="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 text-xs font-medium text-rose-800 dark:text-rose-300 hover:bg-rose-500/20 disabled:cursor-not-allowed disabled:opacity-40"
                      >
                        <Trash2 className="h-3 w-3" aria-hidden="true" />{' '}{t('Delete')}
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
  );
};
