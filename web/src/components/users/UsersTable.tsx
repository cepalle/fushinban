// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { FileCode2, Pencil, Trash2 } from 'lucide-react';
import type { AuthUser } from '../../api/types';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { RoleBadge } from './RoleBadge';
import { DataTable } from '../DataTable';
import { t } from '../../i18n/i18n';

interface UsersTableProps {
  currentUser: AuthUser;
  users: readonly AuthUser[];
  emptyLabel?: string;
  onEdit: (target: AuthUser) => void;
  onDelete: (target: AuthUser) => void;
}

export const UsersTable: React.FC<UsersTableProps> = ({
  currentUser,
  users,
  emptyLabel,
  onEdit,
  onDelete,
}) => {
  const [dateFormat] = useDateFormat();
  const isSelf = (u: AuthUser) => u.id === currentUser.id || u.username === currentUser.username;

  return (
    <div tabIndex={0} className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
      <DataTable
        items={users}
        rowKey={(u) => u.id}
        empty={emptyLabel ?? t('No users configured.')}
        cellPadding="px-4 py-3"
        className="text-sm"
        columns={[
          {
            label: t('Username'),
            card: 'title',
            cell: (u) => (
              <div className="flex items-center gap-2">
                <span className="font-mono text-xs font-bold text-slate-900 dark:text-slate-100">
                  {u.username}
                </span>
                {isSelf(u) && (
                  <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-emerald-800 dark:text-emerald-400">
                    {t('you')}
                  </span>
                )}
              </div>
            ),
          },
          {
            label: t('Display Name'),
            className: 'text-xs text-slate-700 dark:text-slate-300',
            cell: (u) => u.display_name || '—',
          },
          {
            label: t('Role'),
            cell: (u) => <RoleBadge role={u.role} />,
          },
          {
            label: t('Contact Scope'),
            className: 'font-mono text-xs text-slate-600 dark:text-slate-300',
            cell: (u) =>
              u.contact_name ? (
                <span className="rounded bg-amber-500/15 px-1.5 py-0.5 text-[11px] font-medium text-amber-800 dark:text-amber-300">
                  {u.contact_name}
                </span>
              ) : (
                <span className="text-slate-600 dark:text-slate-400">{t('unrestricted')}</span>
              ),
          },
          {
            label: t('Config Editing'),
            className: 'text-xs',
            cell: (u) =>
              u.role === 'admin' ? (
                <span className="inline-flex items-center gap-1 rounded-full border border-slate-300 bg-slate-100 px-2 py-0.5 text-[10px] font-semibold text-slate-700 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-300">
                  {t('Full (Admin)')}
                </span>
              ) : u.can_manage_config ? (
                <span className="inline-flex items-center gap-1 rounded-full border border-sky-500/35 bg-sky-500/15 px-2 py-0.5 text-[10px] font-semibold text-sky-800 dark:text-sky-300">
                  <FileCode2 className="h-3 w-3" aria-hidden="true" />
                  {t('Config Editor')}
                </span>
              ) : (
                <span className="text-slate-500 dark:text-slate-400">—</span>
              ),
          },
          {
            label: t('Created'),
            className: 'font-mono text-xs tabular-nums text-slate-600 dark:text-slate-400',
            cell: (u) => formatNagiosDate(u.created_at, dateFormat),
          },
          {
            label: t('Actions'),
            card: 'actions',
            align: 'right',
            cell: (u) => (
              <div className="inline-flex items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => onEdit(u)}
                  className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-xs font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-800"
                >
                  <Pencil className="h-3 w-3" aria-hidden="true" /> {t('Edit')}
                </button>
                <button
                  type="button"
                  disabled={isSelf(u)}
                  title={
                    isSelf(u) ? t('Cannot delete your own account') : t('Delete {name}', { name: u.username })
                  }
                  onClick={() => onDelete(u)}
                  className="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 text-xs font-medium text-rose-800 dark:text-rose-300 hover:bg-rose-500/20 disabled:cursor-not-allowed disabled:opacity-40"
                >
                  <Trash2 className="h-3 w-3" aria-hidden="true" /> {t('Delete')}
                </button>
              </div>
            ),
          },
        ]}
      />
    </div>
  );
};
