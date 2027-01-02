// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { useInfiniteQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import {
  ChevronDown,
  ChevronRight,
  Download,
  Inbox,
  Pause,
  Pin,
  Play,
  RefreshCw,
  Search,
  X,
} from 'lucide-react';
import { api, errorText } from '../api/client';
import { enterpriseApi, type ConsoleEvent } from '../api/enterprise';
import { invalidateAfterCommand, queryKeys } from '../api/queryKeys';
import { acquireQueryRootPause, useFallbackRefetchInterval } from '../api/sse';
import type { AuthUser, BulkCommandRequest, BulkCommandTarget } from '../api/types';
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
import { SnoozeMenu } from '../components/SnoozeMenu';
import { ObjectFlagPills, StateBadge } from '../components/StateBadge';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { Timestamp } from '../components/Timestamp';
import { WallModeButton } from '../components/WallModeButton';
import {
  FIELD_LABELS,
  SELECTION_FIELDS,
  cleanSelection,
  elementLabel,
  selectionParams,
} from '../explore/selection';
import { useBulkSelection } from '../hooks/useBulkSelection';
import { useCursorPaginatedList } from '../hooks/useCursorPaginatedList';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useNow } from '../hooks/useNow';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { useVirtualList } from '../hooks/useVirtualList';
import { msg, phrase, t, type Message } from '../i18n/i18n';
import { assertNever } from '../utils/assertNever';
import {
  buildEventsCsv,
  downloadCsvFile,
  executeBulkCommand,
  formatBulkCommandChunkFailureNotice,
  formatBulkCommandNotice,
} from '../utils/bulkActions';
import {
  EVENT_TIME_RANGES,
  filterEventsByTimeRange,
  isActionableEvent,
  shouldOfferMessageExpand,
  toBulkCommandTarget,
  type EventTimeRange,
} from '../utils/eventConsole';
import { dedupeObjectTargets } from '../utils/triageShortcuts';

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

function eventKindFilterLabel(kind: string): string {
  switch (kind) {
    case 'problem':
      return t('Root problems');
    case 'state_change':
      return t('State changes');
    case 'notification':
      return t('Notifications');
    default:
      return kind;
  }
}

function rangeButtonLabel(range: EventTimeRange): string {
  switch (range) {
    case '':
      return t('All');
    case '1h':
      return '1h';
    case '6h':
      return '6h';
    case '24h':
      return '24h';
    case '7d':
      return '7d';
    default:
      return assertNever(range, 'EventTimeRange');
  }
}

const getEventKey = (ev: ConsoleEvent) => ev.id;
const eventTargetLabel = (ev: ConsoleEvent) =>
  ev.service_desc ? `${ev.host_name} / ${ev.service_desc}` : ev.host_name;

const EVENT_CONSOLE_FILTER_SCHEMA = {
  kind: { kind: 'string' },
  state: { kind: 'string' },
  range: { kind: 'enum', values: EVENT_TIME_RANGES, defaultValue: '' },
  q: { kind: 'string' },
  realm: { kind: 'string' },
  hostgroup: { kind: 'string' },
  servicegroup: { kind: 'string' },
  business_impact: { kind: 'string' },
  check: { kind: 'string' },
  host: { kind: 'string' },
  unhandled: { kind: 'boolean' },
} as const satisfies UrlFilterSchema;

interface FilterChip {
  readonly key: string;
  readonly label: string;
  readonly removeLabel: string;
  readonly onRemove: () => void;
}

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
  const [paused, setPaused] = useState(false);
  const [expandedMessages, setExpandedMessages] = useState<Record<string, boolean>>({});
  const [bulkModal, setBulkModal] = useState<BulkModalKind>(null);
  const [bulkBusy, setBulkBusy] = useState(false);
  const [singleModal, setSingleModal] = useState<{ kind: ModalKind; target: ConsoleEvent } | null>(
    null,
  );
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const didMountRef = useRef(false);

  const filterResetKey = JSON.stringify([
    filters.kind,
    filters.state,
    filters.range,
    debouncedQ,
    filters.unhandled,
    selection,
  ]);

  useEffect(() => {
    if (!paused) return;
    return acquireQueryRootPause(queryKeys.eventConsole[0]);
  }, [paused]);

  const fallbackRefetchInterval = useFallbackRefetchInterval(10_000);
  const query = useInfiniteQuery({
    queryKey: [
      ...queryKeys.eventConsole,
      filters.kind,
      filters.state,
      filters.range,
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
        from: filters.range || undefined,
        selection,
        limit: 100,
        cursor: pageParam || undefined,
      }),
    getNextPageParam: (lastPage) => lastPage.next_cursor || undefined,
    refetchInterval: paused ? false : fallbackRefetchInterval,
    refetchOnWindowFocus: !paused,
    refetchOnReconnect: !paused,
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
    items: loadedEvents,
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

  const nowMs = useNow();
  const events = useMemo(
    () => filterEventsByTimeRange(loadedEvents, filters.range, nowMs),
    [loadedEvents, filters.range, nowMs],
  );

  const pinnedProblems = rawPages[0]?.open_problems_count ?? 0;

  const actionableEvents = useMemo(() => events.filter(isActionableEvent), [events]);
  const bulkSelection = useBulkSelection(actionableEvents, getEventKey, filterResetKey);
  const { selectedItems } = bulkSelection;
  const dedupedProblems = useMemo(() => dedupeObjectTargets(selectedItems), [selectedItems]);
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

  useEffect(() => {
    if (!didMountRef.current) {
      didMountRef.current = true;
      return;
    }
    virtualRows.virtualizer.measure();
  }, [expandedMessages, virtualRows.virtualizer]);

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
      if (ev && isActionableEvent(ev)) {
        setSingleModal({ kind: 'ack', target: ev });
      }
    },
    onSnooze: (idx) => {
      const ev = events[idx];
      if (!ev || !isActionableEvent(ev)) return;
      const trigger = scrollRef.current?.querySelector<HTMLButtonElement>(
        `tr[data-index="${idx}"] button[aria-haspopup="menu"]`,
      );
      if (trigger) {
        trigger.focus();
        trigger.click();
      }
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
    buildRequest: (bulkTargets: BulkCommandTarget[]) => BulkCommandRequest,
  ) => {
    if (targets.length === 0) return;
    setBulkBusy(true);
    try {
      const bulkTargets = targets.map(toBulkCommandTarget);
      const outcome = await executeBulkCommand(buildRequest(bulkTargets));
      if (outcome.chunkError !== undefined) {
        if (outcome.completedChunks === 0) {
          setNotice({
            kind: 'error',
            message: errorText(outcome.chunkError, phrase('Bulk command failed')),
          });
        } else {
          setNotice(
            formatBulkCommandChunkFailureNotice(
              phrase(title),
              outcome.response,
              outcome.abortedTargets,
              outcome.chunkError,
            ),
          );
          if (outcome.response.succeeded > 0) {
            void invalidateAfterCommand(qc);
          }
        }
        setBulkModal(null);
        return;
      }
      setNotice(formatBulkCommandNotice(phrase(title), phrase('event(s)'), outcome.response));
      setBulkModal(null);
      bulkSelection.clear();
      void invalidateAfterCommand(qc);
    } catch (err) {
      setNotice({ kind: 'error', message: errorText(err, phrase('Bulk command failed')) });
      setBulkModal(null);
    } finally {
      setBulkBusy(false);
    }
  };

  const handleBulkRecheck = () =>
    void runBulk(msg('Bulk recheck'), dedupedProblems, (targets) => ({
      action: 'force_check',
      targets,
    }));

  const handleBulkAck = ({ includeAcknowledged, comment, sticky, persistent, notify }: BulkAckParams) =>
    void runBulk(
      msg('Bulk acknowledge'),
      includeAcknowledged ? dedupedProblems : unacknowledgedProblems,
      (targets) => ({
        action: 'acknowledge',
        targets,
        comment,
        sticky,
        persistent,
        notify,
      }),
    );

  const handleBulkDowntime = ({ comment, startTime, endTime }: BulkDowntimeParams) =>
    void runBulk(msg('Bulk downtime'), dedupedProblems, (targets) => ({
      action: 'downtime',
      targets,
      comment,
      start_time: startTime,
      end_time: endTime,
    }));

  const togglePaused = () => {
    const next = !paused;
    setPaused(next);
    if (!next) {
      void query.refetch();
    }
  };

  const toggleMessageExpanded = (id: string) => {
    setExpandedMessages((prev) => ({ ...prev, [id]: !prev[id] }));
  };

  const clearAllFilters = () =>
    setFilters({
      q: '',
      kind: '',
      state: '',
      range: '',
      unhandled: false,
      realm: '',
      hostgroup: '',
      servicegroup: '',
      business_impact: '',
      check: '',
      host: '',
    });

  const activeChips: FilterChip[] = [];
  if (filters.q.trim()) {
    activeChips.push({
      key: 'q',
      label: `${t('Search')}: ${filters.q.trim()}`,
      removeLabel: t('Clear search filter'),
      onRemove: () => setFilter('q', ''),
    });
  }
  if (filters.kind) {
    activeChips.push({
      key: 'kind',
      label: `${t('Kind')}: ${eventKindFilterLabel(filters.kind)}`,
      removeLabel: t('Clear kind filter'),
      onRemove: () => setFilter('kind', ''),
    });
  }
  if (filters.state) {
    activeChips.push({
      key: 'state',
      label: `${t('State')}: ${filters.state}`,
      removeLabel: t('Clear state filter'),
      onRemove: () => setFilter('state', ''),
    });
  }
  if (filters.range) {
    activeChips.push({
      key: 'range',
      label: `${t('Time range')}: ${filters.range}`,
      removeLabel: t('Clear time range filter'),
      onRemove: () => setFilter('range', ''),
    });
  }
  if (filters.unhandled) {
    activeChips.push({
      key: 'unhandled',
      label: t('Unhandled only'),
      removeLabel: t('Clear unhandled filter'),
      onRemove: () => setFilter('unhandled', false),
    });
  }
  for (const field of SELECTION_FIELDS) {
    const val = selection[field];
    if (val) {
      activeChips.push({
        key: field,
        label: `${t(FIELD_LABELS[field])}: ${elementLabel(field, val)}`,
        removeLabel: t('Remove {field} filter', { field: t(FIELD_LABELS[field]) }),
        onRemove: () => setFilter(field, ''),
      });
    }
  }

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="inline-flex items-center gap-2 text-2xl font-bold tracking-tight">
            <Inbox className="h-6 w-6 text-sky-500" aria-hidden="true" />
            {t('Event Console')}
            {paused && (
              <span className="rounded-full bg-amber-500/15 px-2 py-0.5 font-mono text-[10px] font-semibold uppercase text-amber-800 dark:text-amber-300">
                {t('Paused')}
              </span>
            )}
          </h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Unified event tray pinning open root problems above paginated state transitions and notifications.')}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <SavedFiltersMenu page="events" user={user} />
          <button
            type="button"
            disabled={events.length === 0}
            onClick={() => downloadCsvFile('fushinban-events.csv', buildEventsCsv(events))}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 disabled:opacity-40 dark:border-slate-700 dark:hover:bg-slate-800"
          >
            <Download className="h-3.5 w-3.5" aria-hidden="true" />
            {t('Export CSV')}
          </button>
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

      <div className="space-y-2.5 rounded-xl border border-slate-200 bg-white p-3 dark:border-slate-800 dark:bg-slate-900/70">
        <div className="flex flex-wrap items-center gap-2">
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
          <div
            role="group"
            aria-label={t('Time range')}
            className="inline-flex flex-wrap gap-0.5 rounded-lg border border-slate-300 bg-slate-50 p-0.5 dark:border-slate-700 dark:bg-slate-950"
          >
            {EVENT_TIME_RANGES.map((preset) => {
              const pressed = filters.range === preset;
              return (
                <button
                  key={preset || 'all'}
                  type="button"
                  aria-pressed={pressed}
                  onClick={() => setFilter('range', preset)}
                  className={`rounded-md px-2 py-1 font-mono text-xs font-medium transition-colors ${
                    pressed
                      ? 'bg-sky-700 text-white'
                      : 'text-slate-700 hover:bg-slate-200 dark:text-slate-300 dark:hover:bg-slate-800'
                  }`}
                >
                  {rangeButtonLabel(preset)}
                </button>
              );
            })}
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

        {activeChips.length > 0 && (
          <div
            data-testid="event-console-active-chips"
            className="flex flex-wrap items-center gap-1.5 text-xs"
          >
            {activeChips.map((chip) => (
              <span
                key={chip.key}
                className="inline-flex items-center gap-1 rounded-full border border-sky-500/35 bg-sky-500/10 px-2.5 py-0.5 font-mono text-[11px] text-sky-800 dark:text-sky-300"
              >
                {chip.label}
                <button
                  type="button"
                  aria-label={chip.removeLabel}
                  onClick={chip.onRemove}
                  className="rounded-full p-0.5 hover:bg-sky-500/20"
                >
                  <X className="h-3 w-3" aria-hidden="true" />
                </button>
              </span>
            ))}
            <button
              type="button"
              onClick={clearAllFilters}
              className="text-xs font-medium text-sky-700 hover:underline dark:text-sky-400"
            >
              {t('Clear all')}
            </button>
          </div>
        )}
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
                disabled={actionableEvents.length === 0}
                title={
                  actionableEvents.length === 0 ? t('No active problem events visible') : undefined
                }
                checked={actionableEvents.length > 0 && bulkSelection.allVisibleSelected}
                onChange={bulkSelection.toggleAll}
                aria-label={t('Select all')}
              />
              {t('Select all')}
            </label>
            <span className="hidden font-mono text-[11px] text-slate-500 sm:inline">
              {t('j/k navigate · Enter inspect · a ack · s snooze · d downtime · r recheck')}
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
            className="min-w-[820px] text-xs"
            rows={virtualRows}
            rowProps={(ev) => (ev.id === activeEventId ? { 'data-triage-active': 'true' } : undefined)}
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
                    disabled={actionableEvents.length === 0}
                    title={
                      actionableEvents.length === 0
                        ? t('No active problem events visible')
                        : undefined
                    }
                    checked={actionableEvents.length > 0 && bulkSelection.allVisibleSelected}
                    onChange={bulkSelection.toggleAll}
                  />
                ),
                card: 'select',
                width: 'w-8',
                cell: (ev) => {
                  const actionable = isActionableEvent(ev);
                  return (
                    <input
                      type="checkbox"
                      disabled={!actionable}
                      title={!actionable ? t('Historical event — not an active problem') : undefined}
                      checked={actionable && bulkSelection.isSelected(ev.id)}
                      onChange={() => {
                        if (actionable) bulkSelection.toggleOne(ev);
                      }}
                      aria-label={t('Select {name}', { name: eventTargetLabel(ev) })}
                      className={!actionable ? 'cursor-not-allowed opacity-40' : undefined}
                    />
                  );
                },
              },
              {
                label: t('Time'),
                className:
                  'whitespace-nowrap font-mono text-[11px] text-slate-600 dark:text-slate-400 tabular-nums align-top',
                cell: (ev) => <Timestamp value={ev.occurred_at} stacked />,
              },
              {
                label: t('Kind'),
                className: 'whitespace-nowrap font-mono uppercase text-[10px] align-top',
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
                className: 'whitespace-nowrap align-top',
                cell: (ev) => <StateBadge state={ev.state} />,
              },
              {
                label: t('Target'),
                card: 'title',
                className: 'font-mono align-top',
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
                className: 'max-w-md text-slate-600 dark:text-slate-300 align-top',
                cell: (ev) => {
                  const message = ev.message;
                  if (!message) return <span>—</span>;
                  const isExpanded = Boolean(expandedMessages[ev.id]);
                  const showChevron = shouldOfferMessageExpand(message);
                  return (
                    <button
                      type="button"
                      title={message}
                      aria-expanded={isExpanded}
                      onClick={() => toggleMessageExpanded(ev.id)}
                      className="flex w-full max-w-md items-start gap-1 text-left hover:text-slate-900 dark:hover:text-slate-100"
                    >
                      {showChevron &&
                        (isExpanded ? (
                          <ChevronDown
                            className="mt-0.5 h-3.5 w-3.5 shrink-0 text-sky-600 dark:text-sky-400"
                            aria-hidden="true"
                          />
                        ) : (
                          <ChevronRight
                            className="mt-0.5 h-3.5 w-3.5 shrink-0 text-slate-400"
                            aria-hidden="true"
                          />
                        ))}
                      <span
                        className={
                          isExpanded
                            ? 'min-w-0 flex-1 whitespace-pre-wrap break-words font-mono text-[11px]'
                            : 'min-w-0 flex-1 truncate'
                        }
                      >
                        {message}
                      </span>
                    </button>
                  );
                },
              },
              canOperate && {
                label: t('Actions'),
                card: 'actions',
                className: 'whitespace-nowrap align-top',
                align: 'right',
                cell: (ev) => {
                  if (!isActionableEvent(ev)) return null;
                  const label = eventTargetLabel(ev);
                  return (
                    <SnoozeMenu
                      objectType={ev.object_type}
                      hostName={ev.host_name}
                      serviceDesc={ev.service_desc}
                      onSuccess={(preset) => {
                        setNotice({
                          kind: 'success',
                          message: phrase('Snoozed {label} for {duration}.', {
                            label,
                            duration: preset.label,
                          }),
                        });
                      }}
                      onError={(err) => {
                        setNotice({
                          kind: 'error',
                          message: errorText(err, phrase('Quick snooze failed')),
                        });
                      }}
                    />
                  );
                },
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
        count={dedupedProblems.length}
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
