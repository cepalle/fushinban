// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ConfigCommand } from '../../../api/types';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const CommandsTab: React.FC<{ items: ConfigCommand[] }> = ({ items }) => (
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
        cell: (c) => c.name,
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
