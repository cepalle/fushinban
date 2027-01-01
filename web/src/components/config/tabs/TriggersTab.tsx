// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ConfigTrigger } from '../../../api/types';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const TriggersTab: React.FC<{ items: ConfigTrigger[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    colWidths={['w-[20%]', 'w-[11%]', 'w-[29%]', 'w-[16%]', 'w-[24%]']}
    emptyText={t('No triggers match the current filter.')}
    headers={
      <tr>
        <th className="px-4 py-2.5">{t('Trigger')}</th>
        <th className="px-4 py-2.5">{t('Status')}</th>
        <th className="px-4 py-2.5">{t('Condition')}</th>
        <th className="px-4 py-2.5">{t('Action')}</th>
        <th className="px-4 py-2.5">{t('Target / Value')}</th>
      </tr>
    }
    renderRow={(trigger) => (
      <tr
        key={trigger.name}
        className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
      >
        <td data-card="title" className="px-4 py-2.5 truncate font-mono font-semibold text-sky-700 dark:text-sky-400">
          {trigger.name}
        </td>
        <td data-label={t('Status')} className="px-4 py-2.5">
          <span
            className={`rounded border px-2 py-0.5 font-mono text-[10px] font-semibold uppercase ${
              trigger.enabled
                ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300'
                : 'border-slate-500/30 bg-slate-500/10 text-slate-600 dark:text-slate-400'
            }`}
          >
            {trigger.enabled ? 'ENABLED' : 'DISABLED'}
          </span>
        </td>
        <td data-label={t('Condition')} className="px-4 py-2.5 truncate font-mono text-slate-700 dark:text-slate-300">
          {trigger.condition}
        </td>
        <td data-label={t('Action')} className="px-4 py-2.5">
          <span className="rounded border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 font-mono text-[10px] font-semibold text-amber-800 dark:text-amber-300">
            {trigger.action}
          </span>
        </td>
        <td data-label={t('Target / Value')} className="px-4 py-2.5 truncate font-mono text-slate-600 dark:text-slate-300">
          {trigger.target ? `${trigger.target} = ${trigger.value}` : trigger.value}
        </td>
      </tr>
    )}
  />
);
