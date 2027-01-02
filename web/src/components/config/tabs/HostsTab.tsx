// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { FileCode2 } from 'lucide-react';
import { Link } from 'react-router-dom';
import { formatGoDuration, type ConfigHost } from '../../../api/types';
import { BusinessImpactBar } from '../../StateBadge';
import type { ProvenanceLookup } from '../ObjectBrowser';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

const modulationsOf = (h: ConfigHost): string[] => [
  ...(h.check_modulations ?? []),
  ...(h.result_modulations ?? []),
  ...(h.business_impact_modulations ?? []),
  ...(h.macro_modulations ?? []),
];

export const HostsTab: React.FC<{
  items: ConfigHost[];
  onOpenSource?: (lookup: ProvenanceLookup) => void;
}> = ({ items, onOpenSource }) => (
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
            <div className="flex items-center gap-1.5 min-w-0">
              <Link
                to={`/hosts/${encodeURIComponent(h.name)}`}
                className="truncate font-mono font-semibold text-sky-700 dark:text-sky-400 hover:underline"
              >
                {h.name}
              </Link>
              {onOpenSource && (
                <button
                  type="button"
                  title={t('Open source file')}
                  aria-label={t('Open source file for {name}', { name: h.name })}
                  onClick={() => onOpenSource({ type: 'host', name: h.name, label: h.name })}
                  className="shrink-0 rounded p-0.5 text-slate-500 hover:bg-slate-200/70 hover:text-sky-700 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-sky-400"
                >
                  <FileCode2 className="h-3.5 w-3.5" aria-hidden="true" />
                </button>
              )}
            </div>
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
