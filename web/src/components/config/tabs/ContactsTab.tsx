// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ConfigContact } from '../../../api/types';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const ContactsTab: React.FC<{ items: ConfigContact[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    colWidths={['w-[18%]', 'w-[22%]', 'w-[16%]', 'w-[22%]', 'w-[22%]']}
    emptyText={t('No contacts match the current filter.')}
    headers={
      <tr>
        <th className="px-4 py-2.5">{t('Contact')}</th>
        <th className="px-4 py-2.5">{t('Email')}</th>
        <th className="px-4 py-2.5">{t('Notification Periods')}</th>
        <th className="px-4 py-2.5">{t('Commands')}</th>
        <th className="px-4 py-2.5">{t('Groups')}</th>
      </tr>
    }
    renderRow={(c) => (
      <tr
        key={c.name}
        className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
      >
        <td data-card="title" className="px-4 py-2.5 truncate">
          <div className="truncate font-mono font-semibold text-sky-700 dark:text-sky-400">
            {c.name}
          </div>
          {c.alias && <div className="truncate text-[11px] text-slate-600 dark:text-slate-400">{c.alias}</div>}
        </td>
        <td data-label={t('Email')} className="px-4 py-2.5 truncate font-mono text-slate-600 dark:text-slate-300">
          {c.email || '—'}
        </td>
        <td data-label={t('Notification Periods')} className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-400">
          <div>H: {c.host_notification_period || '—'}</div>
          <div>S: {c.service_notification_period || '—'}</div>
        </td>
        <td data-label={t('Commands')} className="px-4 py-2.5 truncate font-mono text-[11px] text-slate-600 dark:text-slate-300">
          {[...(c.host_notification_commands ?? []), ...(c.service_notification_commands ?? [])]
            .filter((v, idx, arr) => arr.indexOf(v) === idx)
            .join(', ') || '—'}
        </td>
        <td data-label={t('Groups')} className="px-4 py-2.5">
          {(c.contact_groups && c.contact_groups.length > 0) ||
          (c.notification_ways && c.notification_ways.length > 0) ? (
            <div className="flex flex-wrap gap-1">
              {c.contact_groups?.map((g) => (
                <span
                  key={g}
                  className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]"
                >
                  {g}
                </span>
              ))}
              {c.notification_ways?.map((nw) => (
                <span
                  key={`nw-${nw}`}
                  className="rounded border border-indigo-500/30 bg-indigo-500/10 px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 dark:text-indigo-300"
                >
                  {`way:${nw}`}
                </span>
              ))}
            </div>
          ) : (
            '—'
          )}
        </td>
      </tr>
    )}
  />
);
