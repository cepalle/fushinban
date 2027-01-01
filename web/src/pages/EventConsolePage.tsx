// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useState } from 'react';
import { useInfiniteQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { useSearchParams } from 'react-router-dom';
import { Check, Inbox, Pin, RefreshCw, Search } from 'lucide-react';
import { api } from '../api/client';
import { enterpriseApi, type ConsoleEvent } from '../api/enterprise';
import { useFallbackRefetchInterval } from '../api/sse';
import type { AuthUser } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { StateBadge } from '../components/StateBadge';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useVirtualList } from '../hooks/useVirtualList';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';

export const EventConsolePage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [searchParams, setSearchParams] = useSearchParams();
  const [dateFormat] = useDateFormat();
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const [kind, setKind] = useState(() => searchParams.get('kind') ?? '');
  const [stateFilter, setStateFilter] = useState(() => searchParams.get('state') ?? '');
  const [q, setQ] = useState(() => searchParams.get('q') ?? searchParams.get('realm') ?? '');
  const debouncedQ = useDebouncedValue(q, 250);
  const [unhandledOnly, setUnhandledOnly] = useState(() => searchParams.get('unhandled') === 'true');
  const [selected, setSelected] = useState<Record<string, boolean>>({});
  const [ackComment, setAckComment] = useState('Acknowledged from Event Console');
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  useEffect(() => {
    const next = new URLSearchParams();
    if (kind) next.set('kind', kind);
    if (stateFilter) next.set('state', stateFilter);
    if (debouncedQ.trim()) next.set('q', debouncedQ.trim());
    if (unhandledOnly) next.set('unhandled', 'true');
    if (next.toString() !== searchParams.toString()) {
      setSearchParams(next, { replace: true });
    }
  }, [kind, stateFilter, debouncedQ, unhandledOnly, searchParams, setSearchParams]);

  const refetchInterval = useFallbackRefetchInterval(10_000);
  const query = useInfiniteQuery({
    queryKey: ['event-console', kind, stateFilter, debouncedQ, unhandledOnly],
    initialPageParam: '',
    queryFn: ({ pageParam }) =>
      enterpriseApi.events({
        kind: kind || undefined,
        state: stateFilter || undefined,
        q: debouncedQ.trim() || undefined,
        unhandled: unhandledOnly || undefined,
        limit: 100,
        cursor: pageParam || undefined,
      }),
    getNextPageParam: (lastPage) => lastPage.next_cursor || undefined,
    refetchInterval,
  });

  const pages = query.data?.pages ?? [];
  const seen = new Set<string>();
  const events: ConsoleEvent[] = [];
  for (const page of pages) {
    for (const ev of page.events) {
      if (seen.has(ev.id)) continue;
      seen.add(ev.id);
      events.push(ev);
    }
  }
  const pinnedProblems = pages[0]?.open_problems_count ?? 0;
  const selectedProblems = events.filter((ev) => ev.kind === 'problem' && selected[ev.id]);

  const { scrollRef, virtualizer, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: events.length,
    estimateSize: 44,
    overscan: 8,
  });

  const bulkAckMutation = useMutation({
    mutationFn: async (items: ConsoleEvent[]) => {
      for (const ev of items) {
        await api.acknowledge({
          object_type: ev.object_type,
          host_name: ev.host_name,
          service_desc: ev.service_desc || '',
          comment: ackComment.trim() || 'Acknowledged from Event Console',
          sticky: true,
          notify: true,
          persistent: false,
        });
      }
    },
    onSuccess: (_res, items) => {
      setSelected({});
      setNotice({ kind: 'success', message: `Acknowledged ${items.length} event(s).` });
      void qc.invalidateQueries({ queryKey: ['event-console'] });
      void qc.invalidateQueries({ queryKey: ['problems'] });
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Bulk ack failed' });
    },
  });

  const toggle = (id: string) =>
    setSelected((prev) => ({ ...prev, [id]: !prev[id] }));

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="inline-flex items-center gap-2 text-2xl font-bold tracking-tight">
            <Inbox className="h-6 w-6 text-sky-500" aria-hidden="true" />
            Event Console
          </h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">
            Unified event tray pinning open root problems above paginated state transitions and notifications.
          </p>
        </div>
        <button
          type="button"
          onClick={() => void query.refetch()}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
        >
          <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />
          Refresh
        </button>
      </div>

      {notice && <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />}

      <div className="flex flex-wrap items-center gap-2 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3">
        <div className="relative flex-1 min-w-[200px]">
          <Search className="pointer-events-none absolute left-2.5 top-2 h-4 w-4 text-slate-400" aria-hidden="true" />
          <input
            type="search"
            value={q}
            onChange={(e) => setQ(e.target.value)}
            placeholder="Filter host, service, message…"
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent py-1.5 pl-8 pr-3 text-xs"
          />
        </div>
        <select
          aria-label="Event kind"
          value={kind}
          onChange={(e) => setKind(e.target.value)}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 text-xs"
        >
          <option value="">All kinds</option>
          <option value="problem">Root problems</option>
          <option value="state_change">State changes</option>
          <option value="notification">Notifications</option>
        </select>
        <select
          aria-label="Event state"
          value={stateFilter}
          onChange={(e) => setStateFilter(e.target.value)}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 text-xs"
        >
          <option value="">All states</option>
          <option value="CRITICAL">CRITICAL</option>
          <option value="DOWN">DOWN</option>
          <option value="WARNING">WARNING</option>
          <option value="UNKNOWN">UNKNOWN</option>
          <option value="OK">OK</option>
          <option value="UP">UP</option>
        </select>
        <label className="inline-flex items-center gap-1.5 text-xs text-slate-600 dark:text-slate-300">
          <input
            type="checkbox"
            checked={unhandledOnly}
            onChange={(e) => setUnhandledOnly(e.target.checked)}
          />
          Unhandled only
        </label>
      </div>

      {pinnedProblems > 0 && (
        <div className="inline-flex items-center gap-2 rounded-lg border border-rose-500/30 bg-rose-500/10 px-3 py-1.5 text-xs font-medium text-rose-600 dark:text-rose-400">
          <Pin className="h-3.5 w-3.5" aria-hidden="true" />
          {pinnedProblems} open root problem(s) pinned at top — never hidden behind recent log noise
        </div>
      )}

      {canOperate && selectedProblems.length > 0 && (
        <div className="flex flex-wrap items-center gap-2 rounded-xl border border-sky-500/40 bg-sky-500/10 p-3 text-xs">
          <span className="font-semibold">{selectedProblems.length} selected problem(s)</span>
          <input
            type="text"
            value={ackComment}
            onChange={(e) => setAckComment(e.target.value)}
            aria-label="Acknowledgement comment"
            className="flex-1 min-w-[220px] rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1"
          />
          <button
            type="button"
            disabled={bulkAckMutation.isPending}
            onClick={() => bulkAckMutation.mutate(selectedProblems)}
            className="inline-flex items-center gap-1 rounded-lg bg-sky-600 px-3 py-1.5 font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
          >
            <Check className="h-3.5 w-3.5" aria-hidden="true" />
            Acknowledge Selected
          </button>
        </div>
      )}

      <QueryStateGuard
        isLoading={query.isLoading}
        isError={query.isError}
        error={query.error}
        hasData={Boolean(query.data)}
        loadingLabel="Loading event console…"
        title="Unable to load event console"
        onRetry={() => void query.refetch()}
      >
        <div
          ref={scrollRef}
          data-testid="event-console-virtual-scroll"
          className="max-h-[640px] overflow-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70"
        >
          <table className="w-full text-left text-xs">
            <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wide text-slate-500">
              <tr>
                <th className="px-3 py-2.5 w-8" />
                <th className="px-3 py-2.5">Time</th>
                <th className="px-3 py-2.5">Kind</th>
                <th className="px-3 py-2.5">State</th>
                <th className="px-3 py-2.5">Target</th>
                <th className="px-3 py-2.5">Message</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-100 dark:divide-slate-800/70">
              {events.length === 0 ? (
                <tr>
                  <td colSpan={6} className="px-4 py-10 text-center text-slate-500">
                    No matching events.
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
                    const ev = events[vItem.index];
                    if (!ev) return null;
                    return (
                      <tr
                        key={ev.id}
                        ref={virtualizer.measureElement}
                        data-index={vItem.index}
                        className={`hover:bg-slate-50 dark:hover:bg-slate-800/40 ${
                          ev.kind === 'problem' ? 'bg-rose-500/[0.03]' : ''
                        }`}
                      >
                        <td className="px-3 py-2.5">
                          {canOperate && ev.kind === 'problem' && !ev.acknowledged && (
                            <input
                              type="checkbox"
                              checked={Boolean(selected[ev.id])}
                              onChange={() => toggle(ev.id)}
                              aria-label={`Select ${ev.host_name}`}
                            />
                          )}
                        </td>
                        <td className="whitespace-nowrap px-3 py-2.5 font-mono text-[11px] text-slate-500 tabular-nums">
                          {formatNagiosDate(ev.occurred_at, dateFormat)}
                        </td>
                        <td className="whitespace-nowrap px-3 py-2.5 font-mono uppercase text-[10px]">
                          <span className="inline-flex items-center gap-1 rounded border border-slate-300 dark:border-slate-700 px-1.5 py-0.5">
                            {ev.kind === 'problem' && <Pin className="h-2.5 w-2.5 text-rose-500" aria-hidden="true" />}
                            {ev.kind.replace('_', ' ')}
                          </span>
                        </td>
                        <td className="whitespace-nowrap px-3 py-2.5">
                          <StateBadge state={ev.state} />
                        </td>
                        <td className="px-3 py-2.5 font-mono">
                          <span className="font-semibold">{ev.host_name}</span>
                          {ev.service_desc ? <span className="text-slate-500"> / {ev.service_desc}</span> : null}
                          {ev.acknowledged ? (
                            <span className="ml-2 rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] text-emerald-600 dark:text-emerald-400">
                              ACK
                            </span>
                          ) : null}
                          {ev.in_downtime ? (
                            <span className="ml-2 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-600 dark:text-sky-400">
                              DT
                            </span>
                          ) : null}
                        </td>
                        <td className="max-w-md truncate px-3 py-2.5 text-slate-600 dark:text-slate-300">
                          {ev.message || '—'}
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

        {query.hasNextPage && (
          <div className="flex justify-center">
            <button
              type="button"
              disabled={query.isFetchingNextPage}
              onClick={() => void query.fetchNextPage()}
              className="rounded-lg border border-slate-300 dark:border-slate-700 px-4 py-2 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
            >
              {query.isFetchingNextPage ? 'Loading older events…' : 'Load older events'}
            </button>
          </div>
        )}
      </QueryStateGuard>
    </div>
  );
};
