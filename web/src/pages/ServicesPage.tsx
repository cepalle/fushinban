// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { useInfiniteQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Search } from 'lucide-react';
import { api } from '../api/client';
import { useFallbackRefetchInterval } from '../api/sse';
import { serviceStateName, type ServiceStatus } from '../api/types';
import { BusinessImpactBar, ImpactTag, StateBadge, StateTypePill } from '../components/StateBadge';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { PaginationBar } from '../components/PaginationBar';
import { useCursorPaginatedList } from '../hooks/useCursorPaginatedList';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useVirtualList } from '../hooks/useVirtualList';

const DEFAULT_PAGE_SIZE = 100;
const getServiceKey = (s: ServiceStatus) => `${s.host_name}/${s.description}`;

export const ServicesPage: React.FC = () => {
  const [q, setQ] = useState('');
  const [state, setState] = useState('');
  const [bpOnly, setBpOnly] = useState(false);
  const debouncedQ = useDebouncedValue(q, 250);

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
    queryKey: ['services', { q: debouncedQ, state, bp_only: bpOnly, sort: 'impact', limit: DEFAULT_PAGE_SIZE }],
    initialPageParam: '',
    queryFn: ({ pageParam }) =>
      api.servicesPage({
        q: debouncedQ || undefined,
        state: state || undefined,
        bp_only: bpOnly || undefined,
        sort: 'impact',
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
    resetKey: JSON.stringify([debouncedQ, state, bpOnly]),
    hasNextPage,
    isFetchingNextPage,
    isFetchNextPageError,
    error,
    fallbackErrorMessage: 'Failed to load more services',
    fetchNextPage,
  });

  const { scrollRef, virtualizer, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: services.length,
    estimateSize: 56,
    overscan: 8,
  });

  return (
    <div className="space-y-5">
      <div>
        <h1 className="text-2xl font-bold tracking-tight">Services</h1>
        <p className="text-sm text-slate-500 dark:text-slate-400">
          Active checks, passive checks, and composite Shinken Business Process rules.
        </p>
      </div>

      <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3">
        <div className="relative flex-1 min-w-[220px]">
          <Search className="absolute left-3 top-2.5 h-4 w-4 text-slate-400" aria-hidden="true" />
          <input
            aria-label="Filter services"
            value={q}
            onChange={(e) => setQ(e.target.value)}
            placeholder="Filter by host, service, output…"
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent pl-9 pr-3 py-1.5 text-sm focus:border-sky-500 focus:outline-none"
          />
        </div>
        <select
          aria-label="Filter services by state"
          value={state}
          onChange={(e) => setState(e.target.value)}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 text-sm"
        >
          <option value="">All states</option>
          <option value="OK">OK</option>
          <option value="WARNING">WARNING</option>
          <option value="CRITICAL">CRITICAL</option>
          <option value="UNKNOWN">UNKNOWN</option>
          <option value="PENDING">PENDING</option>
        </select>
        <label className="flex items-center gap-1.5 text-xs font-medium text-sky-600 dark:text-sky-400">
          <input
            type="checkbox"
            checked={bpOnly}
            onChange={(e) => setBpOnly(e.target.checked)}
          />{' '}
          BP Rules only
        </label>
      </div>

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError && !data}
        error={error}
        hasData={data !== undefined}
        loadingLabel="Loading services…"
        title="Unable to load services inventory"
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
              label="services"
            />
            {loadMoreError && (
              <div role="alert" className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-600 dark:text-rose-300">
                {loadMoreError}
              </div>
            )}

            <div
              ref={scrollRef}
              data-testid="services-virtual-scroll"
              className="max-h-[640px] overflow-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70"
            >
              <table className="w-full table-fixed text-left text-sm">
                <colgroup>
                  <col className="w-[22%]" />
                  <col className="w-[14%]" />
                  <col className="w-[9%]" />
                  <col className="w-[11%]" />
                  <col className="w-[33%]" />
                  <col className="w-[11%]" />
                </colgroup>
                <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wider text-slate-500">
                  <tr>
                    <th className="px-4 py-3">Host / Service</th>
                    <th className="px-4 py-3">State</th>
                    <th className="px-4 py-3">BI</th>
                    <th className="px-4 py-3">Tags</th>
                    <th className="px-4 py-3">Output</th>
                    <th className="px-4 py-3">Last Check</th>
                  </tr>
                </thead>
                <tbody>
                  {services.length === 0 ? (
                    <tr>
                      <td colSpan={6} className="px-4 py-8 text-center text-slate-400">
                        No services match current filters.
                      </td>
                    </tr>
                  ) : (
                    <>
                      {paddingTop > 0 && (
                        <tr aria-hidden="true">
                          <td colSpan={6} style={{ height: `${paddingTop}px`, padding: 0 }} />
                        </tr>
                      )}
                      {virtualItems.map((vItem) => {
                        const s = services[vItem.index];
                        if (!s) return null;
                        return (
                          <tr
                            key={`${s.host_name}/${s.description}`}
                            ref={virtualizer.measureElement}
                            data-index={vItem.index}
                            className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
                          >
                            <td className="px-4 py-3">
                              <Link
                                to={`/services/${encodeURIComponent(s.host_name)}/${encodeURIComponent(s.description)}`}
                                className="font-mono text-xs font-bold text-sky-600 dark:text-sky-400 hover:underline"
                              >
                                {s.description}
                              </Link>
                              <div className="font-mono text-[11px] text-slate-500">
                                {s.host_name}
                              </div>
                            </td>
                            <td className="px-4 py-3">
                              <div className="flex items-center gap-1.5">
                                <StateBadge state={serviceStateName(s.state)} />
                                <StateTypePill stateType={s.state_type} />
                              </div>
                            </td>
                            <td className="px-4 py-3">
                              <BusinessImpactBar
                                value={s.effective_business_impact}
                                base={s.business_impact}
                              />
                            </td>
                            <td className="px-4 py-3">
                              <div className="flex flex-wrap gap-1">
                                <ImpactTag
                                  isProblem={s.is_problem}
                                  isImpact={s.is_impact}
                                  isBP={Boolean(s.bp_rule)}
                                />
                                {s.acknowledged && (
                                  <span className="rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] text-sky-600 dark:text-sky-300">
                                    ACK
                                  </span>
                                )}
                                {s.in_downtime && (
                                  <span className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] text-amber-600 dark:text-amber-300">
                                    DT
                                  </span>
                                )}
                                {s.flapping && (
                                  <span className="rounded bg-orange-500/20 px-1.5 py-0.5 text-[10px] text-orange-600 dark:text-orange-300">
                                    FLAP
                                  </span>
                                )}
                              </div>
                            </td>
                            <td className="px-4 py-3 max-w-[340px] truncate font-mono text-xs text-slate-600 dark:text-slate-400">
                              {s.output}
                            </td>
                            <td className="px-4 py-3 font-mono text-xs tabular-nums text-slate-500">
                              {s.last_check ? new Date(s.last_check).toLocaleTimeString() : '—'}
                            </td>
                          </tr>
                        );
                      })}
                      {paddingBottom > 0 && (
                        <tr aria-hidden="true">
                          <td colSpan={6} style={{ height: `${paddingBottom}px`, padding: 0 }} />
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
    </div>
  );
};
