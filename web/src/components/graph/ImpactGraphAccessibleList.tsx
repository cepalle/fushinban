// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { Link } from 'react-router-dom';
import type { ImpactGraphNode } from '../../api/types';
import { useVirtualList } from '../../hooks/useVirtualList';
import { StateBadge } from '../StateBadge';
import { nodeLink } from './impactGraphCanvas';
import { t } from '../../i18n/i18n';

interface Props {
  nodes: readonly ImpactGraphNode[];
  onHoverNode: (id: string | null) => void;
}

export const ImpactGraphAccessibleList: React.FC<Props> = ({ nodes, onHoverNode }) => {
  const [listSearch, setListSearch] = useState('');

  const filteredAccessibleNodes = useMemo(() => {
    const q = listSearch.trim().toLowerCase();
    if (!q) return nodes;
    return nodes.filter(
      (n) =>
        n.label.toLowerCase().includes(q) ||
        n.host_name.toLowerCase().includes(q) ||
        (n.service_desc ?? '').toLowerCase().includes(q) ||
        n.state.toLowerCase().includes(q) ||
        n.realm.toLowerCase().includes(q),
    );
  }, [nodes, listSearch]);

  const nodeRows = useMemo(() => {
    const rows: ImpactGraphNode[][] = [];
    for (let i = 0; i < filteredAccessibleNodes.length; i += 3) {
      rows.push(filteredAccessibleNodes.slice(i, i + 3));
    }
    return rows;
  }, [filteredAccessibleNodes]);

  const {
    scrollRef: listScrollRef,
    virtualizer: listVirtualizer,
    virtualItems: listVirtualItems,
    totalSize: listTotalSize,
  } = useVirtualList({
    count: nodeRows.length,
    estimateSize: 64,
    overscan: 6,
  });

  return (
    <section
      aria-label={t('Accessible impact graph node list')}
      data-testid="impact-graph-accessible-list"
      className="rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
          {t('Keyboard-Navigable Nodes ({count})', { count: filteredAccessibleNodes.length })}
        </h3>
        <input
          aria-label={t('Filter graph node list')}
          value={listSearch}
          onChange={(e) => setListSearch(e.target.value)}
          placeholder={t('Filter nodes…')}
          className="w-56 rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-2.5 py-1 text-xs focus:border-sky-500 focus:outline-none"
        />
      </div>
      <div ref={listScrollRef} className="max-h-72 overflow-y-auto pr-1">
        {nodeRows.length === 0 ? (
          <div className="py-4 text-center text-xs text-slate-600 dark:text-slate-400">{t('No nodes match filter.')}</div>
        ) : (
          <ul style={{ height: `${listTotalSize}px`, position: 'relative' }}>
            {listVirtualItems.map((vRow) => {
              const rowNodes = nodeRows[vRow.index];
              if (!rowNodes) return null;
              return (
                <li
                  key={vRow.index}
                  ref={listVirtualizer.measureElement}
                  data-index={vRow.index}
                  style={{
                    position: 'absolute',
                    top: 0,
                    left: 0,
                    width: '100%',
                    transform: `translateY(${vRow.start}px)`,
                  }}
                  className="grid grid-cols-1 gap-2 pb-2 sm:grid-cols-2 lg:grid-cols-3"
                >
                  {rowNodes.map((n) => (
                    <Link
                      key={n.id}
                      to={nodeLink(n)}
                      onFocus={() => onHoverNode(n.id)}
                      onBlur={() => onHoverNode(null)}
                      className="flex items-center justify-between gap-2 rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/70 px-3 py-2 text-xs hover:border-sky-500 focus:border-sky-500 focus:outline-none"
                    >
                      <div className="min-w-0">
                        <div className="truncate font-mono font-semibold text-sky-700 dark:text-sky-400">
                          {n.label}
                        </div>
                        <div className="font-mono text-[10px] text-slate-600 dark:text-slate-400">
                          {n.object_type} · BI {n.effective_business_impact} · {n.realm}
                        </div>
                      </div>
                      <StateBadge state={n.state} />
                    </Link>
                  ))}
                </li>
              );
            })}
          </ul>
        )}
      </div>
    </section>
  );
};
