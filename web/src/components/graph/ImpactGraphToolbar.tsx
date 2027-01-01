// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { List, Maximize2, ZoomIn, ZoomOut } from 'lucide-react';
import type { ImpactGraphNode } from '../../api/types';
import { t } from '../../i18n/i18n';

export interface ImpactGraphFilterState {
  root: string;
  radius: number;
  maxNodes: number;
}

interface Props {
  nodeCount: number;
  edgeCount: number;
  rootCandidates: readonly ImpactGraphNode[];
  filter?: ImpactGraphFilterState;
  onFilterChange?: (next: ImpactGraphFilterState) => void;
  zoom: number;
  showListFallback: boolean;
  onZoomOut: () => void;
  onZoomIn: () => void;
  onResetView: () => void;
  onToggleListFallback: () => void;
}

export const ImpactGraphToolbar: React.FC<Props> = ({
  nodeCount,
  edgeCount,
  rootCandidates,
  filter,
  onFilterChange,
  zoom,
  showListFallback,
  onZoomOut,
  onZoomIn,
  onResetView,
  onToggleListFallback,
}) => (
  <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 px-3.5 py-2.5 text-xs">
    {filter && onFilterChange ? (
      <div className="flex flex-wrap items-center gap-2.5">
        <label className="inline-flex items-center gap-1.5">
          <span className="text-slate-600 dark:text-slate-400">{t('Root:')}</span>
          <input
            aria-label={t('Root node filter')}
            list="impact-graph-root-options"
            value={filter.root}
            onChange={(e) => onFilterChange({ ...filter, root: e.target.value })}
            placeholder={t('All nodes')}
            className="w-36 rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-2 py-1 font-mono text-xs focus:border-sky-500 focus:outline-none"
          />
          <datalist id="impact-graph-root-options">
            {rootCandidates.map((n) => (
              <option key={n.id} value={n.object_type === 'host' ? n.host_name : n.id} />
            ))}
          </datalist>
        </label>

        <label className="inline-flex items-center gap-1.5">
          <span className="text-slate-600 dark:text-slate-400">{t('Radius:')}</span>
          <select
            aria-label={t('Subgraph radius')}
            value={filter.radius}
            onChange={(e) => onFilterChange({ ...filter, radius: Number(e.target.value) })}
            className="rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-2 py-1 font-mono text-xs"
          >
            {[1, 2, 3, 4, 6].map((r) => (
              <option key={r} value={r}>
                {t(r === 1 ? '{count} hop' : '{count} hops', { count: r })}
              </option>
            ))}
          </select>
        </label>

        <label className="inline-flex items-center gap-1.5">
          <span className="text-slate-600 dark:text-slate-400">{t('Max Nodes:')}</span>
          <select
            aria-label={t('Maximum nodes')}
            value={filter.maxNodes}
            onChange={(e) => onFilterChange({ ...filter, maxNodes: Number(e.target.value) })}
            className="rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-2 py-1 font-mono text-xs"
          >
            {[100, 250, 500, 1000].map((cap) => (
              <option key={cap} value={cap}>
                {cap}
              </option>
            ))}
          </select>
        </label>
      </div>
    ) : (
      <span className="font-mono text-slate-600 dark:text-slate-400">
        {t('{nodes} nodes · {edges} edges', { nodes: nodeCount, edges: edgeCount })}
      </span>
    )}

    <div className="flex flex-wrap items-center gap-1.5">
      <button
        type="button"
        aria-label={t('Zoom out')}
        onClick={onZoomOut}
        className="rounded-md border border-slate-300 dark:border-slate-700 p-1.5 hover:bg-slate-100 dark:hover:bg-slate-800"
      >
        <ZoomOut className="h-3.5 w-3.5" aria-hidden="true" />
      </button>
      <span className="w-12 text-center font-mono text-[11px] tabular-nums text-slate-600 dark:text-slate-400">
        {Math.round(zoom * 100)}%
      </span>
      <button
        type="button"
        aria-label={t('Zoom in')}
        onClick={onZoomIn}
        className="rounded-md border border-slate-300 dark:border-slate-700 p-1.5 hover:bg-slate-100 dark:hover:bg-slate-800"
      >
        <ZoomIn className="h-3.5 w-3.5" aria-hidden="true" />
      </button>
      <button
        type="button"
        aria-label={t('Reset graph view')}
        onClick={onResetView}
        className="rounded-md border border-slate-300 dark:border-slate-700 p-1.5 hover:bg-slate-100 dark:hover:bg-slate-800"
      >
        <Maximize2 className="h-3.5 w-3.5" aria-hidden="true" />
      </button>
      <button
        type="button"
        aria-expanded={showListFallback}
        onClick={onToggleListFallback}
        className={`inline-flex items-center gap-1 rounded-md border px-2.5 py-1 text-xs font-medium ${
          showListFallback
            ? 'border-sky-500 bg-sky-500/15 text-sky-700 dark:text-sky-300'
            : 'border-slate-300 dark:border-slate-700 hover:bg-slate-100 dark:hover:bg-slate-800'
        }`}
      >
        <List className="h-3.5 w-3.5" aria-hidden="true" />
        {t('Accessible Node List ({count})', { count: nodeCount })}
      </button>
    </div>
  </div>
);
