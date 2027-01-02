// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { FileCode2 } from 'lucide-react';
import type { ConfigContact } from '../../../api/types';
import type { ProvenanceLookup } from '../ObjectBrowser';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const ContactsTab: React.FC<{
  items: ConfigContact[];
  onOpenSource?: (lookup: ProvenanceLookup) => void;
}> = ({ items, onOpenSource }) => (
  <VirtualConfigTable
    items={items}
    rowKey={(c) => c.name}
    empty={t('No contacts match the current filter.')}
    columns={[
      {
        label: t('Contact'),
        width: 'w-[18%]',
        card: 'title',
        className: 'truncate',
        cell: (c) => (
          <>
            <div className="flex items-center gap-1.5 min-w-0">
              <div className="truncate font-mono font-semibold text-sky-700 dark:text-sky-400">
                {c.name}
              </div>
              {onOpenSource && (
                <button
                  type="button"
                  title={t('Open source file')}
                  aria-label={t('Open source file for {name}', { name: c.name })}
                  onClick={() => onOpenSource({ type: 'contact', name: c.name, label: c.name })}
                  className="shrink-0 rounded p-0.5 text-slate-500 hover:bg-slate-200/70 hover:text-sky-700 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-sky-400"
                >
                  <FileCode2 className="h-3.5 w-3.5" aria-hidden="true" />
                </button>
              )}
            </div>
            {c.alias && <div className="truncate text-[11px] text-slate-600 dark:text-slate-400">{c.alias}</div>}
          </>
        ),
      },
      {
        label: t('Email'),
        width: 'w-[22%]',
        className: 'truncate font-mono text-slate-600 dark:text-slate-300',
        cell: (c) => c.email || '—',
      },
      {
        label: t('Notification Periods'),
        width: 'w-[16%]',
        className: 'font-mono text-[11px] text-slate-600 dark:text-slate-400',
        cell: (c) => (
          <>
            <div>H: {c.host_notification_period || '—'}</div>
            <div>S: {c.service_notification_period || '—'}</div>
          </>
        ),
      },
      {
        label: t('Commands'),
        width: 'w-[22%]',
        className: 'truncate font-mono text-[11px] text-slate-600 dark:text-slate-300',
        cell: (c) => (
          [...(c.host_notification_commands ?? []), ...(c.service_notification_commands ?? [])]
            .filter((v, idx, arr) => arr.indexOf(v) === idx)
            .join(', ') || '—'
        ),
      },
      {
        label: t('Groups'),
        width: 'w-[22%]',
        cell: (c) => (
          (c.contact_groups && c.contact_groups.length > 0) ||
          (c.notification_ways && c.notification_ways.length > 0) ? (
            <div className="flex flex-wrap gap-1">
              {c.contact_groups?.map((g) => (
                <span
                  key={g}
                  className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]"
                >
                  {g}
                </span>
              ))}
              {c.notification_ways?.map((nw) => (
                <span
                  key={`nw-${nw}`}
                  className="rounded border border-indigo-500/30 bg-indigo-500/10 px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 dark:text-indigo-300"
                >
                  {`way:${nw}`}
                </span>
              ))}
            </div>
          ) : (
            '—'
          )
        ),
      },
    ]}
  />
);
