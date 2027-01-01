// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ConfigRealm } from '../../../api/types';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const RealmsTab: React.FC<{ items: ConfigRealm[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    colWidths={['w-[25%]', 'w-[15%]', 'w-[60%]']}
    emptyText={t('No realms match the current filter.')}
    estimateSize={40}
    headers={
      <tr>
        <th className="px-4 py-2.5">{t('Realm')}</th>
        <th className="px-4 py-2.5">{t('Default')}</th>
        <th className="px-4 py-2.5">{t('Sub-Realms / Members')}</th>
      </tr>
    }
    renderRow={(r) => (
      <tr
        key={r.name}
        className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
      >
        <td data-card="title" className="px-4 py-2.5 truncate font-mono font-semibold text-sky-700 dark:text-sky-400">
          {r.name}
        </td>
        <td data-label={t('Default')} className="px-4 py-2.5">
          {r.default ? (
            <span className="rounded border border-emerald-500/30 bg-emerald-500/10 px-2 py-0.5 font-mono text-[10px] font-semibold text-emerald-800 dark:text-emerald-300">
              DEFAULT
            </span>
          ) : (
            <span className="text-slate-600 dark:text-slate-400">—</span>
          )}
        </td>
        <td data-label={t('Sub-Realms / Members')} className="px-4 py-2.5">
          {r.realm_members && r.realm_members.length > 0 ? (
            <div className="flex flex-wrap gap-1">
              {r.realm_members.map((m) => (
                <span
                  key={m}
                  className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]"
                >
                  {m}
                </span>
              ))}
            </div>
          ) : (
            <span className="text-slate-600 dark:text-slate-400">—</span>
          )}
        </td>
      </tr>
    )}
  />
);
