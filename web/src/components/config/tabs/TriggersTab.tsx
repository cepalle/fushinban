// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ConfigTrigger } from '../../../api/types';
import { VirtualConfigTable } from '../VirtualConfigTable';

export const TriggersTab: React.FC<{ items: ConfigTrigger[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    colWidths={['w-[20%]', 'w-[11%]', 'w-[29%]', 'w-[16%]', 'w-[24%]']}
    emptyText="No triggers match the current filter."
    headers={
      <tr>
        <th className="px-4 py-2.5">Trigger</th>
        <th className="px-4 py-2.5">Status</th>
        <th className="px-4 py-2.5">Condition</th>
        <th className="px-4 py-2.5">Action</th>
        <th className="px-4 py-2.5">Target / Value</th>
      </tr>
    }
    renderRow={(t) => (
      <tr
        key={t.name}
        className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
      >
        <td data-card="title" className="px-4 py-2.5 truncate font-mono font-semibold text-sky-700 dark:text-sky-400">
          {t.name}
        </td>
        <td data-label="Status" className="px-4 py-2.5">
          <span
            className={`rounded border px-2 py-0.5 font-mono text-[10px] font-semibold uppercase ${
              t.enabled
                ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300'
                : 'border-slate-500/30 bg-slate-500/10 text-slate-600 dark:text-slate-400'
            }`}
          >
            {t.enabled ? 'ENABLED' : 'DISABLED'}
          </span>
        </td>
        <td data-label="Condition" className="px-4 py-2.5 truncate font-mono text-slate-700 dark:text-slate-300">
          {t.condition}
        </td>
        <td data-label="Action" className="px-4 py-2.5">
          <span className="rounded border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 font-mono text-[10px] font-semibold text-amber-800 dark:text-amber-300">
            {t.action}
          </span>
        </td>
        <td data-label="Target / Value" className="px-4 py-2.5 truncate font-mono text-slate-600 dark:text-slate-300">
          {t.target ? `${t.target} = ${t.value}` : t.value}
        </td>
      </tr>
    )}
  />
);
