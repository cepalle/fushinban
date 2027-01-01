// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { DiscoveryRule } from '../../../api/types';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const DiscoveryRulesTab: React.FC<{ items: DiscoveryRule[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    rowKey={(r) => r.name}
    empty={t('No discovery rules match the current filter.')}
    columns={[
      {
        label: t('Rule'),
        width: 'w-[16%]',
        card: 'title',
        className: 'truncate font-mono font-semibold text-violet-700 dark:text-violet-300',
        cell: (r) => r.name,
      },
      {
        label: t('Matches Ports'),
        width: 'w-[16%]',
        cell: (r) => (
          <div className="flex flex-wrap gap-1">
            {r.matches_ports && r.matches_ports.length > 0
              ? r.matches_ports.map((p) => (
                  <span
                    key={p}
                    className="rounded border border-emerald-500/30 bg-emerald-500/10 px-1.5 py-0.5 font-mono text-[10px] text-emerald-800 dark:text-emerald-300"
                  >
                    {p}
                  </span>
                ))
              : '—'}
          </div>
        ),
      },
      {
        label: t('Matches Banner'),
        width: 'w-[16%]',
        className: 'truncate font-mono text-slate-600 dark:text-slate-300',
        cell: (r) => r.matches_banner || '—',
      },
      {
        label: t('Host Template'),
        width: 'w-[14%]',
        className: 'truncate font-mono text-sky-700 dark:text-sky-400',
        cell: (r) => r.host_template || '—',
      },
      {
        label: t('Adds Groups / Services'),
        width: 'w-[28%]',
        cell: (r) => (
          <div className="flex flex-wrap gap-1">
            {r.add_host_groups?.map((g) => (
              <span
                key={`g-${g}`}
                className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]"
              >
                @{g}
              </span>
            ))}
            {r.add_services?.map((s) => (
              <span
                key={`s-${s}`}
                className="rounded border border-amber-500/30 bg-amber-500/10 px-1.5 py-0.5 font-mono text-[10px] text-amber-800 dark:text-amber-300"
              >
                {s}
              </span>
            ))}
          </div>
        ),
      },
      {
        label: t('Realm'),
        width: 'w-[10%]',
        className: 'truncate font-mono text-slate-600 dark:text-slate-400',
        cell: (r) => r.realm || '—',
      },
    ]}
  />
);
