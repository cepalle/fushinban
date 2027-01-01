// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useState } from 'react';
import { useInfiniteQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { Check, Inbox, Pin, RefreshCw, Search } from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import { enterpriseApi, type ConsoleEvent } from '../api/enterprise';
import { invalidateAfterCommand, queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import type { AuthUser } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { SavedFiltersMenu } from '../components/SavedFiltersMenu';
import { ObjectFlagPills, StateBadge } from '../components/StateBadge';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { Timestamp } from '../components/Timestamp';
import { useCursorPaginatedList } from '../hooks/useCursorPaginatedList';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { useVirtualList } from '../hooks/useVirtualList';
import { formatBulkNotice, runBounded } from '../utils/bulkActions';
import { phrase, t } from '../i18n/i18n';

const getEventKey = (ev: ConsoleEvent) => ev.id;

const EVENT_CONSOLE_FILTER_SCHEMA = {
  kind: { kind: 'string' },
  state: { kind: 'string' },
  q: { kind: 'string', aliases: ['realm'] },
  unhandled: { kind: 'boolean' },
} as const satisfies UrlFilterSchema;

export const EventConsolePage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const { filters, setFilter } = useUrlSyncedFilters(EVENT_CONSOLE_FILTER_SCHEMA);
  const debouncedQ = useDebouncedValue(filters.q, 250);
  const [selected, setSelected] = useState<Record<string, boolean>>({});
  const [ackComment, setAckComment] = useState('Acknowledged from Event Console');
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const filterResetKey = JSON.stringify([
    filters.kind,
    filters.state,
    debouncedQ,
    filters.unhandled,
  ]);
  useEffect(() => {
    setSelected({});
  }, [filterResetKey]);

  const refetchInterval = useFallbackRefetchInterval(10_000);
  const query = useInfiniteQuery({
    queryKey: [
      ...queryKeys.eventConsole,
      filters.kind,
      filters.state,
      debouncedQ,
      filters.unhandled,
    ],
    initialPageParam: '',
    queryFn: ({ pageParam }) =>
      enterpriseApi.events({
        kind: filters.kind || undefined,
        state: filters.state || undefined,
        q: debouncedQ.trim() || undefined,
        unhandled: filters.unhandled || undefined,
        limit: 100,
        cursor: pageParam || undefined,
      }),
    getNextPageParam: (lastPage) => lastPage.next_cursor || undefined,
    refetchInterval,
  });

  const rawPages = useMemo(() => query.data?.pages ?? [], [query.data?.pages]);
  const cursorPages = useMemo(
    () =>
      rawPages.map((p) => ({
        items: p.events,
        total: p.total,
        next_cursor: p.next_cursor,
      })),
    [rawPages],
  );

  const {
    items: events,
    canLoadMore,
    loadMoreError,
    handleLoadMore,
  } = useCursorPaginatedList({
    pages: cursorPages,
    getKey: getEventKey,
    resetKey: filterResetKey,
    defaultExpanded: true,
    hasNextPage: query.hasNextPage,
    isFetchingNextPage: query.isFetchingNextPage,
    isFetchNextPageError: query.isFetchNextPageError,
    error: query.error,
    fallbackErrorMessage: t('Failed to load older events'),
    fetchNextPage: query.fetchNextPage,
  });

  const pinnedProblems = rawPages[0]?.open_problems_count ?? 0;
  const selectedProblems = events.filter((ev) => ev.kind === 'problem' && selected[ev.id]);

  const { scrollRef, virtualizer, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: events.length,
    estimateSize: 44,
    overscan: 8,
  });

  const bulkAckMutation = useMutation({
    mutationFn: async (items: ConsoleEvent[]) => {
      const comment = ackComment.trim() || 'Acknowledged from Event Console';
      return runBounded(
        items,
        5,
        (ev) =>
          api.acknowledge({
            object_type: ev.object_type,
            host_name: ev.host_name,
            service_desc: ev.service_desc || '',
            comment,
            sticky: true,
            notify: true,
            persistent: false,
          }),
        (ev) => (ev.service_desc ? `${ev.host_name} / ${ev.service_desc}` : ev.host_name),
      );
    },
    onSuccess: (res) => {
      setSelected({});
      setNotice(formatBulkNotice(phrase('Bulk acknowledge'), phrase('event(s)'), res));
      void invalidateAfterCommand(qc);
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: getErrorMessage(err, t('Bulk ack failed')) });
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
            {t('Event Console')}
          </h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Unified event tray pinning open root problems above paginated state transitions and notifications.')}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <SavedFiltersMenu page="events" user={user} />
          <button
            type="button"
            onClick={() => void query.refetch()}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />
            {t('Refresh')}
          </button>
        </div>
      </div>

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <div className="flex flex-wrap items-center gap-2 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3">
        <div className="relative flex-1 min-w-[200px]">
          <Search
            className="pointer-events-none absolute left-2.5 top-2 h-4 w-4 text-slate-400"
            aria-hidden="true"
          />
          <input
            type="search"
            value={filters.q}
            onChange={(e) => setFilter('q', e.target.value)}
            placeholder={t('Filter host, service, message…')}
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent py-1.5 pl-8 pr-3 text-xs"
          />
        </div>
        <select
          aria-label={t('Event kind')}
          value={filters.kind}
          onChange={(e) => setFilter('kind', e.target.value)}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 text-xs"
        >
          <option value="">{t('All kinds')}</option>
          <option value="problem">{t('Root problems')}</option>
          <option value="state_change">{t('State changes')}</option>
          <option value="notification">{t('Notifications')}</option>
        </select>
        <select
          aria-label={t('Event state')}
          value={filters.state}
          onChange={(e) => setFilter('state', e.target.value)}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 text-xs"
        >
          <option value="">{t('All states')}</option>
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
            checked={filters.unhandled}
            onChange={(e) => setFilter('unhandled', e.target.checked)}
          />
          {t('Unhandled only')}
        </label>
      </div>

      {pinnedProblems > 0 && (
        <div className="inline-flex items-center gap-2 rounded-lg border border-rose-500/30 bg-rose-500/10 px-3 py-1.5 text-xs font-medium text-rose-800 dark:text-rose-400">
          <Pin className="h-3.5 w-3.5" aria-hidden="true" />
          {t('{count} open root problem(s) pinned at top — never hidden behind recent log noise', { count: pinnedProblems })}
        </div>
      )}

      {canOperate && selectedProblems.length > 0 && (
        <div className="flex flex-wrap items-center gap-2 rounded-xl border border-sky-500/40 bg-sky-500/10 p-3 text-xs">
          <span className="font-semibold">{t('{count} selected problem(s)', { count: selectedProblems.length })}</span>
          <input
            type="text"
            value={ackComment}
            onChange={(e) => setAckComment(e.target.value)}
            aria-label={t('Acknowledgement comment')}
            className="flex-1 min-w-[220px] rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1"
          />
          <button
            type="button"
            disabled={bulkAckMutation.isPending}
            onClick={() => bulkAckMutation.mutate(selectedProblems)}
            className="inline-flex items-center gap-1 rounded-lg bg-sky-700 px-3 py-1.5 font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
          >
            <Check className="h-3.5 w-3.5" aria-hidden="true" />
            {t('Acknowledge Selected')}
          </button>
        </div>
      )}

      <QueryStateGuard
        isLoading={query.isLoading}
        isError={query.isError && !query.isFetchNextPageError}
        error={query.error}
        hasData={Boolean(query.data)}
        loadingLabel={t('Loading event console…')}
        title={t('Unable to load event console')}
        onRetry={() => void query.refetch()}
      >
        <div
          ref={scrollRef}
          data-testid="event-console-virtual-scroll"
          tabIndex={0}
          className="max-h-[640px] overflow-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70"
        >
          <table className="card-table w-full min-w-[760px] text-left text-xs">
            <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wide text-slate-600 dark:text-slate-400">
              <tr>
                <th className="px-3 py-2.5 w-8">
                  <span className="sr-only">{t('Select')}</span>
                </th>
                <th className="px-3 py-2.5">{t('Time')}</th>
                <th className="px-3 py-2.5">{t('Kind')}</th>
                <th className="px-3 py-2.5">{t('State')}</th>
                <th className="px-3 py-2.5">{t('Target')}</th>
                <th className="px-3 py-2.5">{t('Message')}</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-100 dark:divide-slate-800/70">
              {events.length === 0 ? (
                <tr>
                  <td colSpan={6} className="px-4 py-10 text-center text-slate-600 dark:text-slate-400">
                    {t('No matching events.')}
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
                        <td data-card="select" className="px-3 py-2.5">
                          {canOperate && ev.kind === 'problem' && !ev.acknowledged && (
                            <input
                              type="checkbox"
                              checked={Boolean(selected[ev.id])}
                              onChange={() => toggle(ev.id)}
                              aria-label={t('Select {name}', { name: ev.host_name })}
                            />
                          )}
                        </td>
                        <td data-label={t('Time')} className="whitespace-nowrap px-3 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-400 tabular-nums">
                          <Timestamp value={ev.occurred_at} stacked />
                        </td>
                        <td data-label={t('Kind')} className="whitespace-nowrap px-3 py-2.5 font-mono uppercase text-[10px]">
                          <span className="inline-flex items-center gap-1 rounded border border-slate-300 dark:border-slate-700 px-1.5 py-0.5">
                            {ev.kind === 'problem' && (
                              <Pin className="h-2.5 w-2.5 text-rose-500" aria-hidden="true" />
                            )}
                            {ev.kind.replace('_', ' ')}
                          </span>
                        </td>
                        <td data-label={t('State')} className="whitespace-nowrap px-3 py-2.5">
                          <StateBadge state={ev.state} />
                        </td>
                        <td data-card="title" className="px-3 py-2.5 font-mono">
                          <div className="inline-flex flex-wrap items-center gap-1.5">
                            <span className="font-semibold">{ev.host_name}</span>
                            {ev.service_desc ? (
                              <span className="text-slate-600 dark:text-slate-400">/ {ev.service_desc}</span>
                            ) : null}
                            <ObjectFlagPills
                              acknowledged={ev.acknowledged}
                              inDowntime={ev.in_downtime}
                            />
                          </div>
                        </td>
                        <td data-label={t('Message')} className="max-w-md truncate px-3 py-2.5 text-slate-600 dark:text-slate-300">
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

        {loadMoreError && (
          <div
            role="alert"
            className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-800 dark:text-rose-300"
          >
            <span>{loadMoreError}</span>
            <button
              type="button"
              onClick={handleLoadMore}
              className="inline-flex items-center gap-1 rounded-md border border-rose-500/40 bg-rose-600 px-2.5 py-1 text-[11px] font-semibold text-white hover:bg-rose-500"
            >
              <RefreshCw className="h-3 w-3" aria-hidden="true" />{' '}{t('Retry')}
            </button>
          </div>
        )}

        {canLoadMore && (
          <div className="flex justify-center">
            <button
              type="button"
              disabled={query.isFetchingNextPage}
              onClick={handleLoadMore}
              className="rounded-lg border border-slate-300 dark:border-slate-700 px-4 py-2 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
            >
              {query.isFetchingNextPage ? t('Loading older events…') : t('Load older events')}
            </button>
          </div>
        )}
      </QueryStateGuard>
    </div>
  );
};
