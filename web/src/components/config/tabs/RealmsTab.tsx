// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ConfigRealm } from '../../../api/types';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const RealmsTab: React.FC<{ items: ConfigRealm[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    rowKey={(r) => r.name}
    empty={t('No realms match the current filter.')}
    estimateSize={40}
    columns={[
      {
        label: t('Realm'),
        width: 'w-[25%]',
        card: 'title',
        className: 'truncate font-mono font-semibold text-sky-700 dark:text-sky-400',
        cell: (r) => r.name,
      },
      {
        label: t('Default'),
        width: 'w-[15%]',
        cell: (r) => (
          r.default ? (
            <span className="rounded border border-emerald-500/30 bg-emerald-500/10 px-2 py-0.5 font-mono text-[10px] font-semibold text-emerald-800 dark:text-emerald-300">
              DEFAULT
            </span>
          ) : (
            <span className="text-slate-600 dark:text-slate-400">—</span>
          )
        ),
      },
      {
        label: t('Sub-Realms / Members'),
        width: 'w-[60%]',
        cell: (r) => (
          r.realm_members && r.realm_members.length > 0 ? (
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
          )
        ),
      },
    ]}
  />
);
