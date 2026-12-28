// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Search } from 'lucide-react';
import { api } from '../api/client';
import { useFallbackRefetchInterval } from '../api/sse';
import { hostStateName, type HostStatus } from '../api/types';
import { BusinessImpactBar, ImpactTag, StateBadge, StateTypePill } from '../components/StateBadge';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { PaginationBar } from '../components/PaginationBar';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useVirtualList } from '../hooks/useVirtualList';

const DEFAULT_PAGE_SIZE = 100;

export const HostsPage: React.FC = () => {
  const [q, setQ] = useState('');
  const [state, setState] = useState('');
  const [unhandled, setUnhandled] = useState(false);
  const debouncedQ = useDebouncedValue(q, 250);

  const [cursorStack, setCursorStack] = useState<string[]>(['']);
  const [pageIndex, setPageIndex] = useState(0);
  const [appendedItems, setAppendedItems] = useState<HostStatus[]>([]);
  const [appendedNextCursor, setAppendedNextCursor] = useState<string | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [loadMoreError, setLoadMoreError] = useState('');

  const resetPaging = () => {
    setCursorStack((prev) => (prev.length === 1 && prev[0] === '' ? prev : ['']));
    setPageIndex((p) => (p === 0 ? p : 0));
    setAppendedItems((prev) => (prev.length === 0 ? prev : []));
    setAppendedNextCursor((prev) => (prev === null ? prev : null));
    setLoadMoreError('');
  };

  const handleQueryChange = (value: string) => {
    resetPaging();
    setQ(value);
  };

  const handleStateChange = (value: string) => {
    resetPaging();
    setState(value);
  };

  const handleUnhandledChange = (checked: boolean) => {
    resetPaging();
    setUnhandled(checked);
  };

  const currentCursor = cursorStack[pageIndex] ?? '';
  const refetchInterval = useFallbackRefetchInterval(15_000);

  const { data, isLoading, isError, error, isFetching, refetch } = useQuery({
    queryKey: ['hosts', { q: debouncedQ, state, unhandled, sort: 'impact', limit: DEFAULT_PAGE_SIZE, cursor: currentCursor }],
    queryFn: () =>
      api.hostsPage({
        q: debouncedQ || undefined,
        state: state || undefined,
        unhandled: unhandled || undefined,
        sort: 'impact',
        limit: DEFAULT_PAGE_SIZE,
        cursor: currentCursor || undefined,
      }),
    refetchInterval,
  });

  const hosts = useMemo(() => {
    const base = data?.items ?? [];
    if (pageIndex !== 0 || appendedItems.length === 0) return base;
    const seen = new Set(base.map((h) => h.name));
    return [...base, ...appendedItems.filter((h) => !seen.has(h.name))];
  }, [data?.items, pageIndex, appendedItems]);
  const total = data?.total ?? 0;
  const effectiveNextCursor =
    pageIndex === 0 && appendedNextCursor !== null
      ? appendedNextCursor
      : (data?.next_cursor ?? '');

  const { scrollRef, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: hosts.length,
    estimateSize: 56,
    overscan: 8,
  });

  const handleNext = () => {
    if (!effectiveNextCursor) return;
    setAppendedItems([]);
    setAppendedNextCursor(null);
    setCursorStack((prev) => {
      const copy = prev.slice(0, pageIndex + 1);
      copy.push(effectiveNextCursor);
      return copy;
    });
    setPageIndex((i) => i + 1);
  };

  const handlePrev = () => {
    if (pageIndex <= 0) return;
    setAppendedItems([]);
    setAppendedNextCursor(null);
    setPageIndex((i) => i - 1);
  };

  const handleLoadMore = async () => {
    if (!effectiveNextCursor || loadingMore) return;
    setLoadingMore(true);
    setLoadMoreError('');
    try {
      const nextPage = await api.hostsPage({
        q: debouncedQ || undefined,
        state: state || undefined,
        unhandled: unhandled || undefined,
        sort: 'impact',
        limit: DEFAULT_PAGE_SIZE,
        cursor: effectiveNextCursor,
      });
      setAppendedItems((prev) => [...prev, ...(nextPage.items ?? [])]);
      setAppendedNextCursor(nextPage.next_cursor ?? '');
    } catch (err) {
      setLoadMoreError(err instanceof Error ? err.message : 'Failed to load more hosts');
    } finally {
      setLoadingMore(false);
    }
  };

  return (
    <div className="space-y-5">
      <div>
        <h1 className="text-2xl font-bold tracking-tight">Hosts</h1>
        <p className="text-sm text-slate-500 dark:text-slate-400">
          Live inventory with parent reachability, realms, and business impact.
        </p>
      </div>

      <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3">
        <div className="relative flex-1 min-w-[220px]">
          <Search className="absolute left-3 top-2.5 h-4 w-4 text-slate-400" aria-hidden="true" />
          <input
            aria-label="Filter hosts"
            value={q}
            onChange={(e) => handleQueryChange(e.target.value)}
            placeholder="Filter by host, alias, IP, output…"
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent pl-9 pr-3 py-1.5 text-sm focus:border-sky-500 focus:outline-none"
          />
        </div>
        <select
          aria-label="Filter hosts by state"
          value={state}
          onChange={(e) => handleStateChange(e.target.value)}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 text-sm"
        >
          <option value="">All states</option>
          <option value="UP">UP</option>
          <option value="DOWN">DOWN</option>
          <option value="UNREACHABLE">UNREACHABLE</option>
          <option value="PENDING">PENDING</option>
        </select>
        <label className="flex items-center gap-1.5 text-xs font-medium text-slate-600 dark:text-slate-400">
          <input
            type="checkbox"
            checked={unhandled}
            onChange={(e) => handleUnhandledChange(e.target.checked)}
          />{' '}
          Unhandled only
        </label>
      </div>

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError}
        error={error}
        hasData={data !== undefined}
        loadingLabel="Loading hosts…"
        title="Unable to load hosts inventory"
        onRetry={() => void refetch()}
      >
        {data && (
          <>
            <PaginationBar
              loadedCount={hosts.length}
              total={total}
              pageIndex={pageIndex}
              hasPrev={pageIndex > 0}
              hasNext={Boolean(effectiveNextCursor)}
              canLoadMore={Boolean(effectiveNextCursor) && pageIndex === 0}
              isFetching={isFetching || loadingMore}
              onPrev={handlePrev}
              onNext={handleNext}
              onLoadMore={() => void handleLoadMore()}
              label="hosts"
            />
            {loadMoreError && (
              <div role="alert" className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-600 dark:text-rose-300">
                {loadMoreError}
              </div>
            )}

            <div
              ref={scrollRef}
              data-testid="hosts-virtual-scroll"
              className="max-h-[640px] overflow-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70"
            >
              <table className="w-full table-fixed text-left text-sm">
                <colgroup>
                  <col className="w-[18%]" />
                  <col className="w-[14%]" />
                  <col className="w-[9%]" />
                  <col className="w-[9%]" />
                  <col className="w-[12%]" />
                  <col className="w-[27%]" />
                  <col className="w-[11%]" />
                </colgroup>
                <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wider text-slate-500">
                  <tr>
                    <th className="px-4 py-3">Host</th>
                    <th className="px-4 py-3">State</th>
                    <th className="px-4 py-3">Realm</th>
                    <th className="px-4 py-3">BI</th>
                    <th className="px-4 py-3">Flags</th>
                    <th className="px-4 py-3">Output</th>
                    <th className="px-4 py-3">Last Check</th>
                  </tr>
                </thead>
                <tbody>
                  {hosts.length === 0 ? (
                    <tr>
                      <td colSpan={7} className="px-4 py-8 text-center text-slate-400">
                        No hosts match current filters.
                      </td>
                    </tr>
                  ) : (
                    <>
                      {paddingTop > 0 && (
                        <tr aria-hidden="true">
                          <td colSpan={7} style={{ height: `${paddingTop}px`, padding: 0 }} />
                        </tr>
                      )}
                      {virtualItems.map((vItem) => {
                        const h = hosts[vItem.index];
                        if (!h) return null;
                        return (
                          <tr
                            key={h.name}
                            data-index={vItem.index}
                            className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
                          >
                            <td className="px-4 py-3">
                              <Link
                                to={`/hosts/${encodeURIComponent(h.name)}`}
                                className="font-mono text-xs font-bold text-sky-600 dark:text-sky-400 hover:underline"
                              >
                                {h.name}
                              </Link>
                              <div className="text-[11px] text-slate-500 font-mono">{h.address}</div>
                            </td>
                            <td className="px-4 py-3">
                              <div className="flex items-center gap-1.5">
                                <StateBadge state={hostStateName(h.state)} />
                                <StateTypePill stateType={h.state_type} />
                              </div>
                            </td>
                            <td className="px-4 py-3 font-mono text-xs text-slate-500 dark:text-slate-400">
                              {h.realm}
                            </td>
                            <td className="px-4 py-3">
                              <BusinessImpactBar
                                value={h.effective_business_impact}
                                base={h.business_impact}
                              />
                            </td>
                            <td className="px-4 py-3">
                              <div className="flex flex-wrap gap-1">
                                <ImpactTag isProblem={h.is_problem} isImpact={h.is_impact} />
                                {h.acknowledged && (
                                  <span className="rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] text-sky-600 dark:text-sky-300">
                                    ACK
                                  </span>
                                )}
                                {h.in_downtime && (
                                  <span className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] text-amber-600 dark:text-amber-300">
                                    DT
                                  </span>
                                )}
                                {h.flapping && (
                                  <span className="rounded bg-orange-500/20 px-1.5 py-0.5 text-[10px] text-orange-600 dark:text-orange-300">
                                    FLAP
                                  </span>
                                )}
                              </div>
                            </td>
                            <td className="px-4 py-3 max-w-[300px] truncate font-mono text-xs text-slate-600 dark:text-slate-400">
                              {h.output}
                            </td>
                            <td className="px-4 py-3 font-mono text-xs tabular-nums text-slate-500">
                              {h.last_check ? new Date(h.last_check).toLocaleTimeString() : '—'}
                            </td>
                          </tr>
                        );
                      })}
                      {paddingBottom > 0 && (
                        <tr aria-hidden="true">
                          <td colSpan={7} style={{ height: `${paddingBottom}px`, padding: 0 }} />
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
