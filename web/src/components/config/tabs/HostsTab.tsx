// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Link } from 'react-router-dom';
import { formatGoDuration, type ConfigHost } from '../../../api/types';
import { BusinessImpactBar } from '../../StateBadge';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const HostsTab: React.FC<{ items: ConfigHost[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    colWidths={['w-[16%]', 'w-[12%]', 'w-[9%]', 'w-[18%]', 'w-[8%]', 'w-[9%]', 'w-[28%]']}
    emptyText={t('No hosts match the current filter.')}
    headers={
      <tr>
        <th className="px-4 py-2.5">{t('Host')}</th>
        <th className="px-4 py-2.5">{t('Address')}</th>
        <th className="px-4 py-2.5">{t('Realm')}</th>
        <th className="px-4 py-2.5">{t('Check Command')}</th>
        <th className="px-4 py-2.5">{t('Interval')}</th>
        <th className="px-4 py-2.5">BI</th>
        <th className="px-4 py-2.5">{t('Parents / Groups / Modulations')}</th>
      </tr>
    }
    renderRow={(h) => {
      const mods = [
        ...(h.check_modulations ?? []),
        ...(h.result_modulations ?? []),
        ...(h.business_impact_modulations ?? []),
        ...(h.macro_modulations ?? []),
      ];
      return (
        <tr
          key={h.name}
          className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
        >
          <td data-card="title" className="px-4 py-2.5 truncate">
            <Link
              to={`/hosts/${encodeURIComponent(h.name)}`}
              className="font-mono font-semibold text-sky-700 dark:text-sky-400 hover:underline"
            >
              {h.name}
            </Link>
            {h.alias && <div className="truncate text-[11px] text-slate-600 dark:text-slate-400">{h.alias}</div>}
          </td>
          <td data-label={t('Address')} className="px-4 py-2.5 truncate font-mono text-slate-600 dark:text-slate-300">
            {h.address}
          </td>
          <td data-label={t('Realm')} className="px-4 py-2.5 truncate font-mono text-slate-600 dark:text-slate-400">{h.realm || '—'}</td>
          <td data-label={t('Check Command')} className="px-4 py-2.5 truncate font-mono text-slate-600 dark:text-slate-300">
            <div className="truncate">{h.check_command || '—'}</div>
            {h.event_handler && (
              <div className="truncate text-[10px] text-amber-800 dark:text-amber-400">
                {t('handler: {command}', { command: h.event_handler })}
              </div>
            )}
          </td>
          <td data-label={t('Interval')} className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-400 tabular-nums">
            {formatGoDuration(h.check_interval)}
          </td>
          <td data-label="BI" className="px-4 py-2.5">
            <BusinessImpactBar value={h.business_impact ?? 0} />
          </td>
          <td data-label={t('Parents / Groups / Modulations')} className="px-4 py-2.5">
            <div className="flex flex-wrap gap-1">
              {h.parents?.map((p) => (
                <span
                  key={`p-${p}`}
                  className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]"
                >
                  {`parent:${p}`}
                </span>
              ))}
              {h.host_groups?.map((g) => (
                <span
                  key={`g-${g}`}
                  className="rounded bg-sky-500/10 px-1.5 py-0.5 font-mono text-[10px] text-sky-700 dark:text-sky-300"
                >
                  @{g}
                </span>
              ))}
              {mods.map((m) => (
                <span
                  key={`m-${m}`}
                  className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 dark:text-indigo-300"
                >
                  {`mod:${m}`}
                </span>
              ))}
            </div>
          </td>
        </tr>
      );
    }}
  />
);
