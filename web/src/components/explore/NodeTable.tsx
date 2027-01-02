// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { PanelRightOpen } from 'lucide-react';
import { Link, type To } from 'react-router-dom';
import type { ExploreLevel, ExploreNode } from '../../api/explore';
import { LEVEL_LABELS, type Selection } from '../../explore/selection';
import { nodeLabel, nodeTarget } from '../../explore/targets';
import { type Message, msg, t } from '../../i18n/i18n';
import { formatCount } from '../../utils/numberFormat';
import { InspectLink } from '../inspector/InspectLink';
import { StateAge } from '../Timestamp';
import { ObjectRow } from './ObjectRow';
import { StateBar } from './StateBar';
import { ToneMark } from './ToneMark';
import { nodeTone } from './tone';

interface Column {
  readonly label: Message;
  readonly value: (node: ExploreNode) => number;
  readonly tone?: string;
  /** The room the table needs to show it; the details of a line give what is left out. */
  readonly from?: string;
}

const COLUMNS: readonly Column[] = [
  { label: msg('To handle'), value: (n) => n.unhandled, tone: 'font-semibold text-rose-800 dark:text-rose-400' },
  { label: msg('Handled'), value: (n) => n.handled_problems, from: 'hidden @lg:table-cell' },
  { label: msg('Hosts down'), value: (n) => n.hosts_down, from: 'hidden @sm:table-cell' },
  { label: msg('Critical'), value: (n) => n.services_critical, from: 'hidden @md:table-cell' },
  { label: msg('Warning'), value: (n) => n.services_warning, from: 'hidden @xl:table-cell' },
  { label: msg('Unknown'), value: (n) => n.services_unknown, from: 'hidden @2xl:table-cell' },
  { label: msg('Impacts'), value: (n) => n.impacts, from: 'hidden @2xl:table-cell' },
  { label: msg('Hosts'), value: (n) => n.hosts_total, from: 'hidden @3xl:table-cell' },
  { label: msg('Services'), value: (n) => n.services_total, from: 'hidden @3xl:table-cell' },
];

/** The elements of a level with all their figures; services as plain lines. */
export const NodeTable: React.FC<{
  nodes: readonly ExploreNode[];
  level: ExploreLevel;
  selection: Selection;
  linkFor?: (node: ExploreNode) => To;
  activeKey?: string | null;
}> = ({ nodes, level, selection, linkFor, activeKey = null }) => {
  if (level === 'service') {
    return (
      <div>
        {nodes.map(({ key, object }) =>
          object ? (
            <div
              key={key}
              data-explorer-active={activeKey === key ? 'true' : undefined}
              className={
                activeKey === key
                  ? 'rounded-lg ring-2 ring-inset ring-sky-500 bg-sky-500/10'
                  : undefined
              }
            >
              <ObjectRow object={object} withinHost={Boolean(selection.host)} />
            </div>
          ) : null,
        )}
      </div>
    );
  }
  const columns = level === 'host' ? COLUMNS.filter(({ label }) => label !== 'Hosts' && label !== 'Hosts down') : COLUMNS;
  return (
    <div className="@container overflow-x-auto">
      <table className="w-full text-left text-xs">
        <thead className="text-[11px] text-slate-600 dark:text-slate-400">
          <tr>
            <th scope="col" className="px-2 py-2 font-semibold">{t(LEVEL_LABELS[level])}</th>
            <th scope="col" className="w-40 min-w-20 px-2 py-2 font-semibold">{t('State')}</th>
            {columns.map(({ label, from = '' }) => (
              <th key={label} scope="col" className={`px-2 py-2 text-right font-semibold ${from}`}>{t(label)}</th>
            ))}
            <th scope="col" className="hidden px-2 py-2 text-right font-semibold @2xl:table-cell">{t('Oldest problem')}</th>
            <th scope="col" className="w-8 px-2 py-2"><span className="sr-only">{t('Details')}</span></th>
          </tr>
        </thead>
        <tbody className="divide-y divide-slate-100 dark:divide-slate-800/70">
          {nodes.map((node) => {
            const label = nodeLabel(level, node, selection);
            const target = nodeTarget(selection, level, node);
            const name = 'font-semibold text-sky-700 hover:underline dark:text-sky-400';
            const isActive = activeKey === node.key;
            return (
              <tr
                key={node.key}
                data-explorer-active={isActive ? 'true' : undefined}
                className={`hover:bg-slate-50 has-[[aria-current]]:bg-sky-500/10 dark:hover:bg-slate-800/40 ${
                  isActive ? 'bg-sky-500/10 ring-2 ring-inset ring-sky-500' : ''
                }`}
              >
                <td className="max-w-72 px-2 py-1.5">
                  <span className="flex items-center gap-2">
                    <ToneMark tone={nodeTone(node)} />
                    <span className="truncate">
                      {linkFor ? (
                        <Link to={linkFor(node)} className={name}>{label}</Link>
                      ) : (
                        <InspectLink target={target} className={name}>{label}</InspectLink>
                      )}
                    </span>
                  </span>
                </td>
                <td className="px-2 py-1.5"><StateBar node={node} /></td>
                {columns.map(({ label: column, value, tone, from = '' }) => {
                  const count = value(node);
                  return (
                    <td
                      key={column}
                      className={`px-2 py-1.5 text-right font-mono tabular-nums ${from} ${count === 0 ? 'text-slate-500 dark:text-slate-500' : (tone ?? '')}`}
                    >
                      {formatCount(count)}
                    </td>
                  );
                })}
                <td className="hidden px-2 py-1.5 text-right @2xl:table-cell"><StateAge since={node.problem_since} /></td>
                <td className="px-2 py-1.5">
                  <InspectLink
                    target={target}
                    aria-label={t('Details of {name}', { name: label })}
                    title={t('Details')}
                    className="inline-flex rounded p-1 text-slate-600 hover:bg-slate-200 dark:text-slate-400 dark:hover:bg-slate-800"
                  >
                    <PanelRightOpen className="h-4 w-4" aria-hidden="true" />
                  </InspectLink>
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
};
