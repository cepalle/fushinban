// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { DiscoveryRule } from '../../../api/types';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const DiscoveryRulesTab: React.FC<{ items: DiscoveryRule[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    colWidths={['w-[16%]', 'w-[16%]', 'w-[16%]', 'w-[14%]', 'w-[28%]', 'w-[10%]']}
    emptyText={t('No discovery rules match the current filter.')}
    headers={
      <tr>
        <th className="px-4 py-2.5">{t('Rule')}</th>
        <th className="px-4 py-2.5">{t('Matches Ports')}</th>
        <th className="px-4 py-2.5">{t('Matches Banner')}</th>
        <th className="px-4 py-2.5">{t('Host Template')}</th>
        <th className="px-4 py-2.5">{t('Adds Groups / Services')}</th>
        <th className="px-4 py-2.5">{t('Realm')}</th>
      </tr>
    }
    renderRow={(r) => (
      <tr
        key={r.name}
        className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
      >
        <td data-card="title" className="px-4 py-2.5 truncate font-mono font-semibold text-violet-700 dark:text-violet-300">
          {r.name}
        </td>
        <td data-label={t('Matches Ports')} className="px-4 py-2.5">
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
        </td>
        <td data-label={t('Matches Banner')} className="px-4 py-2.5 truncate font-mono text-slate-600 dark:text-slate-300">
          {r.matches_banner || '—'}
        </td>
        <td data-label={t('Host Template')} className="px-4 py-2.5 truncate font-mono text-sky-700 dark:text-sky-400">
          {r.host_template || '—'}
        </td>
        <td data-label={t('Adds Groups / Services')} className="px-4 py-2.5">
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
        </td>
        <td data-label={t('Realm')} className="px-4 py-2.5 truncate font-mono text-slate-600 dark:text-slate-400">{r.realm || '—'}</td>
      </tr>
    )}
  />
);
