// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useMemo, useRef, useState } from 'react';
import { useInfiniteQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { Link, useLocation } from 'react-router-dom';
import {
  Check,
  Clock,
  Download,
  PanelRightOpen,
  RefreshCw,
  Search,
  X,
} from 'lucide-react';
import { api, errorText } from '../../api/client';
import { invalidateAfterCommand } from '../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../api/sse';
import type { AuthUser, HostStatus, ServiceStatus } from '../../api/types';
import { useBulkCommands } from '../../hooks/useBulkCommands';
import { useCursorPaginatedList } from '../../hooks/useCursorPaginatedList';
import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { useFilterValues } from '../../hooks/useFilterValues';
import { useUrlSyncedFilters } from '../../hooks/useUrlSyncedFilters';
import { useVirtualList } from '../../hooks/useVirtualList';
import { phrase, t } from '../../i18n/i18n';
import { downloadBlobFile } from '../../utils/bulkActions';
import type { ListSort } from '../../utils/listSort';
import { formatCount } from '../../utils/numberFormat';
import { listLinkState, objectPath } from '../../utils/objectLink';
import { BulkActionBar } from '../BulkActionBar';
import { BulkActionModal } from '../BulkActionModal';
import { CommandModal, type ModalKind } from '../CommandModals';
import { currentAckOf } from '../commands/commandModalMachine';
import { DataTable } from '../DataTable';
import { FilterCombobox } from '../FilterCombobox';
import { inspectObject, sameTarget } from '../inspector/inspectTarget';
import { useInspector } from '../inspector/useInspector';
import { ListCardControls } from '../ListCardControls';
import { ModalDialog } from '../ModalDialog';
import { PaginationBar } from '../PaginationBar';
import { useTriageKeyboard } from '../problems/useTriageKeyboard';
import { QueryStateGuard } from '../QueryStateGuard';
import { SavedFiltersMenu } from '../SavedFiltersMenu';
import { SegmentedControl } from '../SegmentedControl';
import {
  BusinessImpactBar,
  ImpactTag,
  ObjectFlagPills,
  StateBadge,
  StateTypePill,
} from '../StateBadge';
import { StateAge, Timestamp } from '../Timestamp';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import {
  INVENTORY_DENSITY_STORAGE_KEY,
  classifyInventoryRowTone,
  countActiveObjectListFilters,
  inventoryRowAccentClass,
  isAbortError,
  parseInventoryDensity,
  raceAbort,
  type InventoryDensity,
  type ObjectListDefinition,
  type StateTypeFilterValue,
} from './objectList';

const PAGE_SIZE = 100;
const TYPING_DELAY_MS = 250;

function readInitialDensity(): InventoryDensity {
  try {
    return parseInventoryDensity(localStorage.getItem(INVENTORY_DENSITY_STORAGE_KEY));
  } catch {
    return 'comfortable';
  }
}

interface Props<T extends HostStatus | ServiceStatus> {
  /** A constant: what it holds is used as the identity of the list. */
  readonly definition: ObjectListDefinition<T>;
  readonly user?: AuthUser;
}

/** The list of hosts, or of services: filters, sorting, pages, keyboard triage, selection and its commands. */
export function ObjectListPage<T extends HostStatus | ServiceStatus>({
  definition,
  user,
}: Props<T>) {
  const { page, text } = definition;
  const hasBpFilter = Boolean(definition.hasBpFilter);
  const hasServiceGroupFilter = Boolean(definition.hasServiceGroupFilter);
  const qc = useQueryClient();
  const { search } = useLocation();
  const { target: inspectedTarget, inspect } = useInspector();
  const canOperate = Boolean(user && (user.role === 'admin' || user.role === 'operator'));

  const { filters, setFilter, setFilters } = useUrlSyncedFilters(definition.filters);
  const filterValues = useFilterValues();
  const sorting = { current: filters.sort, onSort: (sort: ListSort) => setFilter('sort', sort) };
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const [singleModal, setSingleModal] = useState<{ kind: ModalKind; item: T } | null>(null);
  const [density, setDensity] = useState<InventoryDensity>(readInitialDensity);

  const changeDensity = (next: InventoryDensity) => {
    setDensity(next);
    try {
      localStorage.setItem(INVENTORY_DENSITY_STORAGE_KEY, next);
    } catch {
      // Ignore restricted storage environments.
    }
  };

  const q = useDebouncedValue(filters.q, TYPING_DELAY_MS);
  const realm = useDebouncedValue(filters.realm.trim(), TYPING_DELAY_MS);
  const hostgroup = useDebouncedValue(filters.hostgroup.trim(), TYPING_DELAY_MS);
  const servicegroup = useDebouncedValue(filters.servicegroup.trim(), TYPING_DELAY_MS);
  const baseQuery = useMemo(
    () => ({
      q: q || undefined,
      state: filters.state || undefined,
      realm: realm || undefined,
      hostgroup: hostgroup || undefined,
      servicegroup: hasServiceGroupFilter ? servicegroup || undefined : undefined,
      problem: filters.problem || undefined,
      unhandled: filters.unhandled || undefined,
      bpOnly: hasBpFilter && filters.bp ? true : undefined,
      flapping: filters.flapping || undefined,
      in_downtime: filters.in_downtime || undefined,
      acknowledged: filters.acknowledged || undefined,
      state_type: filters.state_type || undefined,
      checks_disabled: filters.checks_disabled || undefined,
      notifications_disabled: filters.notifications_disabled || undefined,
      sort: filters.sort,
    }),
    [
      q,
      filters.state,
      realm,
      hostgroup,
      hasServiceGroupFilter,
      servicegroup,
      filters.problem,
      filters.unhandled,
      hasBpFilter,
      filters.bp,
      filters.flapping,
      filters.in_downtime,
      filters.acknowledged,
      filters.state_type,
      filters.checks_disabled,
      filters.notifications_disabled,
      filters.sort,
    ],
  );
  const query = useMemo(() => ({ ...baseQuery, limit: PAGE_SIZE }), [baseQuery]);
  // Another query is another list: back to its first page, with nothing selected.
  const resetKey = JSON.stringify(query);
  const activeFilterCount = countActiveObjectListFilters(filters, {
    hasBpFilter,
    hasServiceGroupFilter,
  });
  const hasActiveFilters = activeFilterCount > 0;

  const {
    data,
    isLoading,
    isError,
    error,
    isFetching,
    isFetchingNextPage,
    isFetchNextPageError,
    hasNextPage,
    fetchNextPage,
    refetch,
  } = useInfiniteQuery({
    queryKey: [...definition.queryKey, query],
    initialPageParam: '',
    queryFn: ({ pageParam }) => definition.fetchPage({ ...query, cursor: pageParam || undefined }),
    getNextPageParam: (lastPage) => lastPage.next_cursor || undefined,
    refetchInterval: useFallbackRefetchInterval(15_000),
  });

  const pages = useMemo(() => data?.pages ?? [], [data?.pages]);
  const {
    items,
    total,
    pageIndex,
    hasPrev,
    hasNext,
    canLoadMore,
    loadMoreError,
    handleNext,
    handlePrev,
    handleLoadMore,
  } = useCursorPaginatedList({
    pages,
    getKey: definition.getKey,
    resetKey,
    hasNextPage,
    isFetchingNextPage,
    isFetchNextPageError,
    error,
    fallbackErrorMessage: t(text.loadMoreFailed),
    fetchNextPage,
  });

  const { scrollRef, ...virtualRows } = useVirtualList({
    count: items.length,
    estimateSize: density === 'compact' ? 40 : 56,
    overscan: 8,
  });

  const commands = useBulkCommands(definition, items, resetKey, setNotice);
  const { selection } = commands;
  const acknowledging = commands.modal === 'ack';

  const forceCheckMutation = useMutation({
    mutationFn: (item: T) => {
      const { object_type, host_name, service_desc } = definition.target(item);
      return api.forceCheck(object_type, host_name, service_desc);
    },
    onSuccess: (_res, item) => {
      const label = definition.name(item);
      setNotice({ kind: 'success', message: phrase('Forced check scheduled for {label}.', { label }) });
      void invalidateAfterCommand(qc);
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: errorText(err, phrase('Force check failed')) });
    },
  });

  const exportAbortRef = useRef<AbortController | null>(null);

  useEffect(() => {
    return () => {
      exportAbortRef.current?.abort();
      exportAbortRef.current = null;
    };
  }, []);

  const exportCsvMutation = useMutation({
    mutationFn: async (controller: AbortController) => {
      try {
        return await raceAbort(
          definition.exportCsv(baseQuery, controller.signal),
          controller.signal,
        );
      } finally {
        if (exportAbortRef.current === controller) {
          exportAbortRef.current = null;
        }
      }
    },
    onSuccess: ({ blob, truncated, rowCount }, controller) => {
      if (controller.signal.aborted) return;
      downloadBlobFile(`fushinban-${page}.csv`, blob);
      if (truncated) {
        setNotice({
          kind: 'warning',
          message: phrase('Export capped at 50,000 rows — narrow your filters to export the rest.'),
        });
      } else {
        setNotice({
          kind: 'success',
          message: phrase('Exported {count} {objectLabel} to CSV.', {
            count: formatCount(rowCount),
            objectLabel: phrase(text.plural),
          }),
        });
      }
    },
    onError: (err, controller) => {
      if (controller.signal.aborted || isAbortError(err)) return;
      setNotice({ kind: 'error', message: errorText(err, phrase('CSV export failed')) });
    },
  });

  const startExportCsv = () => {
    exportAbortRef.current?.abort();
    const controller = new AbortController();
    exportAbortRef.current = controller;
    exportCsvMutation.mutate(controller);
  };

  const cancelExportCsv = () => {
    if (!exportAbortRef.current) return;
    exportAbortRef.current.abort();
    exportAbortRef.current = null;
    setNotice({ kind: 'success', message: phrase('CSV export cancelled.') });
  };

  const itemKeys = useMemo(() => items.map(definition.getKey), [items, definition]);

  const { activeIndex } = useTriageKeyboard({
    itemCount: items.length,
    itemKeys,
    resetKey,
    canOperate,
    onMove: (idx) => {
      virtualRows.virtualizer.scrollToIndex(idx, { align: 'auto' });
    },
    onInspect: (idx) => {
      const item = items[idx];
      if (!item) return;
      const { host_name, service_desc } = definition.target(item);
      inspect(inspectObject(host_name, service_desc));
    },
    onAck: (idx) => {
      const item = items[idx];
      if (!item) return;
      if (!definition.isProblem(item)) {
        setNotice({
          kind: 'error',
          message: phrase('Only problem objects can be acknowledged.'),
        });
        return;
      }
      setSingleModal({ kind: 'ack', item });
    },
    onDowntime: (idx) => {
      const item = items[idx];
      if (item) setSingleModal({ kind: 'downtime', item });
    },
    onRecheck: (idx) => {
      const item = items[idx];
      if (item) forceCheckMutation.mutate(item);
    },
    onToggleSelect: (idx) => {
      const item = items[idx];
      if (item) selection.toggleOne(item);
    },
  });

  useEffect(() => {
    if (activeIndex < 0) return;
    const el = scrollRef.current?.querySelector<HTMLElement>('[data-triage-active="true"]');
    if (el && typeof el.scrollIntoView === 'function') {
      el.scrollIntoView({ block: 'nearest' });
    }
  }, [activeIndex, scrollRef]);

  const clearAllFilters = () =>
    setFilters({
      q: '',
      state: '',
      realm: '',
      hostgroup: '',
      servicegroup: '',
      problem: false,
      unhandled: false,
      bp: false,
      flapping: false,
      in_downtime: false,
      acknowledged: false,
      state_type: '',
      checks_disabled: false,
      notifications_disabled: false,
    });

  const cellPadding = density === 'compact' ? 'px-3 py-1.5' : 'px-4 py-3';
  const selectPadding = density === 'compact' ? 'px-3 py-1.5' : 'px-3 py-3';

  const chipClass = (active: boolean) =>
    `inline-flex h-8 items-center gap-1.5 rounded-lg border px-2.5 text-xs font-medium transition-colors ${
      active
        ? 'border-sky-500/60 bg-sky-500/15 text-sky-800 dark:text-sky-200'
        : 'border-slate-300 bg-slate-50 text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-950 dark:text-slate-300 dark:hover:bg-slate-800'
    }`;

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t(text.title)}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t(text.subtitle)}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <SegmentedControl<InventoryDensity>
            label={t('Row density')}
            value={density}
            onChange={changeDensity}
            segments={[
              { value: 'compact', label: t('Compact') },
              { value: 'comfortable', label: t('Comfortable') },
            ]}
          />
          {user && <SavedFiltersMenu page={page} user={user} />}
          <button
            type="button"
            disabled={items.length === 0 || exportCsvMutation.isPending}
            onClick={startExportCsv}
            className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-slate-300 px-3 text-xs font-medium hover:bg-slate-100 disabled:opacity-40 dark:border-slate-700 dark:hover:bg-slate-800"
          >
            <Download className="h-3.5 w-3.5" aria-hidden="true" />{' '}
            {exportCsvMutation.isPending ? t('Exporting…') : t('Export CSV')}
          </button>
          {exportCsvMutation.isPending && (
            <button
              type="button"
              onClick={cancelExportCsv}
              className="inline-flex h-8 items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 text-xs font-medium text-rose-800 hover:bg-rose-500/20 dark:text-rose-300"
            >
              <X className="h-3.5 w-3.5" aria-hidden="true" />
              {t('Cancel export')}
            </button>
          )}
        </div>
      </div>

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <div className="space-y-2.5 rounded-xl border border-slate-200 bg-white p-3 dark:border-slate-800 dark:bg-slate-900/70">
        <div className="flex flex-wrap items-center gap-2.5">
          <div className="relative min-w-[200px] flex-1">
            <Search className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
            <input
              aria-label={t(text.search)}
              value={filters.q}
              onChange={(e) => setFilter('q', e.target.value)}
              placeholder={t(text.searchPlaceholder)}
              className="h-8 w-full rounded-lg border border-slate-300 bg-transparent pl-8 pr-3 text-xs focus:border-sky-500 focus:outline-none dark:border-slate-700"
            />
          </div>
          <select
            aria-label={t(text.filterState)}
            value={filters.state}
            onChange={(e) => setFilter('state', e.target.value)}
            className="h-8 rounded-lg border border-slate-300 bg-slate-50 px-2.5 font-mono text-xs dark:border-slate-700 dark:bg-slate-950"
          >
            <option value="">{t('All states')}</option>
            {[...definition.states, 'PENDING'].map((state) => (
              <option key={state} value={state}>
                {state}
              </option>
            ))}
          </select>
          <FilterCombobox
            label={t(text.filterRealm)}
            placeholder={t('Realm…')}
            value={filters.realm}
            options={filterValues.realms}
            onChange={(value) => setFilter('realm', value)}
            className="w-36"
          />
          <FilterCombobox
            label={t(text.filterHostGroup)}
            placeholder={t('Hostgroup…')}
            value={filters.hostgroup}
            options={filterValues.hostGroups}
            onChange={(value) => setFilter('hostgroup', value)}
            className="w-40"
          />
          {hasServiceGroupFilter && text.filterServiceGroup && (
            <FilterCombobox
              label={t(text.filterServiceGroup)}
              placeholder={t('Servicegroup…')}
              value={filters.servicegroup}
              options={filterValues.serviceGroups}
              onChange={(value) => setFilter('servicegroup', value)}
              className="w-40"
            />
          )}
        </div>

        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-1.5" role="group" aria-label={t('Quick filters')}>
            <button
              type="button"
              aria-pressed={filters.problem}
              onClick={() => setFilter('problem', !filters.problem)}
              className={chipClass(filters.problem)}
            >
              {t('Problems only')}
            </button>
            <button
              type="button"
              aria-pressed={filters.unhandled}
              onClick={() => setFilter('unhandled', !filters.unhandled)}
              className={chipClass(filters.unhandled)}
            >
              {t('Unhandled only')}
            </button>
            {hasBpFilter && (
              <button
                type="button"
                aria-pressed={filters.bp}
                onClick={() => setFilter('bp', !filters.bp)}
                className={chipClass(filters.bp)}
              >
                {t('BP Rules only')}
              </button>
            )}
            <span
              className="hidden h-4 w-px bg-slate-200 dark:bg-slate-700 sm:inline-block"
              aria-hidden="true"
            />
            <button
              type="button"
              aria-pressed={filters.flapping}
              onClick={() => setFilter('flapping', !filters.flapping)}
              className={chipClass(filters.flapping)}
            >
              {t('Flapping')}
            </button>
            <button
              type="button"
              aria-pressed={filters.in_downtime}
              onClick={() => setFilter('in_downtime', !filters.in_downtime)}
              className={chipClass(filters.in_downtime)}
            >
              {t('In Downtime')}
            </button>
            <button
              type="button"
              aria-pressed={filters.acknowledged}
              onClick={() => setFilter('acknowledged', !filters.acknowledged)}
              className={chipClass(filters.acknowledged)}
            >
              {t('Acknowledged')}
            </button>
            <button
              type="button"
              aria-pressed={filters.checks_disabled}
              onClick={() => setFilter('checks_disabled', !filters.checks_disabled)}
              className={chipClass(filters.checks_disabled)}
            >
              {t('Checks Off')}
            </button>
            <button
              type="button"
              aria-pressed={filters.notifications_disabled}
              onClick={() => setFilter('notifications_disabled', !filters.notifications_disabled)}
              className={chipClass(filters.notifications_disabled)}
            >
              {t('Alerts Off')}
            </button>
            <span
              className="hidden h-4 w-px bg-slate-200 dark:bg-slate-700 sm:inline-block"
              aria-hidden="true"
            />
            <SegmentedControl<StateTypeFilterValue>
              label={t('State type')}
              value={filters.state_type}
              onChange={(value) => setFilter('state_type', value)}
              segments={[
                { value: '', label: t('All') },
                { value: 'hard', label: 'HARD' },
                { value: 'soft', label: 'SOFT' },
              ]}
            />
            {hasActiveFilters && (
              <>
                <span
                  data-testid="active-filters-count"
                  className="inline-flex h-8 items-center rounded-lg border border-sky-500/30 bg-sky-500/10 px-2 font-mono text-[11px] font-semibold text-sky-800 dark:text-sky-200"
                >
                  {activeFilterCount === 1
                    ? t('1 filter active')
                    : t('{count} filters active', { count: activeFilterCount })}
                </span>
                <button
                  type="button"
                  onClick={clearAllFilters}
                  className="inline-flex h-8 items-center gap-1 rounded-lg border border-rose-500/30 bg-rose-500/10 px-2.5 text-xs font-medium text-rose-800 hover:bg-rose-500/20 dark:text-rose-300"
                >
                  <X className="h-3.5 w-3.5" aria-hidden="true" />
                  {t('Reset filters')}
                </button>
              </>
            )}
          </div>
          <span className="hidden font-mono text-[11px] text-slate-500 2xl:inline">
            {canOperate
              ? t('j/k navigate · Space select · Enter inspect · a ack · d downtime · r recheck')
              : t('j/k navigate · Enter inspect')}
          </span>
        </div>
      </div>

      {canOperate && (
        <BulkActionBar
          ariaLabel={t(text.bulkActions)}
          count={selection.selectedCount}
          problemCount={commands.problems.length}
          objectLabel={t(text.counted)}
          busy={commands.busy}
          onRecheck={() => void commands.recheck()}
          onAck={() => commands.setModal('ack')}
          onDowntime={() => commands.setModal('downtime')}
          onToggle={(action) => commands.requestToggle(action)}
          onClear={selection.clear}
        />
      )}

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError && !isFetchNextPageError}
        error={error}
        hasData={data !== undefined}
        loadingLabel={t(text.loading)}
        title={t(text.loadFailed)}
        onRetry={() => void refetch()}
      >
        {data && (
          <>
            <PaginationBar
              loadedCount={items.length}
              total={total}
              pageIndex={pageIndex}
              hasPrev={hasPrev}
              hasNext={hasNext}
              canLoadMore={canLoadMore}
              isFetching={isFetching || isFetchingNextPage}
              onPrev={handlePrev}
              onNext={() => void handleNext()}
              onLoadMore={handleLoadMore}
              label={t(text.plural)}
            />
            {loadMoreError && (
              <div role="alert" className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300">
                {loadMoreError}
              </div>
            )}

            <ListCardControls
              {...sorting}
              allSelected={selection.allVisibleSelected}
              onToggleAll={canOperate ? selection.toggleAll : undefined}
            />
            <div
              ref={scrollRef}
              data-testid={`${page}-virtual-scroll`}
              data-density={density}
              className="max-h-[70vh] overflow-auto rounded-2xl border border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900/70 md:max-h-none md:h-[calc(100vh-20rem)] md:min-h-[24rem]"
            >
              <DataTable
                items={items}
                rowKey={definition.getKey}
                empty={t(text.empty)}
                cellPadding={cellPadding}
                className="min-w-[1040px] table-fixed text-sm"
                rowClassName={(item, idx) => {
                  const { host_name, service_desc } = definition.target(item);
                  const isInspected = sameTarget(
                    inspectedTarget,
                    inspectObject(host_name, service_desc),
                  );
                  const isTriageActive = idx === activeIndex;
                  const tone = classifyInventoryRowTone(
                    definition.stateName(item),
                    definition.isProblem(item),
                    item.acknowledged || item.in_downtime,
                  );
                  return [
                    'group',
                    inventoryRowAccentClass(tone),
                    isInspected ? 'bg-sky-500/10 dark:bg-sky-500/15' : '',
                    isTriageActive
                      ? 'ring-2 ring-inset ring-sky-500/80 bg-sky-500/5 dark:bg-sky-500/10'
                      : '',
                  ]
                    .filter(Boolean)
                    .join(' ');
                }}
                rowProps={(item, idx) => {
                  const { host_name, service_desc } = definition.target(item);
                  const isInspected = sameTarget(
                    inspectedTarget,
                    inspectObject(host_name, service_desc),
                  );
                  const tone = classifyInventoryRowTone(
                    definition.stateName(item),
                    definition.isProblem(item),
                    item.acknowledged || item.in_downtime,
                  );
                  return {
                    'aria-current': isInspected ? 'true' : undefined,
                    'data-triage-active': idx === activeIndex ? 'true' : undefined,
                    'data-urgency': tone,
                  };
                }}
                rows={virtualRows}
                sorting={sorting}
                columns={[
                  canOperate && {
                    label: t('Select'),
                    header: (
                      <input
                        type="checkbox"
                        aria-label={t(text.selectAll)}
                        checked={selection.allVisibleSelected}
                        onChange={selection.toggleAll}
                      />
                    ),
                    width: 'w-[44px]',
                    card: 'select',
                    padding: selectPadding,
                    cell: (item) => (
                      <input
                        type="checkbox"
                        aria-label={definition.selectLabel(item)}
                        checked={selection.isSelected(definition.getKey(item))}
                        onChange={() => selection.toggleOne(item)}
                      />
                    ),
                  },
                  {
                    label: t(text.nameColumn),
                    sort: 'name',
                    width: definition.widths.name,
                    card: 'title',
                    cell: (item) => {
                      const { host_name, service_desc } = definition.target(item);
                      const label = definition.name(item);
                      const isProblemRow = definition.isProblem(item);
                      return (
                        <div className="relative flex items-start justify-between gap-1.5">
                          <div className="min-w-0 flex-1">
                            <Link
                              to={objectPath(host_name, service_desc)}
                              state={listLinkState(search)}
                              title={label}
                              className="block truncate whitespace-nowrap font-mono text-xs font-bold text-sky-700 hover:underline dark:text-sky-400"
                            >
                              {label}
                            </Link>
                            <div
                              title={definition.detail(item)}
                              className="truncate whitespace-nowrap font-mono text-[11px] text-slate-600 dark:text-slate-400"
                            >
                              {definition.detail(item)}
                            </div>
                          </div>
                          <div className="flex shrink-0 items-center gap-0.5">
                            {canOperate && isProblemRow && (
                              <div className="flex items-center gap-0.5 rounded-md transition-opacity sm:absolute sm:right-7 sm:top-0 sm:bg-white/95 sm:opacity-0 sm:shadow-xs sm:group-hover:opacity-100 sm:focus-within:opacity-100 dark:sm:bg-slate-900/95">
                                <button
                                  type="button"
                                  disabled={forceCheckMutation.isPending}
                                  onClick={() => forceCheckMutation.mutate(item)}
                                  aria-label={t('Force check {name}', { name: label })}
                                  title={t('Force check')}
                                  className="inline-flex min-h-7 min-w-7 items-center justify-center rounded-md p-1 text-slate-500 hover:bg-slate-200/70 hover:text-sky-700 disabled:opacity-40 sm:min-h-6 sm:min-w-6 dark:hover:bg-slate-800 dark:hover:text-sky-400"
                                >
                                  <RefreshCw className="h-3 w-3" aria-hidden="true" />
                                </button>
                                <button
                                  type="button"
                                  onClick={() => setSingleModal({ kind: 'ack', item })}
                                  aria-label={t('Acknowledge {name}', { name: label })}
                                  title={t('Acknowledge')}
                                  className="inline-flex min-h-7 min-w-7 items-center justify-center rounded-md p-1 text-sky-700 hover:bg-sky-500/15 sm:min-h-6 sm:min-w-6 dark:text-sky-400"
                                >
                                  <Check className="h-3 w-3" aria-hidden="true" />
                                </button>
                                <button
                                  type="button"
                                  onClick={() => setSingleModal({ kind: 'downtime', item })}
                                  aria-label={t('Schedule downtime for {name}', { name: label })}
                                  title={t('Schedule downtime')}
                                  className="inline-flex min-h-7 min-w-7 items-center justify-center rounded-md p-1 text-amber-700 hover:bg-amber-500/15 sm:min-h-6 sm:min-w-6 dark:text-amber-400"
                                >
                                  <Clock className="h-3 w-3" aria-hidden="true" />
                                </button>
                              </div>
                            )}
                            <button
                              type="button"
                              onClick={() => inspect(inspectObject(host_name, service_desc))}
                              aria-label={t('Inspect {name}', { name: label })}
                              title={t('Open in details panel')}
                              className="inline-flex min-h-8 min-w-8 shrink-0 items-center justify-center rounded-md p-1 text-slate-400 transition-opacity hover:bg-slate-200/70 hover:text-sky-700 focus-visible:opacity-100 sm:min-h-6 sm:min-w-6 sm:opacity-60 sm:group-hover:opacity-100 dark:hover:bg-slate-800 dark:hover:text-sky-400"
                            >
                              <PanelRightOpen className="h-3.5 w-3.5" aria-hidden="true" />
                            </button>
                          </div>
                        </div>
                      );
                    },
                  },
                  {
                    label: t('State'),
                    sort: 'state',
                    width: 'w-[14%]',
                    cell: (item) => (
                      <>
                        <div className="flex items-center gap-1.5">
                          <StateBadge state={definition.stateName(item)} />
                          <StateTypePill stateType={item.state_type} />
                        </div>
                        <StateAge since={item.last_state_change} className="mt-0.5 block" />
                      </>
                    ),
                  },
                  ...(definition.columns?.() ?? []),
                  {
                    label: 'BI',
                    header: <abbr title={t('Business impact')} className="no-underline">BI</abbr>,
                    sort: 'impact',
                    width: 'w-[9%]',
                    cell: (item) => (
                      <BusinessImpactBar
                        value={item.effective_business_impact}
                        base={item.business_impact}
                      />
                    ),
                  },
                  {
                    label: t(text.flagsColumn),
                    width: definition.widths.flags,
                    cell: (item) => (
                      <div className="flex flex-wrap gap-1">
                        <ImpactTag
                          isProblem={item.is_problem}
                          isImpact={item.is_impact}
                          isBP={definition.isBusinessRule?.(item)}
                        />
                        <ObjectFlagPills
                          acknowledged={item.acknowledged}
                          inDowntime={item.in_downtime}
                          flapping={item.flapping}
                          checksDisabled={!item.active_checks_enabled}
                          notificationsDisabled={!item.notifications_enabled}
                        />
                      </div>
                    ),
                  },
                  {
                    label: t('Output'),
                    width: definition.widths.output,
                    className: 'max-w-[340px] truncate font-mono text-xs text-slate-600 dark:text-slate-400',
                    cell: (item) => (
                      <span title={item.output} className="block truncate">
                        {item.output}
                      </span>
                    ),
                  },
                  {
                    label: t('Last Check'),
                    width: 'w-[16%]',
                    padding: selectPadding,
                    className: 'font-mono text-xs text-slate-600 dark:text-slate-400',
                    cell: (item) => <Timestamp value={item.last_check} stacked />,
                  },
                ]}
              />
            </div>
          </>
        )}
      </QueryStateGuard>

      {singleModal && (
        <CommandModal
          kind={singleModal.kind}
          objectType={definition.target(singleModal.item).object_type}
          hostName={definition.target(singleModal.item).host_name}
          serviceDesc={definition.target(singleModal.item).service_desc}
          author={user?.username}
          currentAck={currentAckOf(singleModal.item)}
          onClose={() => setSingleModal(null)}
          onSuccess={() => {
            setNotice({ kind: 'success', message: phrase('Command dispatched successfully.') });
            void invalidateAfterCommand(qc);
          }}
        />
      )}

      <BulkActionModal
        kind={commands.modal}
        count={acknowledging ? commands.problems.length : selection.selectedCount}
        skippedCount={acknowledging ? selection.selectedCount - commands.problems.length : 0}
        acknowledgedCount={commands.acknowledgedCount}
        objectLabel={t(text.counted)}
        busy={commands.busy}
        onClose={() => commands.setModal(null)}
        onSubmitAck={(params) => void commands.acknowledge(params)}
        onSubmitDowntime={(params) => void commands.scheduleDowntime(params)}
      />

      <ModalDialog
        open={commands.confirmToggle !== null}
        busy={commands.busy}
        onClose={() => commands.setConfirmToggle(null)}
        title={
          commands.confirmToggle === 'disable_notifications'
            ? t('Confirm Bulk Disable Alerts')
            : t('Confirm Bulk Disable Checks')
        }
        titleClassName="text-rose-700 dark:text-rose-300"
      >
        <div className="space-y-4">
          <p className="text-sm text-slate-700 dark:text-slate-300">
            {commands.confirmToggle === 'disable_notifications'
              ? t(
                  'Disable notifications on {count} selected {objectLabel}? Alerts will stay suppressed until re-enabled.',
                  { count: selection.selectedCount, objectLabel: t(text.counted) },
                )
              : t(
                  'Disable active checks on {count} selected {objectLabel}? Active monitoring checks will pause until re-enabled.',
                  { count: selection.selectedCount, objectLabel: t(text.counted) },
                )}
          </p>
          <div className="flex justify-end gap-2 pt-2">
            <button
              type="button"
              disabled={commands.busy}
              onClick={() => commands.setConfirmToggle(null)}
              className="rounded-lg border border-slate-300 px-3 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-100 disabled:opacity-50 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
            >
              {t('Cancel')}
            </button>
            <button
              type="button"
              disabled={commands.busy || selection.selectedCount === 0}
              onClick={() => {
                if (commands.confirmToggle) void commands.toggle(commands.confirmToggle);
              }}
              className="rounded-lg bg-rose-700 px-4 py-1.5 text-xs font-semibold text-white hover:bg-rose-800 disabled:opacity-50"
            >
              {commands.busy
                ? t('Applying…')
                : commands.confirmToggle === 'disable_notifications'
                  ? t('Disable alerts on {count}', { count: selection.selectedCount })
                  : t('Disable checks on {count}', { count: selection.selectedCount })}
            </button>
          </div>
        </div>
      </ModalDialog>
    </div>
  );
}
