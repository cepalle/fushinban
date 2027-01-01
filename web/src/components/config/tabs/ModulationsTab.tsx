// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { MODULATION_KIND_STYLES, type ModulationRow } from '../ConfigTabs';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

interface Props {
  items: ModulationRow[];
  counts: { check: number; result: number; bi: number; macro: number };
}

export const ModulationsTab: React.FC<Props> = ({ items, counts }) => (
  <div>
    <div className="flex flex-wrap gap-2 border-b border-slate-200 dark:border-slate-800 px-4 py-2.5 text-[11px] font-mono">
      <span className="rounded bg-sky-500/10 px-2 py-0.5 text-sky-700 dark:text-sky-300">
        {t('Check: {check}', { check: counts.check })}
      </span>
      <span className="rounded bg-amber-500/10 px-2 py-0.5 text-amber-800 dark:text-amber-300">
        {t('Result: {result}', { result: counts.result })}
      </span>
      <span className="rounded bg-rose-500/10 px-2 py-0.5 text-rose-800 dark:text-rose-300">
        BI: {counts.bi}
      </span>
      <span className="rounded bg-indigo-500/10 px-2 py-0.5 text-indigo-700 dark:text-indigo-300">
        {t('Macro: {macro}', { macro: counts.macro })}
      </span>
    </div>
    <VirtualConfigTable
      items={items}
      colWidths={['w-[16%]', 'w-[24%]', 'w-[18%]', 'w-[42%]']}
      emptyText={t('No modulations match the current filter.')}
      estimateSize={40}
      headers={
        <tr>
          <th className="px-4 py-2.5">{t('Kind')}</th>
          <th className="px-4 py-2.5">{t('Name')}</th>
          <th className="px-4 py-2.5">{t('Period')}</th>
          <th className="px-4 py-2.5">{t('Effect')}</th>
        </tr>
      }
      renderRow={(m) => (
        <tr
          key={m.id}
          className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
        >
          <td data-card="title" className="px-4 py-2.5">
            <span
              className={`rounded border px-2 py-0.5 font-mono text-[10px] font-semibold uppercase ${MODULATION_KIND_STYLES[m.kind]}`}
            >
              {m.kind}
            </span>
          </td>
          <td data-label={t('Name')} className="px-4 py-2.5 truncate font-mono font-semibold text-slate-900 dark:text-slate-100">
            {m.name}
          </td>
          <td data-label={t('Period')} className="px-4 py-2.5 truncate font-mono text-slate-600 dark:text-slate-400">{m.period}</td>
          <td data-label={t('Effect')} className="px-4 py-2.5 truncate font-mono text-slate-700 dark:text-slate-300">
            {m.detail || '—'}
          </td>
        </tr>
      )}
    />
  </div>
);
