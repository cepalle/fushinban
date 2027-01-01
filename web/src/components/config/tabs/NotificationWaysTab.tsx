// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { NotificationWay } from '../../../api/types';
import { BusinessImpactBar } from '../../StateBadge';
import { VirtualConfigTable } from '../VirtualConfigTable';

export const NotificationWaysTab: React.FC<{ items: NotificationWay[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    colWidths={['w-[24%]', 'w-[12%]', 'w-[18%]', 'w-[18%]', 'w-[28%]']}
    emptyText="No notification ways match the current filter."
    headers={
      <tr>
        <th className="px-4 py-2.5">Notification Way</th>
        <th className="px-4 py-2.5">Min BI</th>
        <th className="px-4 py-2.5">Periods</th>
        <th className="px-4 py-2.5">Options</th>
        <th className="px-4 py-2.5">Commands</th>
      </tr>
    }
    renderRow={(nw) => (
      <tr
        key={nw.name}
        className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
      >
        <td data-card="title" className="px-4 py-2.5 truncate">
          <div className="truncate font-mono font-semibold text-indigo-700 dark:text-indigo-300">
            {nw.name}
          </div>
          {nw.alias && <div className="truncate text-[11px] text-slate-600 dark:text-slate-400">{nw.alias}</div>}
        </td>
        <td data-label="Min BI" className="px-4 py-2.5">
          <BusinessImpactBar value={nw.min_business_impact} />
        </td>
        <td data-label="Periods" className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-400">
          <div>H: {nw.host_notification_period || '—'}</div>
          <div>S: {nw.service_notification_period || '—'}</div>
        </td>
        <td data-label="Options" className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-300">
          <div>H: {(nw.host_notification_options ?? []).join(',') || '—'}</div>
          <div>S: {(nw.service_notification_options ?? []).join(',') || '—'}</div>
        </td>
        <td data-label="Commands" className="px-4 py-2.5 truncate font-mono text-[11px] text-slate-600 dark:text-slate-300">
          {[...(nw.host_notification_commands ?? []), ...(nw.service_notification_commands ?? [])]
            .filter((v, idx, arr) => arr.indexOf(v) === idx)
            .join(', ') || '—'}
        </td>
      </tr>
    )}
  />
);
