// SPDX-License-Identifier: AGPL-3.0-or-later

import { useMemo, useState } from 'react';
import { useInfiniteQuery } from '@tanstack/react-query';
import { Link, useLocation } from 'react-router-dom';
import { Download, PanelRightOpen, Search } from 'lucide-react';
import { useFallbackRefetchInterval } from '../../api/sse';
import type { AuthUser, HostStatus, ServiceStatus } from '../../api/types';
import { useBulkCommands } from '../../hooks/useBulkCommands';
import { useCursorPaginatedList } from '../../hooks/useCursorPaginatedList';
import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { useFilterValues } from '../../hooks/useFilterValues';
import { useUrlSyncedFilters } from '../../hooks/useUrlSyncedFilters';
import { useVirtualList } from '../../hooks/useVirtualList';
import { t } from '../../i18n/i18n';
import { downloadCsvFile } from '../../utils/bulkActions';
import type { ListSort } from '../../utils/listSort';
import { listLinkState, objectPath } from '../../utils/objectLink';
import { BulkActionBar } from '../BulkActionBar';
import { BulkActionModal } from '../BulkActionModal';
import { DataTable } from '../DataTable';
import { FilterCombobox } from '../FilterCombobox';
import { inspectObject } from '../inspector/inspectTarget';
import { useInspector } from '../inspector/useInspector';
import { ListCardControls } from '../ListCardControls';
import { PaginationBar } from '../PaginationBar';
import { QueryStateGuard } from '../QueryStateGuard';
import { SavedFiltersMenu } from '../SavedFiltersMenu';
import {
  BusinessImpactBar,
  ImpactTag,
  ObjectFlagPills,
  StateBadge,
  StateTypePill,
} from '../StateBadge';
import { StateAge, Timestamp } from '../Timestamp';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import type { ObjectListDefinition } from './objectList';

const PAGE_SIZE = 100;
const TYPING_DELAY_MS = 250;

interface Props<T extends HostStatus | ServiceStatus> {
  /** A constant: what it holds is used as the identity of the list. */
  readonly definition: ObjectListDefinition<T>;
  readonly user?: AuthUser;
}

/** The list of hosts, or of services: filters, sorting, pages, selection and its commands. */
export function ObjectListPage<T extends HostStatus | ServiceStatus>({
  definition,
  user,
}: Props<T>) {
  const { page, text } = definition;
  const { search } = useLocation();
  const { inspect } = useInspector();
  const canOperate = Boolean(user && (user.role === 'admin' || user.role === 'operator'));

  const { filters, setFilter } = useUrlSyncedFilters(definition.filters);
  const filterValues = useFilterValues();
  const sorting = { current: filters.sort, onSort: (sort: ListSort) => setFilter('sort', sort) };
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const q = useDebouncedValue(filters.q, TYPING_DELAY_MS);
  const realm = useDebouncedValue(filters.realm.trim(), TYPING_DELAY_MS);
  const group = useDebouncedValue(filters.group.trim(), TYPING_DELAY_MS);
  const query = {
    q: q || undefined,
    state: filters.state || undefined,
    realm: realm || undefined,
    group: group || undefined,
    flag: filters.flag || undefined,
    sort: filters.sort,
    limit: PAGE_SIZE,
  };
  // Another query is another list: back to its first page, with nothing selected.
  const resetKey = JSON.stringify(query);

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
    estimateSize: 56,
    overscan: 8,
  });

  const commands = useBulkCommands(definition, items, resetKey, setNotice);
  const { selection } = commands;
  const acknowledging = commands.modal === 'ack';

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
          {user && <SavedFiltersMenu page={page} user={user} />}
          <button
            type="button"
            disabled={items.length === 0}
            onClick={() => downloadCsvFile(`fushinban-${page}.csv`, definition.toCsv(items))}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
          >
            <Download className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Export CSV')}
          </button>
        </div>
      </div>

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3">
        <div className="relative flex-1 min-w-[200px]">
          <Search className="absolute left-3 top-2.5 h-4 w-4 text-slate-400" aria-hidden="true" />
          <input
            aria-label={t(text.search)}
            value={filters.q}
            onChange={(e) => setFilter('q', e.target.value)}
            placeholder={t(text.searchPlaceholder)}
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent pl-9 pr-3 py-1.5 text-sm focus:border-sky-500 focus:outline-none"
          />
        </div>
        <select
          aria-label={t(text.filterState)}
          value={filters.state}
          onChange={(e) => setFilter('state', e.target.value)}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 text-sm"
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
          label={t(text.filterGroup)}
          placeholder={t(text.groupPlaceholder)}
          value={filters.group}
          options={definition.groupNames(filterValues)}
          onChange={(value) => setFilter('group', value)}
          className="w-44"
        />
        <label className="flex items-center gap-1.5 text-xs font-medium text-slate-600 dark:text-slate-400">
          <input
            type="checkbox"
            checked={filters.flag}
            onChange={(e) => setFilter('flag', e.target.checked)}
          />{' '}{t(text.flag)}
        </label>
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
              className="max-h-[70vh] overflow-auto rounded-2xl border border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900/70 md:max-h-none md:h-[calc(100vh-20rem)] md:min-h-[24rem]"
            >
              <DataTable
                items={items}
                rowKey={definition.getKey}
                empty={t(text.empty)}
                cellPadding="px-4 py-3"
                className="min-w-[960px] table-fixed text-sm"
                rowClassName="group"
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
                    padding: 'px-3 py-3',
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
                      return (
                        <div className="flex items-start justify-between gap-1.5">
                          <div className="min-w-0">
                            <Link
                              to={objectPath(host_name, service_desc)}
                              state={listLinkState(search)}
                              className="font-mono text-xs font-bold text-sky-700 hover:underline dark:text-sky-400"
                            >
                              {label}
                            </Link>
                            <div className="font-mono text-[11px] text-slate-600 dark:text-slate-400">
                              {definition.detail(item)}
                            </div>
                          </div>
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
                        />
                      </div>
                    ),
                  },
                  {
                    label: t('Output'),
                    width: definition.widths.output,
                    className: 'max-w-[340px] truncate font-mono text-xs text-slate-600 dark:text-slate-400',
                    cell: (item) => item.output,
                  },
                  {
                    label: t('Last Check'),
                    width: 'w-[16%]',
                    padding: 'px-3 py-3',
                    className: 'font-mono text-xs text-slate-600 dark:text-slate-400',
                    cell: (item) => <Timestamp value={item.last_check} stacked />,
                  },
                ]}
              />
            </div>
          </>
        )}
      </QueryStateGuard>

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
    </div>
  );
}
