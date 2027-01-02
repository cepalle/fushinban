// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import {
  Compass,
  Grid3x3,
  LayoutGrid,
  PanelRightOpen,
  Pause,
  Play,
  Rows3,
  Search,
  X,
} from 'lucide-react';
import { Link, useNavigate } from 'react-router-dom';
import { exploreApi, type ExploreNode } from '../api/explore';
import { AGGREGATE_REFRESH_MS, queryKeys } from '../api/queryKeys';
import { acquireQueryRootPause } from '../api/sse';
import type { AuthUser } from '../api/types';
import { NodeMosaic, ToneLegend } from '../components/explore/NodeMosaic';
import { NodeTable } from '../components/explore/NodeTable';
import { NodeTile } from '../components/explore/NodeTile';
import { SelectionTrail } from '../components/explore/SelectionTrail';
import { StateBar } from '../components/explore/StateBar';
import type { Tone } from '../components/explore/tone';
import { InspectLink } from '../components/inspector/InspectLink';
import { Figure } from '../components/inspector/InspectorHeader';
import { useInspector } from '../components/inspector/useInspector';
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
  availableNodeTones,
  countNodesByTone,
  explorerKpiLinks,
  filterNodesByTone,
  resolveExplorerKey,
} from '../explore/explorerTriage';
import {
  LEVEL_LABELS,
  cleanSelection,
  explorePath,
  levelsWithin,
  narrowSelection,
  type Selection,
} from '../explore/selection';
import { nodeTarget } from '../explore/targets';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useFilterValues } from '../hooks/useFilterValues';
import { isModalOpen } from '../hooks/useFocusTrap';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { type Message, msg, t } from '../i18n/i18n';
import { assertNever } from '../utils/assertNever';
import { isEditableTarget } from '../utils/keyboard';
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

function isInteractiveTarget(target: EventTarget | null): boolean {
  return (
    target instanceof HTMLElement &&
    Boolean(
      target.closest(
        'button, a[href], summary, input, select, textarea, [role="button"], [role="tab"], [role="menuitem"]',
      ),
    )
  );
}

const KPI_LINK_BASE =
  'group -m-1.5 block min-w-0 rounded-xl p-1.5 transition-colors hover:bg-slate-100 focus-visible:outline-2 focus-visible:outline-sky-500 dark:hover:bg-slate-800/70';

/**
 * The whole installation, one level at a time: from realms to groups, hosts and services, each
 * step within the previous one. The address holds everything: it can be sent as it is.
 */
export const ExplorerPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const navigate = useNavigate();
  const { inspect } = useInspector();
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

  const [paused, setPaused] = useState(false);
  const [toneFilter, setToneFilter] = useState<Tone | null>(null);
  const [activeKey, setActiveKey] = useState<string | null>(null);
  const listContainerRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (!paused) return;
    return acquireQueryRootPause(queryKeys.explore[0]);
  }, [paused]);

  const query = useQuery({
    queryKey: [...queryKeys.explore, params],
    queryFn: () => exploreApi.explore(params),
    placeholderData: keepPreviousData,
    refetchInterval: paused ? false : AGGREGATE_REFRESH_MS,
    refetchOnWindowFocus: !paused,
    refetchOnReconnect: !paused,
  });

  const { data } = query;
  // While the next level loads, the previous one stays on screen, with its own names and links.
  const shownLevel = data?.group_by ?? level;
  const summary = data?.summary;

  const scopeResetKey = JSON.stringify([level, selection, show, state, q, filters.page]);
  useEffect(() => {
    setToneFilter(null);
    setActiveKey(null);
  }, [scopeResetKey]);

  const rawItems = useMemo(() => data?.items ?? [], [data?.items]);
  const availableTones = useMemo(() => availableNodeTones(rawItems), [rawItems]);
  const toneCountsMap = useMemo(() => countNodesByTone(rawItems), [rawItems]);
  const visibleItems = useMemo(
    () => filterNodesByTone(rawItems, toneFilter),
    [rawItems, toneFilter],
  );

  const toggleTone = (tone: Tone) => {
    setToneFilter((prev) => (prev === tone ? null : tone));
    setActiveKey(null);
  };

  // A selection is a place: going there is a step Back can undo, and starts at its first page.
  const pathTo = (next: Selection) => {
    const path = explorePath(next, { show });
    return filters.view ? `${path}${path.includes('?') ? '&' : '?'}view=${filters.view}` : path;
  };
  const linkFor = isGroupLevel(shownLevel)
    ? (node: ExploreNode) => pathTo(narrowSelection(selection, shownLevel, node.key))
    : undefined;

  const visibleKeys = useMemo(() => visibleItems.map((node) => node.key), [visibleItems]);
  const activeIndex = activeKey !== null ? visibleKeys.indexOf(activeKey) : -1;

  const navStateRef = useRef({
    visibleItems,
    activeIndex,
    linkFor,
    selection,
    shownLevel,
    navigate,
    inspect,
  });
  navStateRef.current = {
    visibleItems,
    activeIndex,
    linkFor,
    selection,
    shownLevel,
    navigate,
    inspect,
  };

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      const current = navStateRef.current;
      const command = resolveExplorerKey({
        key: e.key,
        ctrlKey: e.ctrlKey,
        metaKey: e.metaKey,
        altKey: e.altKey,
        shiftKey: e.shiftKey,
        repeat: e.repeat,
        editableTarget: isEditableTarget(e.target),
        interactiveTarget: isInteractiveTarget(e.target),
        modalOpen: isModalOpen(),
        itemCount: current.visibleItems.length,
        activeIndex: current.activeIndex,
      });
      if (command === null) return;
      e.preventDefault();
      switch (command.type) {
        case 'move': {
          const nextNode = current.visibleItems[command.nextIndex];
          setActiveKey(nextNode?.key ?? null);
          break;
        }
        case 'open': {
          const node = current.visibleItems[command.index];
          if (!node) return;
          if (current.linkFor) {
            void current.navigate(current.linkFor(node));
          } else {
            current.inspect(nodeTarget(current.selection, current.shownLevel, node));
          }
          break;
        }
        case 'inspect': {
          const node = current.visibleItems[command.index];
          if (!node) return;
          current.inspect(nodeTarget(current.selection, current.shownLevel, node));
          break;
        }
        default:
          assertNever(command, 'ExplorerKeyCommand');
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, []);

  useEffect(() => {
    if (activeKey === null) return;
    const el = listContainerRef.current?.querySelector<HTMLElement>('[data-explorer-active="true"]');
    if (el && typeof el.scrollIntoView === 'function') {
      el.scrollIntoView({ block: 'nearest' });
    }
  }, [activeKey]);

  const togglePaused = () => {
    const next = !paused;
    setPaused(next);
    if (!next) {
      void query.refetch();
    }
  };

  const kpiLinks = useMemo(() => explorerKpiLinks(selection, level), [selection, level]);
  const levels = levelsWithin(selection);
  const isFiltered = show !== 'all' || state !== '' || q !== '' || toneFilter !== null;

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="inline-flex items-center gap-2 text-2xl font-bold tracking-tight">
            <Compass className="h-6 w-6 text-sky-500" aria-hidden="true" />
            {t('Explorer')}
            {paused && (
              <span className="rounded-full bg-amber-500/15 px-2 py-0.5 font-mono text-[10px] font-semibold uppercase text-amber-800 dark:text-amber-300">
                {t('Paused')}
              </span>
            )}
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
          <button
            type="button"
            aria-pressed={paused}
            aria-label={paused ? t('Resume auto-refresh') : t('Pause auto-refresh')}
            onClick={togglePaused}
            className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors ${
              paused
                ? 'border-amber-500/60 bg-amber-500/15 text-amber-800 hover:bg-amber-500/20 dark:text-amber-300'
                : 'border-slate-300 hover:bg-slate-100 dark:border-slate-700 dark:hover:bg-slate-800'
            }`}
          >
            {paused ? (
              <>
                <Play className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Resume')}
              </>
            ) : (
              <>
                <Pause className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Pause')}
              </>
            )}
          </button>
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
            <Link
              to={kpiLinks.toHandle}
              aria-current={show === 'unhandled' && !state ? 'page' : undefined}
              className={`${KPI_LINK_BASE} ${show === 'unhandled' && !state ? 'bg-sky-500/10 ring-1 ring-sky-500/40' : ''}`}
            >
              <Figure
                label={t('to handle')}
                value={formatCount(summary.unhandled)}
                tone={summary.unhandled > 0 ? 'text-rose-800 dark:text-rose-400' : ''}
              />
            </Link>
            <Link to={kpiLinks.handled} className={KPI_LINK_BASE}>
              <Figure label={t('Handled')} value={formatCount(summary.handled_problems)} />
            </Link>
            <Link to={kpiLinks.impacts} className={KPI_LINK_BASE}>
              <Figure label={t('Impacts')} value={formatCount(summary.impacts)} />
            </Link>
            <Link
              to={kpiLinks.hostsDown}
              aria-current={level === 'host' && state.toUpperCase() === 'DOWN' ? 'page' : undefined}
              className={`${KPI_LINK_BASE} ${level === 'host' && state.toUpperCase() === 'DOWN' ? 'bg-sky-500/10 ring-1 ring-sky-500/40' : ''}`}
            >
              <Figure
                label={t('Hosts down')}
                value={`${formatCount(summary.hosts_down)} / ${formatCount(summary.hosts_total)}`}
                tone={summary.hosts_down > 0 ? 'text-rose-800 dark:text-rose-400' : ''}
              />
            </Link>
            <Link
              to={kpiLinks.servicesInTrouble}
              aria-current={level === 'service' && show === 'problems' ? 'page' : undefined}
              className={`${KPI_LINK_BASE} ${level === 'service' && show === 'problems' ? 'bg-sky-500/10 ring-1 ring-sky-500/40' : ''}`}
            >
              <Figure
                label={t('Services in trouble')}
                value={`${formatCount(summary.services_critical + summary.services_warning + summary.services_unknown)} / ${formatCount(summary.services_total)}`}
                tone={summary.services_critical > 0 ? 'text-rose-800 dark:text-rose-400' : ''}
              />
            </Link>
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
          <div
            ref={listContainerRef}
            className={`space-y-3 transition-opacity ${query.isPlaceholderData ? 'opacity-60' : ''}`}
          >
            {rawItems.length > 0 && (
              <div className="flex flex-wrap items-center justify-between gap-2 px-0.5">
                {view !== 'mosaic' ? (
                  <ToneLegend
                    tones={availableTones}
                    counts={toneCountsMap}
                    activeTone={toneFilter}
                    onToggle={toggleTone}
                  />
                ) : (
                  <span />
                )}
                <span className="hidden font-mono text-[11px] text-slate-500 sm:inline">
                  {t('j/k navigate · Enter open · i inspect')}
                </span>
              </div>
            )}

            {visibleItems.length === 0 ? (
              <div className="rounded-2xl border border-slate-200 bg-white p-10 text-center text-sm text-slate-600 dark:border-slate-800 dark:bg-slate-900/70 dark:text-slate-400">
                <p>{isFiltered ? t('Nothing matches these filters here.') : t('Nothing is monitored here.')}</p>
                {isFiltered && (
                  <button
                    type="button"
                    onClick={() => {
                      setToneFilter(null);
                      setFilters({ show: 'all', state: '', q: '', page: 1 });
                    }}
                    className="mt-3 text-xs font-semibold text-sky-700 hover:underline dark:text-sky-400"
                  >
                    {t('Show everything')}
                  </button>
                )}
              </div>
            ) : view === 'tiles' ? (
              <div className="grid grid-cols-[repeat(auto-fill,minmax(15rem,1fr))] gap-3">
                {visibleItems.map((node) => (
                  <NodeTile
                    key={node.key}
                    node={node}
                    level={shownLevel}
                    selection={selection}
                    to={linkFor?.(node)}
                    active={node.key === activeKey}
                  />
                ))}
              </div>
            ) : (
              <div className="rounded-2xl border border-slate-200 bg-white p-3 dark:border-slate-800 dark:bg-slate-900/70">
                {view === 'mosaic' ? (
                  <NodeMosaic
                    nodes={rawItems}
                    level={shownLevel}
                    selection={selection}
                    linkFor={linkFor}
                    activeTone={toneFilter}
                    onToggleTone={toggleTone}
                    activeKey={activeKey}
                  />
                ) : (
                  <NodeTable
                    nodes={visibleItems}
                    level={shownLevel}
                    selection={selection}
                    linkFor={linkFor}
                    activeKey={activeKey}
                  />
                )}
              </div>
            )}
            {data.total > data.limit && (
              <PaginationBar
                loadedCount={rawItems.length}
                total={data.total}
                pageIndex={filters.page - 1}
                hasPrev={filters.page > 1}
                hasNext={data.offset + rawItems.length < data.total}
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
