// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { FileCode2 } from 'lucide-react';
import { Link } from 'react-router-dom';
import type { ConfigHostGroup, ConfigServiceGroup } from '../../../api/types';
import type { ProvenanceLookup } from '../ObjectBrowser';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const HostGroupsTab: React.FC<{
  items: ConfigHostGroup[];
  onOpenSource?: (lookup: ProvenanceLookup) => void;
}> = ({ items, onOpenSource }) => (
  <VirtualConfigTable
    items={items}
    rowKey={(g) => g.name}
    empty={t('No hostgroups match the current filter.')}
    estimateSize={48}
    columns={[
      {
        label: t('Hostgroup'),
        width: 'w-[20%]',
        card: 'title',
        className: 'truncate font-mono font-semibold',
        cell: (g) => (
          <div className="flex items-center gap-1.5 min-w-0">
            <Link
              to={`/hosts?hostgroup=${encodeURIComponent(g.name)}`}
              className="truncate text-sky-700 dark:text-sky-400 hover:underline"
            >
              {g.name}
            </Link>
            {onOpenSource && (
              <button
                type="button"
                title={t('Open source file')}
                aria-label={t('Open source file for {name}', { name: g.name })}
                onClick={() => onOpenSource({ type: 'hostgroup', name: g.name, label: g.name })}
                className="shrink-0 rounded p-0.5 text-slate-500 hover:bg-slate-200/70 hover:text-sky-700 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-sky-400"
              >
                <FileCode2 className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
            )}
          </div>
        ),
      },
      {
        label: t('Alias'),
        width: 'w-[20%]',
        className: 'truncate text-slate-600 dark:text-slate-400',
        cell: (g) => g.alias || '—',
      },
      {
        label: t('Members'),
        width: 'w-[40%]',
        cell: (g) => (
          g.members && g.members.length > 0 ? (
            <div className="flex flex-wrap gap-1">
              {g.members.map((m) => (
                <Link
                  key={m}
                  to={`/hosts/${encodeURIComponent(m)}`}
                  className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-sky-700 dark:text-sky-300 hover:underline"
                >
                  {m}
                </Link>
              ))}
            </div>
          ) : (
            <span className="text-slate-600 dark:text-slate-400">—</span>
          )
        ),
      },
      {
        label: t('Sub-Groups'),
        width: 'w-[20%]',
        cell: (g) => (
          g.hostgroup_members && g.hostgroup_members.length > 0 ? (
            <div className="flex flex-wrap gap-1">
              {g.hostgroup_members.map((sub) => (
                <Link
                  key={sub}
                  to={`/hosts?hostgroup=${encodeURIComponent(sub)}`}
                  className="rounded border border-indigo-500/30 bg-indigo-500/10 px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 dark:text-indigo-300 hover:underline"
                >
                  {sub}
                </Link>
              ))}
            </div>
          ) : (
            <span className="text-slate-600 dark:text-slate-400">—</span>
          )
        ),
      },
    ]}
  />
);

export const ServiceGroupsTab: React.FC<{
  items: ConfigServiceGroup[];
  onOpenSource?: (lookup: ProvenanceLookup) => void;
}> = ({ items, onOpenSource }) => (
  <VirtualConfigTable
    items={items}
    rowKey={(g) => g.name}
    empty={t('No servicegroups match the current filter.')}
    estimateSize={48}
    columns={[
      {
        label: t('Servicegroup'),
        width: 'w-[20%]',
        card: 'title',
        className: 'truncate font-mono font-semibold',
        cell: (g) => (
          <div className="flex items-center gap-1.5 min-w-0">
            <Link
              to={`/services?servicegroup=${encodeURIComponent(g.name)}`}
              className="truncate text-sky-700 dark:text-sky-400 hover:underline"
            >
              {g.name}
            </Link>
            {onOpenSource && (
              <button
                type="button"
                title={t('Open source file')}
                aria-label={t('Open source file for {name}', { name: g.name })}
                onClick={() => onOpenSource({ type: 'servicegroup', name: g.name, label: g.name })}
                className="shrink-0 rounded p-0.5 text-slate-500 hover:bg-slate-200/70 hover:text-sky-700 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-sky-400"
              >
                <FileCode2 className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
            )}
          </div>
        ),
      },
      {
        label: t('Alias'),
        width: 'w-[20%]',
        className: 'truncate text-slate-600 dark:text-slate-400',
        cell: (g) => g.alias || '—',
      },
      {
        label: t('Members'),
        width: 'w-[40%]',
        cell: (g) => (
          g.members && g.members.length > 0 ? (
            <div className="flex flex-wrap gap-1">
              {g.members.map((m) => (
                <Link
                  key={`${m.host_name}/${m.description}`}
                  to={`/services/${encodeURIComponent(m.host_name)}/${encodeURIComponent(m.description)}`}
                  className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-sky-700 dark:text-sky-300 hover:underline"
                >
                  {m.host_name} / {m.description}
                </Link>
              ))}
            </div>
          ) : (
            <span className="text-slate-600 dark:text-slate-400">—</span>
          )
        ),
      },
      {
        label: t('Sub-Groups'),
        width: 'w-[20%]',
        cell: (g) => (
          g.servicegroup_members && g.servicegroup_members.length > 0 ? (
            <div className="flex flex-wrap gap-1">
              {g.servicegroup_members.map((sub) => (
                <Link
                  key={sub}
                  to={`/services?servicegroup=${encodeURIComponent(sub)}`}
                  className="rounded border border-indigo-500/30 bg-indigo-500/10 px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 dark:text-indigo-300 hover:underline"
                >
                  {sub}
                </Link>
              ))}
            </div>
          ) : (
            <span className="text-slate-600 dark:text-slate-400">—</span>
          )
        ),
      },
    ]}
  />
);
