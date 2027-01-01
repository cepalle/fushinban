// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ConfigTrigger } from '../../../api/types';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const TriggersTab: React.FC<{ items: ConfigTrigger[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    rowKey={(trigger) => trigger.name}
    empty={t('No triggers match the current filter.')}
    columns={[
      {
        label: t('Trigger'),
        width: 'w-[20%]',
        card: 'title',
        className: 'truncate font-mono font-semibold text-sky-700 dark:text-sky-400',
        cell: (trigger) => trigger.name,
      },
      {
        label: t('Status'),
        width: 'w-[11%]',
        cell: (trigger) => (
          <span
            className={`rounded border px-2 py-0.5 font-mono text-[10px] font-semibold uppercase ${
              trigger.enabled
                ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300'
                : 'border-slate-500/30 bg-slate-500/10 text-slate-600 dark:text-slate-400'
            }`}
          >
            {trigger.enabled ? 'ENABLED' : 'DISABLED'}
          </span>
        ),
      },
      {
        label: t('Condition'),
        width: 'w-[29%]',
        className: 'truncate font-mono text-slate-700 dark:text-slate-300',
        cell: (trigger) => trigger.condition,
      },
      {
        label: t('Action'),
        width: 'w-[16%]',
        cell: (trigger) => (
          <span className="rounded border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 font-mono text-[10px] font-semibold text-amber-800 dark:text-amber-300">
            {trigger.action}
          </span>
        ),
      },
      {
        label: t('Target / Value'),
        width: 'w-[24%]',
        className: 'truncate font-mono text-slate-600 dark:text-slate-300',
        cell: (trigger) => trigger.target ? `${trigger.target} = ${trigger.value}` : trigger.value,
      },
    ]}
  />
);
