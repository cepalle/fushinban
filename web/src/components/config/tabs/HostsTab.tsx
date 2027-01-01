// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Link } from 'react-router-dom';
import { formatGoDuration, type ConfigHost } from '../../../api/types';
import { BusinessImpactBar } from '../../StateBadge';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

const modulationsOf = (h: ConfigHost): string[] => [
  ...(h.check_modulations ?? []),
  ...(h.result_modulations ?? []),
  ...(h.business_impact_modulations ?? []),
  ...(h.macro_modulations ?? []),
];

export const HostsTab: React.FC<{ items: ConfigHost[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    rowKey={(h) => h.name}
    empty={t('No hosts match the current filter.')}
    columns={[
      {
        label: t('Host'),
        width: 'w-[16%]',
        card: 'title',
        className: 'truncate',
        cell: (h) => (
          <>
            <Link
              to={`/hosts/${encodeURIComponent(h.name)}`}
              className="font-mono font-semibold text-sky-700 dark:text-sky-400 hover:underline"
            >
              {h.name}
            </Link>
            {h.alias && <div className="truncate text-[11px] text-slate-600 dark:text-slate-400">{h.alias}</div>}
          </>
        ),
      },
      {
        label: t('Address'),
        width: 'w-[12%]',
        className: 'truncate font-mono text-slate-600 dark:text-slate-300',
        cell: (h) => h.address,
      },
      {
        label: t('Realm'),
        width: 'w-[9%]',
        className: 'truncate font-mono text-slate-600 dark:text-slate-400',
        cell: (h) => h.realm || '—',
      },
      {
        label: t('Check Command'),
        width: 'w-[18%]',
        className: 'truncate font-mono text-slate-600 dark:text-slate-300',
        cell: (h) => (
          <>
            <div className="truncate">{h.check_command || '—'}</div>
            {h.event_handler && (
              <div className="truncate text-[10px] text-amber-800 dark:text-amber-400">
                {t('handler: {command}', { command: h.event_handler })}
              </div>
            )}
          </>
        ),
      },
      {
        label: t('Interval'),
        width: 'w-[8%]',
        className: 'font-mono text-[11px] text-slate-600 dark:text-slate-400 tabular-nums',
        cell: (h) => formatGoDuration(h.check_interval),
      },
      {
        label: 'BI',
        width: 'w-[9%]',
        cell: (h) => <BusinessImpactBar value={h.business_impact ?? 0} />,
      },
      {
        label: t('Parents / Groups / Modulations'),
        width: 'w-[28%]',
        cell: (h) => (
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
            {modulationsOf(h).map((m) => (
              <span
                key={`m-${m}`}
                className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 dark:text-indigo-300"
              >
                {`mod:${m}`}
              </span>
            ))}
          </div>
        ),
      },
    ]}
  />
);
