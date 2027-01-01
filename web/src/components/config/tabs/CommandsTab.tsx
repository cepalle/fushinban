// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ConfigCommand } from '../../../api/types';
import { VirtualConfigTable } from '../VirtualConfigTable';

export const CommandsTab: React.FC<{ items: ConfigCommand[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    colWidths={['w-[25%]', 'w-[75%]']}
    emptyText="No commands match the current filter."
    estimateSize={40}
    headers={
      <tr>
        <th className="px-4 py-2.5">Command Name</th>
        <th className="px-4 py-2.5">Command Line</th>
      </tr>
    }
    renderRow={(c) => (
      <tr
        key={c.name}
        className="border-b border-slate-200 dark:border-slate-800/70 font-mono hover:bg-slate-50 dark:hover:bg-slate-800/40"
      >
        <td data-card="title" className="px-4 py-2.5 truncate font-semibold text-sky-700 dark:text-sky-400">
          {c.name}
        </td>
        <td data-label="Command Line" className="px-4 py-2.5 text-slate-700 dark:text-slate-300 break-all">
          {c.command_line}
        </td>
      </tr>
    )}
  />
);
