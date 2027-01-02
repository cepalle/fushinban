// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useState } from 'react';
import { useInfiniteQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { Inbox, Pin, RefreshCw, Search } from 'lucide-react';
import { api, errorText } from '../api/client';
import { enterpriseApi, type ConsoleEvent } from '../api/enterprise';
import { invalidateAfterCommand, queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import type { AuthUser } from '../api/types';
import { BulkActionBar } from '../components/BulkActionBar';
import {
  BulkActionModal,
  type BulkAckParams,
  type BulkDowntimeParams,
  type BulkModalKind,
} from '../components/BulkActionModal';
import { CommandModal, type ModalKind } from '../components/CommandModals';
import { DataTable } from '../components/DataTable';
import { InspectLink } from '../components/inspector/InspectLink';
import { inspectObject } from '../components/inspector/inspectTarget';
import { useInspector } from '../components/inspector/useInspector';
import { ScopePicker } from '../components/portal/ScopePicker';
import { useTriageKeyboard } from '../components/problems/useTriageKeyboard';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { SavedFiltersMenu } from '../components/SavedFiltersMenu';
import { ObjectFlagPills, StateBadge } from '../components/StateBadge';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { Timestamp } from '../components/Timestamp';
import { WallModeButton } from '../components/WallModeButton';
import { cleanSelection, selectionParams } from '../explore/selection';
import { useBulkSelection } from '../hooks/useBulkSelection';
import { useCursorPaginatedList } from '../hooks/useCursorPaginatedList';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { useVirtualList } from '../hooks/useVirtualList';
import { msg, phrase, t, type Message } from '../i18n/i18n';
import { assertNever } from '../utils/assertNever';
import { formatBulkNotice, runBounded } from '../utils/bulkActions';
import { dedupeObjectTargets } from '../utils/triageShortcuts';

const CONCURRENT_COMMANDS = 5;

function eventKindLabel(kind: ConsoleEvent['kind']): string {
  switch (kind) {
    case 'problem':
      return t('Problem');
    case 'state_change':
      return t('State change');
    case 'notification':
      return t('Notification');
    default:
      return assertNever(kind, 'ConsoleEvent.kind');
  }
}

const getEventKey = (ev: ConsoleEvent) => ev.id;
const eventTargetLabel = (ev: ConsoleEvent) =>
  ev.service_desc ? `${ev.host_name} / ${ev.service_desc}` : ev.host_name;

const EVENT_CONSOLE_FILTER_SCHEMA = {
  kind: { kind: 'string' },
  state: { kind: 'string' },
  q: { kind: 'string' },
  realm: { kind: 'string' },
  hostgroup: { kind: 'string' },
  servicegroup: { kind: 'string' },
  business_impact: { kind: 'string' },
  check: { kind: 'string' },
  host: { kind: 'string' },
  unhandled: { kind: 'boolean' },
} as const satisfies UrlFilterSchema;

export const EventConsolePage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const { inspect } = useInspector();
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const { filters, setFilter, setFilters } = useUrlSyncedFilters(EVENT_CONSOLE_FILTER_SCHEMA);
  const { realm, hostgroup, servicegroup, business_impact, check, host } = filters;
  const selection = useMemo(
    () => cleanSelection({ realm, hostgroup, servicegroup, business_impact, check, host }),
    [realm, hostgroup, servicegroup, business_impact, check, host],
  );
  const debouncedQ = useDebouncedValue(filters.q, 250);
  const [bulkModal, setBulkModal] = useState<BulkModalKind>(null);
  const [bulkBusy, setBulkBusy] = useState(false);
  const [singleModal, setSingleModal] = useState<{ kind: ModalKind; target: ConsoleEvent } | null>(
    null,
  );
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const filterResetKey = JSON.stringify([
    filters.kind,
    filters.state,
    debouncedQ,
    filters.unhandled,
    selection,
  ]);

  const refetchInterval = useFallbackRefetchInterval(10_000);
  const query = useInfiniteQuery({
    queryKey: [
      ...queryKeys.eventConsole,
      filters.kind,
      filters.state,
      debouncedQ,
      filters.unhandled,
      selection,
    ],
    initialPageParam: '',
    queryFn: ({ pageParam }) =>
      enterpriseApi.events({
        kind: filters.kind || undefined,
        state: filters.state || undefined,
        q: debouncedQ.trim() || undefined,
        unhandled: filters.unhandled || undefined,
        selection,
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

  const bulkSelection = useBulkSelection(events, getEventKey, filterResetKey);
  const { selectedItems } = bulkSelection;
  const selectedProblems = useMemo(
    () => selectedItems.filter((ev) => ev.kind === 'problem'),
    [selectedItems],
  );
  const dedupedTargets = useMemo(() => dedupeObjectTargets(selectedItems), [selectedItems]);
  const dedupedProblems = useMemo(() => dedupeObjectTargets(selectedProblems), [selectedProblems]);
  const unacknowledgedProblems = useMemo(
    () => dedupedProblems.filter((ev) => !ev.acknowledged),
    [dedupedProblems],
  );
  const acknowledgedCount = dedupedProblems.length - unacknowledgedProblems.length;

  const { scrollRef, ...virtualRows } = useVirtualList({
    count: events.length,
    estimateSize: 44,
    overscan: 8,
  });

  const forceCheckMutation = useMutation({
    mutationFn: (ev: ConsoleEvent) =>
      api.forceCheck(ev.object_type, ev.host_name, ev.service_desc),
    onSuccess: (_res, ev) => {
      setNotice({
        kind: 'success',
        message: phrase('Forced check scheduled for {label}.', { label: eventTargetLabel(ev) }),
      });
      void invalidateAfterCommand(qc);
    },
    onError: (err) => {
      setNotice({
        kind: 'error',
        message: errorText(err, phrase('Force check failed')),
      });
    },
  });

  const eventKeys = useMemo(() => events.map(getEventKey), [events]);

  const { activeIndex } = useTriageKeyboard({
    itemCount: events.length,
    itemKeys: eventKeys,
    resetKey: filterResetKey,
    canOperate,
    onMove: (idx) => {
      virtualRows.virtualizer.scrollToIndex(idx, { align: 'auto' });
    },
    onInspect: (idx) => {
      const ev = events[idx];
      if (ev) inspect(inspectObject(ev.host_name, ev.service_desc));
    },
    onAck: (idx) => {
      const ev = events[idx];
      if (ev) setSingleModal({ kind: 'ack', target: ev });
    },
    onDowntime: (idx) => {
      const ev = events[idx];
      if (ev) setSingleModal({ kind: 'downtime', target: ev });
    },
    onRecheck: (idx) => {
      const ev = events[idx];
      if (ev) forceCheckMutation.mutate(ev);
    },
  });

  useEffect(() => {
    if (activeIndex < 0) return;
    const el = scrollRef.current?.querySelector<HTMLElement>(`tr[data-index="${activeIndex}"]`);
    if (el && typeof el.scrollIntoView === 'function') {
      el.scrollIntoView({ block: 'nearest' });
    }
  }, [activeIndex, scrollRef]);

  const activeEventId = activeIndex >= 0 ? events[activeIndex]?.id : undefined;

  const runBulk = async (
    title: Message,
    targets: readonly ConsoleEvent[],
    command: (ev: ConsoleEvent) => Promise<unknown>,
  ) => {
    if (targets.length === 0) return;
    setBulkBusy(true);
    try {
      const res = await runBounded(targets, CONCURRENT_COMMANDS, command, eventTargetLabel);
      setNotice(formatBulkNotice(phrase(title), phrase('event(s)'), res));
      setBulkModal(null);
      bulkSelection.clear();
      void invalidateAfterCommand(qc);
    } finally {
      setBulkBusy(false);
    }
  };

  const handleBulkRecheck = () =>
    void runBulk(msg('Bulk recheck'), dedupedTargets, (ev) =>
      api.forceCheck(ev.object_type, ev.host_name, ev.service_desc),
    );

  const handleBulkAck = ({ includeAcknowledged, ...options }: BulkAckParams) =>
    void runBulk(
      msg('Bulk acknowledge'),
      includeAcknowledged ? dedupedProblems : unacknowledgedProblems,
      (ev) =>
        api.acknowledge({
          object_type: ev.object_type,
          host_name: ev.host_name,
          service_desc: ev.service_desc || '',
          ...options,
        }),
    );

  const handleBulkDowntime = ({ comment, startTime, endTime }: BulkDowntimeParams) =>
    void runBulk(msg('Bulk downtime'), dedupedTargets, (ev) =>
      api.scheduleDowntime({
        object_type: ev.object_type,
        host_name: ev.host_name,
        service_desc: ev.service_desc || '',
        comment,
        start_time: startTime,
        end_time: endTime,
      }),
    );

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
          <WallModeButton />
          <button
            type="button"
            onClick={() => void query.refetch()}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:border-slate-700 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />
            {t('Refresh')}
          </button>
        </div>
      </div>

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <div className="flex flex-wrap items-center gap-2 rounded-xl border border-slate-200 bg-white p-3 dark:border-slate-800 dark:bg-slate-900/70">
        <div className="relative min-w-[180px] flex-1">
          <Search
            className="pointer-events-none absolute left-2.5 top-2 h-4 w-4 text-slate-400"
            aria-hidden="true"
          />
          <input
            type="search"
            value={filters.q}
            onChange={(e) => setFilter('q', e.target.value)}
            placeholder={t('Filter host, service, message…')}
            className="w-full rounded-lg border border-slate-300 bg-transparent py-1.5 pl-8 pr-3 text-xs dark:border-slate-700"
          />
        </div>
        <select
          aria-label={t('Event kind')}
          value={filters.kind}
          onChange={(e) => setFilter('kind', e.target.value)}
          className="rounded-lg border border-slate-300 bg-white px-2.5 py-1.5 text-xs dark:border-slate-700 dark:bg-slate-900"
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
          className="rounded-lg border border-slate-300 bg-white px-2.5 py-1.5 text-xs dark:border-slate-700 dark:bg-slate-900"
        >
          <option value="">{t('All states')}</option>
          <option value="CRITICAL">CRITICAL</option>
          <option value="DOWN">DOWN</option>
          <option value="WARNING">WARNING</option>
          <option value="UNKNOWN">UNKNOWN</option>
          <option value="OK">OK</option>
          <option value="UP">UP</option>
        </select>
        <ScopePicker
          scope={selection}
          onChange={(next) => {
            const params = selectionParams(next);
            setFilters({
              realm: params.realm ?? '',
              hostgroup: params.hostgroup ?? '',
              servicegroup: params.servicegroup ?? '',
              business_impact: params.business_impact ?? '',
              check: params.check ?? '',
              host: params.host ?? '',
            });
          }}
        />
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
          {t('{count} open root problem(s) pinned at top — never hidden behind recent log noise', {
            count: pinnedProblems,
          })}
        </div>
      )}

      {canOperate && (
        <BulkActionBar
          ariaLabel={t('Bulk event actions')}
          count={bulkSelection.selectedCount}
          problemCount={dedupedProblems.length}
          objectLabel={t('event(s)')}
          busy={bulkBusy}
          onRecheck={handleBulkRecheck}
          onAck={() => setBulkModal('ack')}
          onDowntime={() => setBulkModal('downtime')}
          onClear={bulkSelection.clear}
        />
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
        {canOperate && events.length > 0 && (
          <div className="flex items-center justify-between px-1 text-xs text-slate-600 dark:text-slate-400">
            <label className="inline-flex items-center gap-2 font-medium lg:hidden">
              <input
                type="checkbox"
                checked={bulkSelection.allVisibleSelected}
                onChange={bulkSelection.toggleAll}
                aria-label={t('Select all')}
              />
              {t('Select all')}
            </label>
            <span className="hidden font-mono text-[11px] text-slate-500 sm:inline">
              {t('j/k navigate · Enter inspect · a ack · d downtime · r recheck')}
            </span>
          </div>
        )}

        <div
          ref={scrollRef}
          data-testid="event-console-virtual-scroll"
          tabIndex={0}
          className="max-h-[70vh] overflow-auto rounded-2xl border border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900/70 md:max-h-none md:h-[calc(100vh-20rem)] md:min-h-[24rem]"
        >
          <DataTable
            items={events}
            rowKey={(ev) => ev.id}
            empty={t('No matching events.')}
            cellPadding="px-3 py-2.5"
            className="min-w-[760px] text-xs"
            rows={virtualRows}
            rowClassName={(ev) => {
              const base = ev.kind === 'problem' ? 'bg-rose-500/[0.03]' : '';
              return ev.id === activeEventId
                ? `${base} ring-2 ring-inset ring-sky-500 bg-sky-500/10`
                : base;
            }}
            columns={[
              canOperate && {
                label: t('Select'),
                header: (
                  <input
                    type="checkbox"
                    aria-label={t('Select all visible events')}
                    checked={bulkSelection.allVisibleSelected}
                    onChange={bulkSelection.toggleAll}
                  />
                ),
                card: 'select',
                width: 'w-8',
                cell: (ev) => (
                  <input
                    type="checkbox"
                    checked={bulkSelection.isSelected(ev.id)}
                    onChange={() => bulkSelection.toggleOne(ev)}
                    aria-label={t('Select {name}', { name: eventTargetLabel(ev) })}
                  />
                ),
              },
              {
                label: t('Time'),
                className:
                  'whitespace-nowrap font-mono text-[11px] text-slate-600 dark:text-slate-400 tabular-nums',
                cell: (ev) => <Timestamp value={ev.occurred_at} stacked />,
              },
              {
                label: t('Kind'),
                className: 'whitespace-nowrap font-mono uppercase text-[10px]',
                cell: (ev) => (
                  <span className="inline-flex items-center gap-1 rounded border border-slate-300 px-1.5 py-0.5 dark:border-slate-700">
                    {ev.kind === 'problem' && (
                      <Pin className="h-2.5 w-2.5 text-rose-500" aria-hidden="true" />
                    )}
                    {eventKindLabel(ev.kind)}
                  </span>
                ),
              },
              {
                label: t('State'),
                className: 'whitespace-nowrap',
                cell: (ev) => <StateBadge state={ev.state} />,
              },
              {
                label: t('Target'),
                card: 'title',
                className: 'font-mono',
                cell: (ev) => (
                  <div className="inline-flex flex-wrap items-center gap-1.5">
                    <InspectLink
                      target={inspectObject(ev.host_name, ev.service_desc)}
                      className="inline-flex flex-wrap items-center gap-1.5 text-sky-700 hover:underline dark:text-sky-400"
                    >
                      <span className="font-semibold">{ev.host_name}</span>
                      {ev.service_desc ? <span>/ {ev.service_desc}</span> : null}
                    </InspectLink>
                    <ObjectFlagPills acknowledged={ev.acknowledged} inDowntime={ev.in_downtime} />
                  </div>
                ),
              },
              {
                label: t('Message'),
                className: 'max-w-md truncate text-slate-600 dark:text-slate-300',
                cell: (ev) => ev.message || '—',
              },
            ]}
          />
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
              <RefreshCw className="h-3 w-3" aria-hidden="true" />{' '}
              {t('Retry')}
            </button>
          </div>
        )}

        {canLoadMore && (
          <div className="flex justify-center">
            <button
              type="button"
              disabled={query.isFetchingNextPage}
              onClick={handleLoadMore}
              className="rounded-lg border border-slate-300 px-4 py-2 text-xs font-medium hover:bg-slate-100 disabled:opacity-50 dark:border-slate-700 dark:hover:bg-slate-800"
            >
              {query.isFetchingNextPage ? t('Loading older events…') : t('Load older events')}
            </button>
          </div>
        )}
      </QueryStateGuard>

      <BulkActionModal
        kind={bulkModal}
        count={bulkModal === 'ack' ? dedupedProblems.length : dedupedTargets.length}
        skippedCount={
          bulkModal === 'ack' ? bulkSelection.selectedCount - selectedProblems.length : 0
        }
        acknowledgedCount={acknowledgedCount}
        objectLabel={t('event(s)')}
        busy={bulkBusy}
        onClose={() => setBulkModal(null)}
        onSubmitAck={handleBulkAck}
        onSubmitDowntime={handleBulkDowntime}
      />

      {singleModal && (
        <CommandModal
          kind={singleModal.kind}
          objectType={singleModal.target.object_type}
          hostName={singleModal.target.host_name}
          serviceDesc={singleModal.target.service_desc}
          author={user.username}
          currentAck={singleModal.target.acknowledged ? {} : undefined}
          onClose={() => setSingleModal(null)}
          onSuccess={() => {
            setNotice({ kind: 'success', message: phrase('Command dispatched successfully.') });
            void invalidateAfterCommand(qc);
          }}
        />
      )}
    </div>
  );
};
