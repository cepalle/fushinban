// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { FileCode2 } from 'lucide-react';
import type { ConfigCommand } from '../../../api/types';
import type { ProvenanceLookup } from '../ObjectBrowser';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const CommandsTab: React.FC<{
  items: ConfigCommand[];
  onOpenSource?: (lookup: ProvenanceLookup) => void;
}> = ({ items, onOpenSource }) => (
  <VirtualConfigTable
    items={items}
    rowKey={(c) => c.name}
    empty={t('No commands match the current filter.')}
    estimateSize={40}
    rowClassName="font-mono"
    columns={[
      {
        label: t('Command Name'),
        width: 'w-[25%]',
        card: 'title',
        className: 'truncate font-semibold text-sky-700 dark:text-sky-400',
        cell: (c) => (
          <div className="flex items-center gap-1.5 min-w-0">
            <span className="truncate">{c.name}</span>
            {onOpenSource && (
              <button
                type="button"
                title={t('Open source file')}
                aria-label={t('Open source file for {name}', { name: c.name })}
                onClick={() => onOpenSource({ type: 'command', name: c.name, label: c.name })}
                className="shrink-0 rounded p-0.5 text-slate-500 hover:bg-slate-200/70 hover:text-sky-700 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-sky-400"
              >
                <FileCode2 className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
            )}
          </div>
        ),
      },
      {
        label: t('Command Line'),
        width: 'w-[75%]',
        className: 'text-slate-700 dark:text-slate-300 break-all',
        cell: (c) => c.command_line,
      },
    ]}
  />
);
