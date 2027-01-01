// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useState } from 'react';
import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useSearchParams } from 'react-router-dom';
import { Check, Clock, Download, RefreshCw, Search } from 'lucide-react';
import { api } from '../api/client';
import { invalidateAfterCommand } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import { hostStateName, type AuthUser, type HostStatus } from '../api/types';
import {
  BulkActionModal,
  type BulkAckParams,
  type BulkDowntimeParams,
  type BulkModalKind,
} from '../components/BulkActionModal';
import { BusinessImpactBar, ImpactTag, StateBadge, StateTypePill } from '../components/StateBadge';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { PaginationBar } from '../components/PaginationBar';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { useCursorPaginatedList } from '../hooks/useCursorPaginatedList';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useVirtualList } from '../hooks/useVirtualList';
import { buildHostsCsv, downloadCsvFile, runBounded, type BulkResult } from '../utils/bulkActions';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';

const DEFAULT_PAGE_SIZE = 100;
const getHostKey = (h: HostStatus) => h.name;

function formatBulkNotice(action: string, res: BulkResult): ToastNotice {
  if (res.failed === 0) {
    return { kind: 'success', message: `${action}: ${res.succeeded} host(s) updated.` };
  }
  const sample = res.errors[0] ? ` (${res.errors[0]})` : '';
  return {
    kind: 'error',
    message: `${action}: ${res.succeeded} succeeded, ${res.failed} failed${sample}`,
  };
}

export const HostsPage: React.FC<{ user?: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [searchParams, setSearchParams] = useSearchParams();
  const [dateFormat] = useDateFormat();
  const canOperate = Boolean(user && (user.role === 'admin' || user.role === 'operator'));

  const [q, setQ] = useState(() => searchParams.get('q') ?? '');
  const [state, setState] = useState(() => searchParams.get('state') ?? '');
  const [realm, setRealm] = useState(() => searchParams.get('realm') ?? '');
  const [hostgroup, setHostgroup] = useState(() => searchParams.get('hostgroup') ?? '');
  const [unhandled, setUnhandled] = useState(() => searchParams.get('unhandled') === 'true');
  const debouncedQ = useDebouncedValue(q, 250);
  const debouncedRealm = useDebouncedValue(realm.trim(), 250);
  const debouncedHostgroup = useDebouncedValue(hostgroup.trim(), 250);

  useEffect(() => {
    const next = new URLSearchParams();
    if (debouncedQ.trim()) next.set('q', debouncedQ.trim());
    if (state) next.set('state', state);
    if (debouncedRealm) next.set('realm', debouncedRealm);
    if (debouncedHostgroup) next.set('hostgroup', debouncedHostgroup);
    if (unhandled) next.set('unhandled', 'true');
    if (next.toString() !== searchParams.toString()) {
      setSearchParams(next, { replace: true });
    }
  }, [debouncedQ, state, debouncedRealm, debouncedHostgroup, unhandled, searchParams, setSearchParams]);

  const [selected, setSelected] = useState<Set<string>>(() => new Set());
  const [bulkModal, setBulkModal] = useState<BulkModalKind>(null);
  const [bulkBusy, setBulkBusy] = useState(false);
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const filterResetKey = JSON.stringify([
    debouncedQ,
    state,
    debouncedRealm,
    debouncedHostgroup,
    unhandled,
  ]);

  useEffect(() => {
    setSelected(new Set());
  }, [filterResetKey]);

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
      'hosts',
      {
        q: debouncedQ,
        state,
        realm: debouncedRealm,
        hostgroup: debouncedHostgroup,
        unhandled,
        sort: 'impact',
        limit: DEFAULT_PAGE_SIZE,
      },
    ],
    initialPageParam: '',
    queryFn: ({ pageParam }) =>
      api.hostsPage({
        q: debouncedQ || undefined,
        state: state || undefined,
        realm: debouncedRealm || undefined,
        hostgroup: debouncedHostgroup || undefined,
        unhandled: unhandled || undefined,
        sort: 'impact',
        limit: DEFAULT_PAGE_SIZE,
        cursor: pageParam || undefined,
      }),
    getNextPageParam: (lastPage) => lastPage.next_cursor || undefined,
    refetchInterval,
  });

  const pages = useMemo(() => data?.pages ?? [], [data?.pages]);
  const {
    items: hosts,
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
    getKey: getHostKey,
    resetKey: filterResetKey,
    hasNextPage,
    isFetchingNextPage,
    isFetchNextPageError,
    error,
    fallbackErrorMessage: 'Failed to load more hosts',
    fetchNextPage,
  });

  const { scrollRef, virtualizer, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: hosts.length,
    estimateSize: 56,
    overscan: 8,
  });

  const allVisibleSelected =
    hosts.length > 0 && hosts.every((h) => selected.has(h.name));

  const toggleSelectAll = () => {
    if (allVisibleSelected) {
      setSelected(new Set());
    } else {
      setSelected(new Set(hosts.map((h) => h.name)));
    }
  };

  const toggleSelectOne = (name: string) => {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(name)) next.delete(name);
      else next.add(name);
      return next;
    });
  };

  const selectedList = useMemo(() => Array.from(selected), [selected]);

  const handleBulkRecheck = async () => {
    if (selectedList.length === 0) return;
    setBulkBusy(true);
    try {
      const res = await runBounded(
        selectedList,
        5,
        (name) => api.forceCheck('host', name),
        (name) => name,
      );
      setNotice(formatBulkNotice('Bulk recheck', res));
      setSelected(new Set());
      void invalidateAfterCommand(qc);
    } finally {
      setBulkBusy(false);
    }
  };

  const handleBulkAck = async (params: BulkAckParams) => {
    if (selectedList.length === 0) return;
    setBulkBusy(true);
    try {
      const res = await runBounded(
        selectedList,
        5,
        (name) =>
          api.acknowledge({
            object_type: 'host',
            host_name: name,
            comment: params.comment,
            sticky: params.sticky,
            persistent: params.persistent,
            notify: params.notify,
          }),
        (name) => name,
      );
      setNotice(formatBulkNotice('Bulk acknowledge', res));
      setBulkModal(null);
      setSelected(new Set());
      void invalidateAfterCommand(qc);
    } finally {
      setBulkBusy(false);
    }
  };

  const handleBulkDowntime = async (params: BulkDowntimeParams) => {
    if (selectedList.length === 0) return;
    setBulkBusy(true);
    try {
      const res = await runBounded(
        selectedList,
        5,
        (name) =>
          api.scheduleDowntime({
            object_type: 'host',
            host_name: name,
            comment: params.comment,
            start_time: params.startTime,
            end_time: params.endTime,
          }),
        (name) => name,
      );
      setNotice(formatBulkNotice('Bulk downtime', res));
      setBulkModal(null);
      setSelected(new Set());
      void invalidateAfterCommand(qc);
    } finally {
      setBulkBusy(false);
    }
  };

  const colCount = canOperate ? 8 : 7;

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">Hosts</h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">
            Live inventory with parent reachability, realms, and business impact.
          </p>
        </div>
        <button
          type="button"
          disabled={hosts.length === 0}
          onClick={() => downloadCsvFile('fushinban-hosts.csv', buildHostsCsv(hosts))}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
        >
          <Download className="h-3.5 w-3.5" aria-hidden="true" /> Export CSV
        </button>
      </div>

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3">
        <div className="relative flex-1 min-w-[200px]">
          <Search className="absolute left-3 top-2.5 h-4 w-4 text-slate-400" aria-hidden="true" />
          <input
            aria-label="Filter hosts"
            value={q}
            onChange={(e) => setQ(e.target.value)}
            placeholder="Filter by host, alias, IP, output…"
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent pl-9 pr-3 py-1.5 text-sm focus:border-sky-500 focus:outline-none"
          />
        </div>
        <select
          aria-label="Filter hosts by state"
          value={state}
          onChange={(e) => setState(e.target.value)}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 text-sm"
        >
          <option value="">All states</option>
          <option value="UP">UP</option>
          <option value="DOWN">DOWN</option>
          <option value="UNREACHABLE">UNREACHABLE</option>
          <option value="PENDING">PENDING</option>
        </select>
        <input
          aria-label="Filter hosts by realm"
          value={realm}
          onChange={(e) => setRealm(e.target.value)}
          placeholder="Realm…"
          className="w-32 rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 font-mono text-xs focus:border-sky-500 focus:outline-none"
        />
        <input
          aria-label="Filter hosts by hostgroup"
          value={hostgroup}
          onChange={(e) => setHostgroup(e.target.value)}
          placeholder="Hostgroup…"
          className="w-36 rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 font-mono text-xs focus:border-sky-500 focus:outline-none"
        />
        <label className="flex items-center gap-1.5 text-xs font-medium text-slate-600 dark:text-slate-400">
          <input
            type="checkbox"
            checked={unhandled}
            onChange={(e) => setUnhandled(e.target.checked)}
          />{' '}
          Unhandled only
        </label>
      </div>

      {canOperate && selected.size > 0 && (
        <div
          role="region"
          aria-label="Bulk host actions"
          className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-sky-500/40 bg-sky-500/10 px-4 py-2.5 text-xs"
        >
          <span className="font-mono font-semibold text-sky-700 dark:text-sky-300">
            {selected.size} host(s) selected
          </span>
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              disabled={bulkBusy}
              onClick={() => void handleBulkRecheck()}
              className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-1 font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
            >
              <RefreshCw className="h-3 w-3" aria-hidden="true" /> Bulk Recheck
            </button>
            <button
              type="button"
              disabled={bulkBusy}
              onClick={() => setBulkModal('ack')}
              className="inline-flex items-center gap-1 rounded-lg border border-sky-500/40 bg-sky-600 px-3 py-1 font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
            >
              <Check className="h-3 w-3" aria-hidden="true" /> Bulk Ack
            </button>
            <button
              type="button"
              disabled={bulkBusy}
              onClick={() => setBulkModal('downtime')}
              className="inline-flex items-center gap-1 rounded-lg border border-amber-500/40 bg-amber-600 px-3 py-1 font-semibold text-white hover:bg-amber-500 disabled:opacity-50"
            >
              <Clock className="h-3 w-3" aria-hidden="true" /> Bulk Downtime
            </button>
            <button
              type="button"
              disabled={bulkBusy}
              onClick={() => setSelected(new Set())}
              className="rounded-lg px-2 py-1 text-slate-500 hover:text-slate-800 dark:hover:text-slate-200"
            >
              Clear
            </button>
          </div>
        </div>
      )}

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError && !data}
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
              hasPrev={hasPrev}
              hasNext={hasNext}
              canLoadMore={canLoadMore}
              isFetching={isFetching || isFetchingNextPage}
              onPrev={handlePrev}
              onNext={() => void handleNext()}
              onLoadMore={handleLoadMore}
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
                  {canOperate && <col className="w-[44px]" />}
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
                    {canOperate && (
                      <th className="px-3 py-3">
                        <input
                          type="checkbox"
                          aria-label="Select all visible hosts"
                          checked={allVisibleSelected}
                          onChange={toggleSelectAll}
                        />
                      </th>
                    )}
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
                      <td colSpan={colCount} className="px-4 py-8 text-center text-slate-400">
                        No hosts match current filters.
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
                        const h = hosts[vItem.index];
                        if (!h) return null;
                        return (
                          <tr
                            key={h.name}
                            ref={virtualizer.measureElement}
                            data-index={vItem.index}
                            className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
                          >
                            {canOperate && (
                              <td className="px-3 py-3">
                                <input
                                  type="checkbox"
                                  aria-label={`Select host ${h.name}`}
                                  checked={selected.has(h.name)}
                                  onChange={() => toggleSelectOne(h.name)}
                                />
                              </td>
                            )}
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
                              {h.last_check ? formatNagiosDate(h.last_check, dateFormat) : '—'}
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
        count={selected.size}
        objectLabel="host(s)"
        busy={bulkBusy}
        onClose={() => setBulkModal(null)}
        onSubmitAck={(params) => void handleBulkAck(params)}
        onSubmitDowntime={(params) => void handleBulkDowntime(params)}
      />
    </div>
  );
};
