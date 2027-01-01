// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useLocation } from 'react-router-dom';
import { Download, Search } from 'lucide-react';
import { api } from '../api/client';
import { invalidateAfterCommand, queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import { serviceHasProblem, serviceStateName, type AuthUser, type ServiceStatus } from '../api/types';
import { BulkActionBar } from '../components/BulkActionBar';
import {
  BulkActionModal,
  type BulkAckParams,
  type BulkDowntimeParams,
  type BulkModalKind,
} from '../components/BulkActionModal';
import {
  BusinessImpactBar,
  ImpactTag,
  ObjectFlagPills,
  StateBadge,
  StateTypePill,
} from '../components/StateBadge';
import { FilterCombobox } from '../components/FilterCombobox';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { SavedFiltersMenu } from '../components/SavedFiltersMenu';
import { PaginationBar } from '../components/PaginationBar';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { ListCardControls } from '../components/ListCardControls';
import { SortableHeader } from '../components/SortableHeader';
import { StateAge, Timestamp } from '../components/Timestamp';
import { useBulkSelection } from '../hooks/useBulkSelection';
import { useCursorPaginatedList } from '../hooks/useCursorPaginatedList';
import { useFilterValues } from '../hooks/useFilterValues';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { useVirtualList } from '../hooks/useVirtualList';
import {
  buildServicesCsv,
  downloadCsvFile,
  formatBulkNotice,
  runBounded,
} from '../utils/bulkActions';
import { LIST_SORTS, type ListSort } from '../utils/listSort';
import { listLinkState, objectPath } from '../utils/objectLink';
import { phrase, t } from '../i18n/i18n';

const DEFAULT_PAGE_SIZE = 100;
const getServiceKey = (s: ServiceStatus) => `${s.host_name}/${s.description}`;

const SERVICES_FILTER_SCHEMA = {
  q: { kind: 'string' },
  state: { kind: 'string' },
  realm: { kind: 'string' },
  servicegroup: { kind: 'string' },
  bpOnly: { kind: 'boolean', param: 'bp' },
  sort: { kind: 'enum', values: LIST_SORTS, defaultValue: 'impact' },
} as const satisfies UrlFilterSchema;

export const ServicesPage: React.FC<{ user?: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const { search } = useLocation();
  const canOperate = Boolean(user && (user.role === 'admin' || user.role === 'operator'));

  const { filters, setFilter } = useUrlSyncedFilters(SERVICES_FILTER_SCHEMA);
  const filterValues = useFilterValues();
  const sorting = { current: filters.sort, onSort: (sort: ListSort) => setFilter('sort', sort) };
  const debouncedQ = useDebouncedValue(filters.q, 250);
  const debouncedRealm = useDebouncedValue(filters.realm.trim(), 250);
  const debouncedServicegroup = useDebouncedValue(filters.servicegroup.trim(), 250);

  const [bulkModal, setBulkModal] = useState<BulkModalKind>(null);
  const [bulkBusy, setBulkBusy] = useState(false);
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const filterResetKey = JSON.stringify([
    debouncedQ,
    filters.state,
    debouncedRealm,
    debouncedServicegroup,
    filters.bpOnly,
    filters.sort,
  ]);

  const refetchInterval = useFallbackRefetchInterval(15_000);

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
    queryKey: [
      ...queryKeys.services,
      {
        q: debouncedQ,
        state: filters.state,
        realm: debouncedRealm,
        servicegroup: debouncedServicegroup,
        bp_only: filters.bpOnly,
        sort: filters.sort,
        limit: DEFAULT_PAGE_SIZE,
      },
    ],
    initialPageParam: '',
    queryFn: ({ pageParam }) =>
      api.servicesPage({
        q: debouncedQ || undefined,
        state: filters.state || undefined,
        realm: debouncedRealm || undefined,
        servicegroup: debouncedServicegroup || undefined,
        bp_only: filters.bpOnly || undefined,
        sort: filters.sort,
        limit: DEFAULT_PAGE_SIZE,
        cursor: pageParam || undefined,
      }),
    getNextPageParam: (lastPage) => lastPage.next_cursor || undefined,
    refetchInterval,
  });

  const pages = useMemo(() => data?.pages ?? [], [data?.pages]);
  const {
    items: services,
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
    getKey: getServiceKey,
    resetKey: filterResetKey,
    hasNextPage,
    isFetchingNextPage,
    isFetchNextPageError,
    error,
    fallbackErrorMessage: t('Failed to load more services'),
    fetchNextPage,
  });

  const { scrollRef, virtualizer, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: services.length,
    estimateSize: 56,
    overscan: 8,
  });

  const {
    selectedItems,
    selectedCount,
    allVisibleSelected,
    isSelected,
    toggleOne,
    toggleAll,
    clear: clearSelection,
  } = useBulkSelection(services, getServiceKey, filterResetKey);

  // Only problems can be acknowledged.
  const selectedProblems = selectedItems.filter((s) => serviceHasProblem(s.state));

  const handleBulkRecheck = async () => {
    if (selectedItems.length === 0) return;
    setBulkBusy(true);
    try {
      const res = await runBounded(
        selectedItems,
        5,
        (s) => api.forceCheck('service', s.host_name, s.description),
        (s) => `${s.host_name}/${s.description}`,
      );
      setNotice(formatBulkNotice(phrase('Bulk recheck'), phrase('service(s)'), res));
      clearSelection();
      void invalidateAfterCommand(qc);
    } finally {
      setBulkBusy(false);
    }
  };

  const handleBulkAck = async (params: BulkAckParams) => {
    const targets = params.includeAcknowledged
      ? selectedProblems
      : selectedProblems.filter((s) => !s.acknowledged);
    if (targets.length === 0) return;
    setBulkBusy(true);
    try {
      const res = await runBounded(
        targets,
        5,
        (s) =>
          api.acknowledge({
            object_type: 'service',
            host_name: s.host_name,
            service_desc: s.description,
            comment: params.comment,
            sticky: params.sticky,
            persistent: params.persistent,
            notify: params.notify,
          }),
        (s) => `${s.host_name}/${s.description}`,
      );
      setNotice(formatBulkNotice(phrase('Bulk acknowledge'), phrase('service(s)'), res));
      setBulkModal(null);
      clearSelection();
      void invalidateAfterCommand(qc);
    } finally {
      setBulkBusy(false);
    }
  };

  const handleBulkDowntime = async (params: BulkDowntimeParams) => {
    if (selectedItems.length === 0) return;
    setBulkBusy(true);
    try {
      const res = await runBounded(
        selectedItems,
        5,
        (s) =>
          api.scheduleDowntime({
            object_type: 'service',
            host_name: s.host_name,
            service_desc: s.description,
            comment: params.comment,
            start_time: params.startTime,
            end_time: params.endTime,
          }),
        (s) => `${s.host_name}/${s.description}`,
      );
      setNotice(formatBulkNotice(phrase('Bulk downtime'), phrase('service(s)'), res));
      setBulkModal(null);
      clearSelection();
      void invalidateAfterCommand(qc);
    } finally {
      setBulkBusy(false);
    }
  };

  const colCount = canOperate ? 7 : 6;

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('Services')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Active checks, passive checks, and composite Business Process rules.')}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {user && <SavedFiltersMenu page="services" user={user} />}
          <button
            type="button"
            disabled={services.length === 0}
            onClick={() => downloadCsvFile('fushinban-services.csv', buildServicesCsv(services))}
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
            aria-label={t('Filter services')}
            value={filters.q}
            onChange={(e) => setFilter('q', e.target.value)}
            placeholder={t('Filter by host, service, output…')}
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent pl-9 pr-3 py-1.5 text-sm focus:border-sky-500 focus:outline-none"
          />
        </div>
        <select
          aria-label={t('Filter services by state')}
          value={filters.state}
          onChange={(e) => setFilter('state', e.target.value)}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 text-sm"
        >
          <option value="">{t('All states')}</option>
          <option value="OK">OK</option>
          <option value="WARNING">WARNING</option>
          <option value="CRITICAL">CRITICAL</option>
          <option value="UNKNOWN">UNKNOWN</option>
          <option value="PENDING">PENDING</option>
        </select>
        <FilterCombobox
          label={t('Filter services by realm')}
          placeholder={t('Realm…')}
          value={filters.realm}
          options={filterValues.realms}
          onChange={(value) => setFilter('realm', value)}
          className="w-36"
        />
        <FilterCombobox
          label={t('Filter services by servicegroup')}
          placeholder={t('Servicegroup…')}
          value={filters.servicegroup}
          options={filterValues.serviceGroups}
          onChange={(value) => setFilter('servicegroup', value)}
          className="w-44"
        />
        <label className="flex items-center gap-1.5 text-xs font-medium text-sky-700 dark:text-sky-400">
          <input
            type="checkbox"
            checked={filters.bpOnly}
            onChange={(e) => setFilter('bpOnly', e.target.checked)}
          />{' '}{t('BP Rules only')}
        </label>
      </div>

      {canOperate && (
        <BulkActionBar
          ariaLabel={t('Bulk service actions')}
          count={selectedCount}
          problemCount={selectedProblems.length}
          objectLabel={t('service(s)')}
          busy={bulkBusy}
          onRecheck={() => void handleBulkRecheck()}
          onAck={() => setBulkModal('ack')}
          onDowntime={() => setBulkModal('downtime')}
          onClear={clearSelection}
        />
      )}

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError && !isFetchNextPageError}
        error={error}
        hasData={data !== undefined}
        loadingLabel={t('Loading services…')}
        title={t('Unable to load services inventory')}
        onRetry={() => void refetch()}
      >
        {data && (
          <>
            <PaginationBar
              loadedCount={services.length}
              total={total}
              pageIndex={pageIndex}
              hasPrev={hasPrev}
              hasNext={hasNext}
              canLoadMore={canLoadMore}
              isFetching={isFetching || isFetchingNextPage}
              onPrev={handlePrev}
              onNext={() => void handleNext()}
              onLoadMore={handleLoadMore}
              label={t('services')}
            />
            {loadMoreError && (
              <div role="alert" className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300">
                {loadMoreError}
              </div>
            )}

            <ListCardControls
              {...sorting}
              allSelected={allVisibleSelected}
              onToggleAll={canOperate ? toggleAll : undefined}
            />
            <div
              ref={scrollRef}
              data-testid="services-virtual-scroll"
              className="max-h-[640px] overflow-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70"
            >
              <table className="card-table w-full min-w-[960px] table-fixed text-left text-sm">
                <colgroup>
                  {canOperate && <col className="w-[44px]" />}
                  <col className="w-[22%]" />
                  <col className="w-[14%]" />
                  <col className="w-[9%]" />
                  <col className="w-[11%]" />
                  <col className="w-[28%]" />
                  <col className="w-[16%]" />
                </colgroup>
                <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
                  <tr>
                    {canOperate && (
                      <th className="px-3 py-3">
                        <input
                          type="checkbox"
                          aria-label={t('Select all visible services')}
                          checked={allVisibleSelected}
                          onChange={toggleAll}
                        />
                      </th>
                    )}
                    <SortableHeader column="name" {...sorting}>
                      {t('Host / Service')}
                    </SortableHeader>
                    <SortableHeader column="state" {...sorting}>
                      {t('State')}
                    </SortableHeader>
                    <SortableHeader column="impact" {...sorting}>
                      <abbr title={t('Business impact')} className="no-underline">BI</abbr>
                    </SortableHeader>
                    <th className="px-4 py-3">{t('Tags')}</th>
                    <th className="px-4 py-3">{t('Output')}</th>
                    <th className="px-3 py-3">{t('Last Check')}</th>
                  </tr>
                </thead>
                <tbody>
                  {services.length === 0 ? (
                    <tr>
                      <td colSpan={colCount} className="px-4 py-8 text-center text-slate-600 dark:text-slate-400">
                        {t('No services match current filters.')}
                      </td>
                    </tr>
                  ) : (
                    <>
                      {paddingTop > 0 && (
                        <tr aria-hidden="true">
                          <td colSpan={colCount} style={{ height: `${paddingTop}px`, padding: 0 }} />
                        </tr>
                      )}
                      {virtualItems.map((vItem) => {
                        const s = services[vItem.index];
                        if (!s) return null;
                        const sKey = getServiceKey(s);
                        return (
                          <tr
                            key={sKey}
                            ref={virtualizer.measureElement}
                            data-index={vItem.index}
                            className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
                          >
                            {canOperate && (
                              <td data-card="select" className="px-3 py-3">
                                <input
                                  type="checkbox"
                                  aria-label={t('Select service {host} / {service}', { host: s.host_name, service: s.description })}
                                  checked={isSelected(sKey)}
                                  onChange={() => toggleOne(s)}
                                />
                              </td>
                            )}
                            <td data-card="title" className="px-4 py-3">
                              <Link
                                to={objectPath(s.host_name, s.description)}
                                state={listLinkState(search)}
                                className="font-mono text-xs font-bold text-sky-700 dark:text-sky-400 hover:underline"
                              >
                                {s.description}
                              </Link>
                              <div className="font-mono text-[11px] text-slate-600 dark:text-slate-400">
                                {s.host_name}
                              </div>
                            </td>
                            <td data-label={t('State')} className="px-4 py-3">
                              <div className="flex items-center gap-1.5">
                                <StateBadge state={serviceStateName(s.state)} />
                                <StateTypePill stateType={s.state_type} />
                              </div>
                              <StateAge since={s.last_state_change} className="mt-0.5 block" />
                            </td>
                            <td data-label="BI" className="px-4 py-3">
                              <BusinessImpactBar
                                value={s.effective_business_impact}
                                base={s.business_impact}
                              />
                            </td>
                            <td data-label={t('Tags')} className="px-4 py-3">
                              <div className="flex flex-wrap gap-1">
                                <ImpactTag
                                  isProblem={s.is_problem}
                                  isImpact={s.is_impact}
                                  isBP={Boolean(s.bp_rule)}
                                />
                                <ObjectFlagPills
                                  acknowledged={s.acknowledged}
                                  inDowntime={s.in_downtime}
                                  flapping={s.flapping}
                                />
                              </div>
                            </td>
                            <td data-label={t('Output')} className="px-4 py-3 max-w-[340px] truncate font-mono text-xs text-slate-600 dark:text-slate-400">
                              {s.output}
                            </td>
                            <td data-label={t('Last Check')} className="px-3 py-3 font-mono text-xs text-slate-600 dark:text-slate-400">
                              <Timestamp value={s.last_check} stacked />
                            </td>
                          </tr>
                        );
                      })}
                      {paddingBottom > 0 && (
                        <tr aria-hidden="true">
                          <td colSpan={colCount} style={{ height: `${paddingBottom}px`, padding: 0 }} />
                        </tr>
                      )}
                    </>
                  )}
                </tbody>
              </table>
            </div>
          </>
        )}
      </QueryStateGuard>

      <BulkActionModal
        kind={bulkModal}
        count={bulkModal === 'ack' ? selectedProblems.length : selectedCount}
        skippedCount={bulkModal === 'ack' ? selectedCount - selectedProblems.length : 0}
        acknowledgedCount={selectedProblems.filter((s) => s.acknowledged).length}
        objectLabel={t('service(s)')}
        busy={bulkBusy}
        onClose={() => setBulkModal(null)}
        onSubmitAck={(params) => void handleBulkAck(params)}
        onSubmitDowntime={(params) => void handleBulkDowntime(params)}
      />
    </div>
  );
};
