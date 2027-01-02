// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import {
  ChevronDown,
  ChevronUp,
  List,
  Map as MapIcon,
  Maximize2,
  Search,
  X,
  ZoomIn,
  ZoomOut,
} from 'lucide-react';
import type { ImpactGraphNode } from '../../api/types';
import { t } from '../../i18n/i18n';

export interface ImpactGraphFilterState {
  root: string;
  radius: number;
  maxNodes: number;
  realm?: string;
  problemsOnly?: boolean;
}

interface Props {
  nodeCount: number;
  edgeCount: number;
  rootCandidates: readonly ImpactGraphNode[];
  realms?: readonly string[];
  filter?: ImpactGraphFilterState;
  onFilterChange?: (next: ImpactGraphFilterState) => void;
  findQuery: string;
  findMatchIndex: number;
  findMatchCount: number;
  onFindQueryChange: (q: string) => void;
  onFindPrev: () => void;
  onFindNext: () => void;
  zoom: number;
  showListFallback: boolean;
  showMinimap: boolean;
  onZoomOut: () => void;
  onZoomIn: () => void;
  onFitView: () => void;
  onToggleMinimap: () => void;
  onToggleListFallback: () => void;
}

export const ImpactGraphToolbar: React.FC<Props> = ({
  nodeCount,
  edgeCount,
  rootCandidates,
  realms = [],
  filter,
  onFilterChange,
  findQuery,
  findMatchIndex,
  findMatchCount,
  onFindQueryChange,
  onFindPrev,
  onFindNext,
  zoom,
  showListFallback,
  showMinimap,
  onZoomOut,
  onZoomIn,
  onFitView,
  onToggleMinimap,
  onToggleListFallback,
}) => {
  const [rootFocused, setRootFocused] = useState(false);

  const matchingRootSuggestions = useMemo(() => {
    if (!filter) return [];
    const q = filter.root.trim().toLowerCase();
    const list = q
      ? rootCandidates.filter(
          (n) =>
            n.host_name.toLowerCase().includes(q) ||
            n.label.toLowerCase().includes(q) ||
            n.id.toLowerCase().includes(q),
        )
      : rootCandidates;
    return list.slice(0, 12);
  }, [filter, rootCandidates]);

  const realmOptions = useMemo(() => {
    const set = new Set<string>(realms);
    if (filter?.realm) set.add(filter.realm);
    return Array.from(set).sort((a, b) => a.localeCompare(b));
  }, [realms, filter?.realm]);

  return (
    <div className="flex flex-wrap items-center justify-between gap-2.5 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 px-3.5 py-2.5 text-xs">
      {filter && onFilterChange ? (
        <div className="flex flex-wrap items-center gap-2.5">
          <div className="relative inline-flex items-center gap-1.5">
            <label htmlFor="impact-root-input" className="text-slate-600 dark:text-slate-400">
              {t('Root:')}
            </label>
            <div className="relative">
              <input
                id="impact-root-input"
                aria-label={t('Root node filter')}
                role="combobox"
                aria-expanded={rootFocused && matchingRootSuggestions.length > 0}
                aria-controls="impact-root-suggestions"
                aria-autocomplete="list"
                autoComplete="off"
                value={filter.root}
                onFocus={() => setRootFocused(true)}
                onBlur={() => setRootFocused(false)}
                onChange={(e) => onFilterChange({ ...filter, root: e.target.value })}
                placeholder={t('All nodes')}
                className="h-8 w-36 rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 pl-2 pr-6 font-mono text-xs focus:border-sky-500 focus:outline-none"
              />
              {filter.root && (
                <button
                  type="button"
                  aria-label={t('Clear root filter')}
                  onMouseDown={(e) => e.preventDefault()}
                  onClick={() => onFilterChange({ ...filter, root: '' })}
                  className="absolute right-1.5 top-1/2 -translate-y-1/2 rounded p-0.5 text-slate-500 hover:text-slate-900 dark:hover:text-slate-100"
                >
                  <X className="h-3 w-3" aria-hidden="true" />
                </button>
              )}
              {rootFocused && matchingRootSuggestions.length > 0 && (
                <ul
                  id="impact-root-suggestions"
                  role="listbox"
                  aria-label={t('Root node suggestions')}
                  className="absolute left-0 top-full z-30 mt-1 max-h-52 w-60 overflow-y-auto rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 py-1 shadow-lg"
                >
                  {matchingRootSuggestions.map((n) => {
                    const value = n.object_type === 'host' ? n.host_name : n.id;
                    return (
                      <li key={n.id} role="option" aria-selected={filter.root === value}>
                        <button
                          type="button"
                          onMouseDown={(e) => e.preventDefault()}
                          onClick={() => {
                            onFilterChange({ ...filter, root: value });
                            setRootFocused(false);
                          }}
                          className="flex w-full items-center justify-between gap-2 px-2.5 py-1.5 text-left font-mono text-[11px] hover:bg-slate-100 dark:hover:bg-slate-800"
                        >
                          <span className="truncate">{value}</span>
                          {n.is_problem && (
                            <span className="shrink-0 rounded bg-rose-500/15 px-1 py-0.5 text-[9px] font-semibold text-rose-700 dark:text-rose-300">
                              ROOT
                            </span>
                          )}
                        </button>
                      </li>
                    );
                  })}
                </ul>
              )}
            </div>
          </div>

          <label className="inline-flex items-center gap-1.5">
            <span className="text-slate-600 dark:text-slate-400">{t('Radius:')}</span>
            <select
              aria-label={t('Subgraph radius')}
              value={filter.radius}
              onChange={(e) => onFilterChange({ ...filter, radius: Number(e.target.value) })}
              className="h-8 rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-2 font-mono text-xs"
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
              className="h-8 rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-2 font-mono text-xs"
            >
              {[100, 250, 500, 1000].map((cap) => (
                <option key={cap} value={cap}>
                  {cap}
                </option>
              ))}
            </select>
          </label>

          {realmOptions.length > 0 && (
            <label className="inline-flex items-center gap-1.5">
              <span className="text-slate-600 dark:text-slate-400">{t('Realm:')}</span>
              <select
                aria-label={t('Filter graph by realm')}
                value={filter.realm ?? ''}
                onChange={(e) => onFilterChange({ ...filter, realm: e.target.value })}
                className="h-8 rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-2 font-mono text-xs"
              >
                <option value="">{t('All realms')}</option>
                {realmOptions.map((realm) => (
                  <option key={realm} value={realm}>
                    {realm}
                  </option>
                ))}
              </select>
            </label>
          )}

          <label
            className={`inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-md border px-2.5 text-xs font-medium select-none ${
              filter.problemsOnly
                ? 'border-rose-500/50 bg-rose-500/15 text-rose-800 dark:text-rose-300'
                : 'border-slate-300 dark:border-slate-700 text-slate-700 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'
            }`}
          >
            <input
              type="checkbox"
              checked={filter.problemsOnly === true}
              onChange={(e) => onFilterChange({ ...filter, problemsOnly: e.target.checked })}
              className="h-3.5 w-3.5 accent-rose-600"
            />
            <span>{t('Problems only')}</span>
          </label>
        </div>
      ) : (
        <span className="font-mono text-slate-600 dark:text-slate-400">
          {t('{nodes} nodes · {edges} edges', { nodes: nodeCount, edges: edgeCount })}
        </span>
      )}

      <div className="flex flex-wrap items-center gap-1.5">
        <div className="inline-flex h-8 items-center rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-2 focus-within:border-sky-500">
          <Search className="mr-1.5 h-3.5 w-3.5 shrink-0 text-slate-500" aria-hidden="true" />
          <input
            type="search"
            aria-label={t('Find node in graph')}
            value={findQuery}
            onChange={(e) => onFindQueryChange(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter') {
                e.preventDefault();
                if (e.shiftKey) onFindPrev();
                else onFindNext();
              }
            }}
            placeholder={t('Find node…')}
            className="w-28 bg-transparent font-mono text-xs focus:outline-none sm:w-36"
          />
          {findQuery.trim() !== '' && (
            <span className="ml-1.5 flex items-center gap-0.5 font-mono text-[10px] tabular-nums text-slate-600 dark:text-slate-400">
              <span>
                {findMatchCount > 0 ? `${findMatchIndex + 1}/${findMatchCount}` : '0/0'}
              </span>
              {findMatchCount > 1 && (
                <>
                  <button
                    type="button"
                    aria-label={t('Previous matching node')}
                    onClick={onFindPrev}
                    className="rounded p-0.5 hover:bg-slate-200 dark:hover:bg-slate-800"
                  >
                    <ChevronUp className="h-3 w-3" aria-hidden="true" />
                  </button>
                  <button
                    type="button"
                    aria-label={t('Next matching node')}
                    onClick={onFindNext}
                    className="rounded p-0.5 hover:bg-slate-200 dark:hover:bg-slate-800"
                  >
                    <ChevronDown className="h-3 w-3" aria-hidden="true" />
                  </button>
                </>
              )}
            </span>
          )}
        </div>

        <button
          type="button"
          aria-label={t('Zoom out')}
          onClick={onZoomOut}
          className="inline-flex h-8 w-8 items-center justify-center rounded-md border border-slate-300 dark:border-slate-700 hover:bg-slate-100 dark:hover:bg-slate-800"
        >
          <ZoomOut className="h-3.5 w-3.5" aria-hidden="true" />
        </button>
        <span className="w-11 text-center font-mono text-[11px] tabular-nums text-slate-600 dark:text-slate-400">
          {Math.round(zoom * 100)}%
        </span>
        <button
          type="button"
          aria-label={t('Zoom in')}
          onClick={onZoomIn}
          className="inline-flex h-8 w-8 items-center justify-center rounded-md border border-slate-300 dark:border-slate-700 hover:bg-slate-100 dark:hover:bg-slate-800"
        >
          <ZoomIn className="h-3.5 w-3.5" aria-hidden="true" />
        </button>
        <button
          type="button"
          aria-label={t('Reset graph view')}
          title={t('Fit view')}
          onClick={onFitView}
          className="inline-flex h-8 items-center gap-1 rounded-md border border-slate-300 dark:border-slate-700 px-2 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
        >
          <Maximize2 className="h-3.5 w-3.5" aria-hidden="true" />
          <span className="hidden sm:inline">{t('Fit view')}</span>
        </button>
        <button
          type="button"
          aria-pressed={showMinimap}
          aria-label={t('Toggle overview minimap')}
          title={t('Overview minimap')}
          onClick={onToggleMinimap}
          className={`inline-flex h-8 w-8 items-center justify-center rounded-md border ${
            showMinimap
              ? 'border-sky-500 bg-sky-500/15 text-sky-700 dark:text-sky-300'
              : 'border-slate-300 dark:border-slate-700 hover:bg-slate-100 dark:hover:bg-slate-800'
          }`}
        >
          <MapIcon className="h-3.5 w-3.5" aria-hidden="true" />
        </button>
        <button
          type="button"
          aria-expanded={showListFallback}
          onClick={onToggleListFallback}
          className={`inline-flex h-8 items-center gap-1 rounded-md border px-2.5 text-xs font-medium ${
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
};
