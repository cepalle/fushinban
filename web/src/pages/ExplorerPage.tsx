// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { Compass, LayoutGrid, Grid3x3, PanelRightOpen, Rows3, Search, X } from 'lucide-react';
import { useNavigate } from 'react-router-dom';
import { exploreApi, type ExploreNode } from '../api/explore';
import { AGGREGATE_REFRESH_MS, queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { SelectionTrail } from '../components/explore/SelectionTrail';
import { NodeMosaic } from '../components/explore/NodeMosaic';
import { NodeTable } from '../components/explore/NodeTable';
import { NodeTile } from '../components/explore/NodeTile';
import { StateBar } from '../components/explore/StateBar';
import { InspectLink } from '../components/inspector/InspectLink';
import { Figure } from '../components/inspector/InspectorHeader';
import { PaginationBar } from '../components/PaginationBar';
import { AddToDashboard } from '../components/portal/AddToDashboard';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { SavedFiltersMenu } from '../components/SavedFiltersMenu';
import { SegmentedControl } from '../components/SegmentedControl';
import { WallModeButton } from '../components/WallModeButton';
import {
  EXPLORE_SHOWS,
  EXPLORE_SORTS,
  PAGE_SIZES,
  SHOW_LABELS,
  SORT_LABELS,
  isGroupLevel,
  resolveLevel,
  resolveView,
  type ExploreView,
} from '../explore/explorerState';
import {
  LEVEL_LABELS,
  cleanSelection,
  levelsWithin,
  narrowSelection,
  explorePath,
  type Selection,
} from '../explore/selection';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useFilterValues } from '../hooks/useFilterValues';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { type Message, msg, t } from '../i18n/i18n';
import { formatCount, formatHealth } from '../utils/numberFormat';

const FILTERS = {
  by: { kind: 'string' },
  realm: { kind: 'string' },
  hostgroup: { kind: 'string' },
  servicegroup: { kind: 'string' },
  business_impact: { kind: 'string' },
  check: { kind: 'string' },
  host: { kind: 'string' },
  show: { kind: 'enum', values: EXPLORE_SHOWS, defaultValue: 'all' },
  sort: { kind: 'enum', values: EXPLORE_SORTS, defaultValue: 'severity' },
  state: { kind: 'string' },
  view: { kind: 'string' },
  q: { kind: 'string', trim: false },
  page: { kind: 'number', defaultValue: 1, min: 1 },
} as const satisfies UrlFilterSchema;

const VIEWS = [
  { value: 'mosaic', label: msg('Squares'), icon: Grid3x3 },
  { value: 'tiles', label: msg('Cards'), icon: LayoutGrid },
  { value: 'table', label: msg('Lines'), icon: Rows3 },
] as const satisfies readonly { value: ExploreView; label: Message; icon: typeof Grid3x3 }[];

/**
 * The whole installation, one level at a time: from realms to groups, hosts and services, each
 * step within the previous one. The address holds everything: it can be sent as it is.
 */
export const ExplorerPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const navigate = useNavigate();
  const { filters, setFilters } = useUrlSyncedFilters(FILTERS);
  const { realms } = useFilterValues();
  const { realm, hostgroup, servicegroup, business_impact, check, host, show, sort, state } = filters;
  const selection = useMemo(
    () => cleanSelection({ realm, hostgroup, servicegroup, business_impact, check, host }),
    [realm, hostgroup, servicegroup, business_impact, check, host],
  );
  const level = resolveLevel(filters.by, selection, realms.length !== 1);
  const view = resolveView(filters.view, level);
  const limit = PAGE_SIZES[view];
  const q = useDebouncedValue(filters.q.trim());
  const params = { groupBy: level, selection, show, state, sort, q, limit, offset: (filters.page - 1) * limit };
  const query = useQuery({
    queryKey: [...queryKeys.explore, params],
    queryFn: () => exploreApi.explore(params),
    placeholderData: keepPreviousData,
    refetchInterval: AGGREGATE_REFRESH_MS,
  });

  const { data } = query;
  // While the next level loads, the previous one stays on screen, with its own names and links.
  const shownLevel = data?.group_by ?? level;
  const summary = data?.summary;

  // A selection is a place: going there is a step Back can undo, and starts at its first page.
  const pathTo = (next: Selection) => {
    const path = explorePath(next, { show });
    return filters.view ? `${path}${path.includes('?') ? '&' : '?'}view=${filters.view}` : path;
  };
  const linkFor = isGroupLevel(shownLevel)
    ? (node: ExploreNode) => pathTo(narrowSelection(selection, shownLevel, node.key))
    : undefined;

  const levels = levelsWithin(selection);
  const isFiltered = show !== 'all' || state !== '' || q !== '';

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="inline-flex items-center gap-2 text-2xl font-bold tracking-tight">
            <Compass className="h-6 w-6 text-sky-500" aria-hidden="true" />
            {t('Explorer')}
          </h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('From the whole installation down to one service: click an element to go into it.')}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <SavedFiltersMenu page="explore" user={user} />
          <AddToDashboard
            user={user}
            widget={{ type: 'status', title: '', width: 6, height: 0, scope: selection, config: { detail: view, level, show, sort } }}
          />
          <WallModeButton />
        </div>
      </div>

      <div className="flex flex-wrap items-center justify-between gap-3">
        <SelectionTrail selection={selection} linkTo={pathTo} onRemove={(next) => void navigate(pathTo(next))} />
        <InspectLink
          target={{ kind: 'group', selection }}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:border-slate-700 dark:hover:bg-slate-800"
        >
          <PanelRightOpen className="h-3.5 w-3.5" aria-hidden="true" />
          {t('What is wrong here?')}
        </InspectLink>
      </div>

      {summary && (
        <section aria-label={t('Summary')} className="rounded-2xl border border-slate-200 bg-white p-4 dark:border-slate-800 dark:bg-slate-900/70">
          <div className="grid grid-cols-2 gap-x-6 gap-y-3 sm:grid-cols-3 lg:grid-cols-6">
            <Figure
              label={t('to handle')}
              value={formatCount(summary.unhandled)}
              tone={summary.unhandled > 0 ? 'text-rose-800 dark:text-rose-400' : ''}
            />
            <Figure label={t('Handled')} value={formatCount(summary.handled_problems)} />
            <Figure label={t('Impacts')} value={formatCount(summary.impacts)} />
            <Figure label={t('Hosts down')} value={`${formatCount(summary.hosts_down)} / ${formatCount(summary.hosts_total)}`} />
            <Figure
              label={t('Services in trouble')}
              value={`${formatCount(summary.services_critical + summary.services_warning + summary.services_unknown)} / ${formatCount(summary.services_total)}`}
            />
            <Figure label={t('Health')} value={formatHealth(summary.health_pct)} />
          </div>
          <StateBar node={summary} className="mt-3 h-2.5" />
        </section>
      )}

      <div className="flex flex-wrap items-center justify-between gap-2">
        <SegmentedControl
          label={t('Level of detail')}
          value={level}
          segments={levels.map((value) => ({ value, label: t(LEVEL_LABELS[value]) }))}
          onChange={(by) => setFilters({ by, page: 1, q: '' }, { replace: false })}
        />
        <SegmentedControl
          label={t('Display')}
          value={view}
          segments={VIEWS.map((v) => ({ ...v, label: t(v.label) }))}
          onChange={(value) => setFilters({ view: value, page: 1 })}
          iconsOnly
        />
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <SegmentedControl
          label={t('What to show')}
          value={show}
          segments={EXPLORE_SHOWS.map((value) => ({ value, label: t(SHOW_LABELS[value]) }))}
          onChange={(value) => setFilters({ show: value, page: 1 })}
        />
        <label className="relative min-w-44 flex-1">
          <span className="sr-only">{t('Find by name')}</span>
          <Search className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-slate-500" aria-hidden="true" />
          <input
            type="search"
            value={filters.q}
            placeholder={t('Find by name…')}
            onChange={(e) => setFilters({ q: e.target.value, page: 1 })}
            className="w-full rounded-lg border border-slate-300 bg-white py-1.5 pl-8 pr-3 text-xs focus:outline-none focus-visible:ring-1 focus-visible:ring-sky-500 dark:border-slate-700 dark:bg-slate-900"
          />
        </label>
        {state && (
          <button
            type="button"
            onClick={() => setFilters({ state: '', page: 1 })}
            className="inline-flex items-center gap-1 rounded-lg border border-sky-500/40 bg-sky-500/10 px-2 py-1.5 font-mono text-xs text-sky-800 dark:text-sky-300"
          >
            {state.toUpperCase()}
            <X className="h-3.5 w-3.5" aria-hidden="true" />
            <span className="sr-only">{t('Remove this filter')}</span>
          </button>
        )}
        <select
          aria-label={t('Order')}
          value={sort}
          onChange={(e) => {
            const next = EXPLORE_SORTS.find((known) => known === e.target.value);
            if (next) setFilters({ sort: next, page: 1 });
          }}
          className="rounded-lg border border-slate-300 bg-white px-2.5 py-1.5 text-xs dark:border-slate-700 dark:bg-slate-900"
        >
          {EXPLORE_SORTS.map((value) => (
            <option key={value} value={value}>{t(SORT_LABELS[value])}</option>
          ))}
        </select>
      </div>

      <QueryStateGuard
        isLoading={query.isLoading}
        isError={query.isError}
        error={query.error}
        hasData={data !== undefined}
        loadingLabel={t('Reading the installation…')}
        title={t('Unable to read the installation')}
        onRetry={() => void query.refetch()}
      >
        {data && (
          <div className={`space-y-3 transition-opacity ${query.isPlaceholderData ? 'opacity-60' : ''}`}>
            {data.items.length === 0 ? (
              <div className="rounded-2xl border border-slate-200 bg-white p-10 text-center text-sm text-slate-600 dark:border-slate-800 dark:bg-slate-900/70 dark:text-slate-400">
                <p>{isFiltered ? t('Nothing matches these filters here.') : t('Nothing is monitored here.')}</p>
                {isFiltered && (
                  <button
                    type="button"
                    onClick={() => setFilters({ show: 'all', state: '', q: '', page: 1 })}
                    className="mt-3 text-xs font-semibold text-sky-700 hover:underline dark:text-sky-400"
                  >
                    {t('Show everything')}
                  </button>
                )}
              </div>
            ) : view === 'tiles' ? (
              <div className="grid grid-cols-[repeat(auto-fill,minmax(15rem,1fr))] gap-3">
                {data.items.map((node) => (
                  <NodeTile key={node.key} node={node} level={shownLevel} selection={selection} to={linkFor?.(node)} />
                ))}
              </div>
            ) : (
              <div className="rounded-2xl border border-slate-200 bg-white p-3 dark:border-slate-800 dark:bg-slate-900/70">
                {view === 'mosaic' ? (
                  <NodeMosaic nodes={data.items} level={shownLevel} selection={selection} linkFor={linkFor} />
                ) : (
                  <NodeTable nodes={data.items} level={shownLevel} selection={selection} linkFor={linkFor} />
                )}
              </div>
            )}
            {data.total > data.limit && (
              <PaginationBar
                loadedCount={data.items.length}
                total={data.total}
                pageIndex={filters.page - 1}
                hasPrev={filters.page > 1}
                hasNext={data.offset + data.items.length < data.total}
                isFetching={query.isPlaceholderData}
                onPrev={() => setFilters({ page: filters.page - 1 })}
                onNext={() => setFilters({ page: filters.page + 1 })}
                label={t(LEVEL_LABELS[shownLevel])}
              />
            )}
          </div>
        )}
      </QueryStateGuard>
    </div>
  );
};
