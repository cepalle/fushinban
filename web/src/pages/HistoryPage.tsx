// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { ChevronDown, ChevronLeft, ChevronRight, Download, X } from 'lucide-react';
import { api } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import type { AuditEntry, AuthUser, NotificationLogEntry, StateHistoryEntry } from '../api/types';
import { DataTable } from '../components/DataTable';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { SegmentedControl } from '../components/SegmentedControl';
import { StateBadge, StateTypePill } from '../components/StateBadge';
import { TabBar } from '../components/TabBar';
import { tabPanelProps } from '../components/tabBarLogic';
import { Timestamp } from '../components/Timestamp';
import { InspectLink } from '../components/inspector/InspectLink';
import { inspectObject } from '../components/inspector/inspectTarget';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { useVirtualList } from '../hooks/useVirtualList';
import { assertNever } from '../utils/assertNever';
import { buildHistoryCsv, downloadCsvFile } from '../utils/bulkActions';
import {
  HISTORY_RANGE_PRESETS,
  HISTORY_STATE_TYPE_VALUES,
  HISTORY_STATE_VALUES,
  extractAuditDetailFields,
  filterAuditEntries,
  formatAuditDetailsPretty,
  formatAuditDetailsSummary,
  isHistoryStateFilter,
  resolveActiveRangePreset,
  type HistoryRangePreset,
  type HistoryStateTypeFilter,
} from '../utils/historyForensics';
import { objectLabel } from '../utils/objectLink';
import { t } from '../i18n/i18n';

const PAGE_SIZE = 100;

type HistoryTab = 'state' | 'notification' | 'audit';
type HistoryRow = StateHistoryEntry | NotificationLogEntry | AuditEntry;

function isStateHistoryEntry(row: HistoryRow | undefined): row is StateHistoryEntry {
  return row !== undefined && 'attempt' in row && 'state_type' in row;
}

function isNotificationLogEntry(row: HistoryRow | undefined): row is NotificationLogEntry {
  return row !== undefined && 'notification_type' in row && 'contact_name' in row;
}

function isAuditEntry(row: HistoryRow | undefined): row is AuditEntry {
  return row !== undefined && 'actor' in row && 'action' in row;
}

function historyTabLabel(tab: HistoryTab): string {
  switch (tab) {
    case 'state':
      return t('State Alerts');
    case 'notification':
      return t('Notifications');
    case 'audit':
      return t('Audit Log');
    default:
      return assertNever(tab, 'HistoryPage tab');
  }
}

function rangePresetLabel(preset: HistoryRangePreset): string {
  switch (preset) {
    case '1h':
      return '1h';
    case '6h':
      return '6h';
    case '24h':
      return '24h';
    case '7d':
      return '7d';
    case '30d':
      return '30d';
    case '':
      return t('All');
    default:
      return assertNever(preset, 'HistoryRangePreset');
  }
}

interface HistoryCursorEntry {
  cursor: string;
  offset: number;
}

const INITIAL_STACK: HistoryCursorEntry[] = [{ cursor: '', offset: 0 }];

/** The pages gone through, which only make sense for the log and the search they were read with. */
interface HistoryPaging {
  tab: HistoryTab;
  q: string;
  host: string;
  service: string;
  state: string;
  stateType: string;
  from: string;
  to: string;
  stack: HistoryCursorEntry[];
  pageIndex: number;
}

const HISTORY_URL_SCHEMA = {
  tab: { kind: 'enum', values: ['state', 'notification', 'audit'], defaultValue: 'state' },
  q: { kind: 'string' },
  host: { kind: 'string' },
  service: { kind: 'string' },
  state: { kind: 'enum', values: HISTORY_STATE_VALUES, defaultValue: '' },
  stateType: {
    kind: 'enum',
    param: 'state_type',
    values: HISTORY_STATE_TYPE_VALUES,
    defaultValue: '',
  },
  actor: { kind: 'string' },
  action: { kind: 'string' },
  from: { kind: 'string' },
  to: { kind: 'string' },
} as const satisfies UrlFilterSchema;

export const HistoryPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const isAdmin = user.role === 'admin';
  const { filters, setFilter, setFilters } = useUrlSyncedFilters(HISTORY_URL_SCHEMA);
  const { tab, q, host, service, state, stateType, actor, action, from, to } = filters;
  const effectiveTab = !isAdmin && tab === 'audit' ? 'state' : tab;
  const visibleTabs = isAdmin
    ? (['state', 'notification', 'audit'] as const)
    : (['state', 'notification'] as const);
  const debouncedQ = useDebouncedValue(q, 250);
  const activeState = effectiveTab === 'audit' ? '' : state;
  const activeStateType = effectiveTab === 'state' ? stateType : '';

  const [paging, setPaging] = useState<HistoryPaging>({
    tab: effectiveTab,
    q: debouncedQ,
    host,
    service,
    state: activeState,
    stateType: activeStateType,
    from,
    to,
    stack: INITIAL_STACK,
    pageIndex: 0,
  });
  const [expandedRow, setExpandedRow] = useState<{ readonly tab: HistoryTab; readonly id: number } | null>(
    null,
  );
  const refetchInterval = useFallbackRefetchInterval(15_000, 30_000);

  // A cursor of another log or another search is never sent, whatever changed them: a click, typing
  // once it is debounced, or the Back button.
  const pagingApplies =
    paging.tab === effectiveTab &&
    paging.q === debouncedQ &&
    paging.host === host &&
    paging.service === service &&
    paging.state === activeState &&
    paging.stateType === activeStateType &&
    paging.from === from &&
    paging.to === to;
  const cursorStack = pagingApplies ? paging.stack : INITIAL_STACK;
  const pageIndex = pagingApplies ? paging.pageIndex : 0;
  const goToPage = (stack: HistoryCursorEntry[], index: number) => {
    setExpandedRow(null);
    setPaging({
      tab: effectiveTab,
      q: debouncedQ,
      host,
      service,
      state: activeState,
      stateType: activeStateType,
      from,
      to,
      stack,
      pageIndex: index,
    });
  };

  const handleTabChange = (nextTab: HistoryTab) => {
    goToPage(INITIAL_STACK, 0);
    setFilter('tab', nextTab, { replace: false });
  };

  const handleQueryChange = (value: string) => {
    setFilter('q', value);
  };

  const activeRangePreset = resolveActiveRangePreset(from, to);
  const hasCustomTimeRange = Boolean((from || to) && activeRangePreset === null);

  const currentEntry = cursorStack[pageIndex] ?? { cursor: '', offset: 0 };

  const { data, isLoading, isError, error, isFetching, refetch } = useQuery({
    queryKey: [
      ...queryKeys.history,
      effectiveTab,
      debouncedQ,
      host,
      service,
      activeState,
      activeStateType,
      from,
      to,
      PAGE_SIZE,
      currentEntry.cursor,
      currentEntry.offset,
    ],
    queryFn: () =>
      api.historyPage(effectiveTab, debouncedQ, PAGE_SIZE, {
        cursor: currentEntry.cursor || undefined,
        offset: currentEntry.cursor ? undefined : currentEntry.offset,
        ...(host ? { host } : {}),
        ...(service ? { service } : {}),
        ...(activeState ? { state: activeState } : {}),
        ...(activeStateType ? { state_type: activeStateType } : {}),
        ...(from ? { from } : {}),
        ...(to ? { to } : {}),
      }),
    enabled: effectiveTab !== 'audit' || isAdmin,
    refetchInterval,
  });

  const rows = useMemo(() => data?.items ?? [], [data?.items]);
  const auditEntries = useMemo(
    () => (effectiveTab === 'audit' ? rows.filter(isAuditEntry) : []),
    [effectiveTab, rows],
  );
  const visibleAuditEntries = useMemo(
    () => filterAuditEntries(auditEntries, actor, action),
    [auditEntries, actor, action],
  );
  const stateEntries = useMemo(
    () => (effectiveTab === 'state' ? rows.filter(isStateHistoryEntry) : []),
    [effectiveTab, rows],
  );
  const notificationEntries = useMemo(
    () => (effectiveTab === 'notification' ? rows.filter(isNotificationLogEntry) : []),
    [effectiveTab, rows],
  );

  const visibleRowCount =
    effectiveTab === 'audit'
      ? visibleAuditEntries.length
      : effectiveTab === 'notification'
        ? notificationEntries.length
        : stateEntries.length;

  const nextCursor = data?.next_cursor || '';
  const hasNext = nextCursor
    ? true
    : typeof data?.total === 'number'
      ? currentEntry.offset + rows.length < data.total
      : false;

  const handleNextPage = () => {
    if (!hasNext) return;
    const nextEntry: HistoryCursorEntry = nextCursor
      ? { cursor: nextCursor, offset: 0 }
      : { cursor: '', offset: currentEntry.offset + PAGE_SIZE };
    const nextStack = cursorStack.slice(0, pageIndex + 1);
    nextStack.push(nextEntry);
    goToPage(nextStack, pageIndex + 1);
  };

  const { scrollRef, ...virtualRows } = useVirtualList({
    count: visibleRowCount,
    estimateSize: 46,
    overscan: 8,
  });

  const toggleExpand = (id: number) => {
    setExpandedRow((prev) =>
      prev && prev.tab === effectiveTab && prev.id === id ? null : { tab: effectiveTab, id },
    );
  };

  const hasAuditPageFilters = effectiveTab === 'audit' && Boolean(actor.trim() || action.trim());

  const hasActiveChips = Boolean(
    host ||
      service ||
      hasCustomTimeRange ||
      activeState ||
      activeStateType ||
      (effectiveTab === 'audit' && (actor || action)),
  );

  const exportRows: readonly HistoryRow[] =
    effectiveTab === 'audit'
      ? visibleAuditEntries
      : effectiveTab === 'notification'
        ? notificationEntries
        : stateEntries;

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('History & Audit')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('State transitions, Reactionner alert deliveries, and operator audit logs.')}
          </p>
        </div>
        <TabBar
          label={t('History log category')}
          idPrefix="history"
          activeId={effectiveTab}
          onChange={handleTabChange}
          tabs={visibleTabs.map((id) => ({ id, label: historyTabLabel(id) }))}
        />
      </div>

      <div className="space-y-3 rounded-xl border border-slate-200 bg-white p-3 dark:border-slate-800 dark:bg-slate-900/70">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <div
              role="group"
              aria-label={t('History time range')}
              className="inline-flex flex-wrap gap-0.5 rounded-lg border border-slate-300 bg-slate-50 p-0.5 dark:border-slate-700 dark:bg-slate-950"
            >
              {HISTORY_RANGE_PRESETS.map((preset) => {
                const pressed = activeRangePreset === preset;
                return (
                  <button
                    key={preset || 'all'}
                    type="button"
                    aria-pressed={pressed}
                    onClick={() => setFilters({ from: preset, to: '' })}
                    className={`rounded-md px-2.5 py-1 font-mono text-xs font-medium transition-colors ${
                      pressed
                        ? 'bg-sky-700 text-white'
                        : 'text-slate-700 hover:bg-slate-200 dark:text-slate-300 dark:hover:bg-slate-800'
                    }`}
                  >
                    {rangePresetLabel(preset)}
                  </button>
                );
              })}
            </div>

            {effectiveTab !== 'audit' && (
              <select
                aria-label={t('Filter history by state')}
                value={state}
                onChange={(e) => {
                  if (isHistoryStateFilter(e.target.value)) {
                    setFilter('state', e.target.value);
                  }
                }}
                className="h-8 rounded-lg border border-slate-300 bg-slate-50 px-2.5 text-xs focus:border-sky-500 focus:outline-none dark:border-slate-700 dark:bg-slate-950"
              >
                <option value="">{t('All states')}</option>
                <option value="CRITICAL">CRITICAL</option>
                <option value="WARNING">WARNING</option>
                <option value="DOWN">DOWN</option>
                <option value="UNREACHABLE">UNREACHABLE</option>
                <option value="UNKNOWN">UNKNOWN</option>
                <option value="OK">OK</option>
                <option value="UP">UP</option>
              </select>
            )}

            {effectiveTab === 'state' && (
              <SegmentedControl<HistoryStateTypeFilter>
                label={t('Filter history by state type')}
                value={stateType}
                onChange={(next) => setFilter('stateType', next)}
                segments={[
                  { value: '', label: t('All') },
                  { value: 'HARD', label: 'HARD' },
                  { value: 'SOFT', label: 'SOFT' },
                ]}
              />
            )}

            {effectiveTab === 'audit' && (
              <div className="flex flex-wrap items-center gap-2">
                <input
                  type="search"
                  aria-label={t('Filter audit log by actor')}
                  value={actor}
                  onChange={(e) => setFilter('actor', e.target.value)}
                  placeholder={t('Actor…')}
                  className="h-8 w-36 rounded-lg border border-slate-300 bg-slate-50 px-2.5 font-mono text-xs placeholder:font-sans focus:border-sky-500 focus:outline-none dark:border-slate-700 dark:bg-slate-950"
                />
                <input
                  type="search"
                  aria-label={t('Filter audit log by action')}
                  value={action}
                  onChange={(e) => setFilter('action', e.target.value)}
                  placeholder={t('Action…')}
                  className="h-8 w-44 rounded-lg border border-slate-300 bg-slate-50 px-2.5 font-mono text-xs placeholder:font-sans focus:border-sky-500 focus:outline-none dark:border-slate-700 dark:bg-slate-950"
                />
                <span className="text-[11px] text-slate-500 dark:text-slate-400">
                  {t('Filters current page only')}
                </span>
              </div>
            )}
          </div>

          <div className="flex items-center gap-2 text-xs font-mono text-slate-600 dark:text-slate-400">
            <span>
              {hasAuditPageFilters
                ? t('Page {page} · {shown} of {total} rows', {
                    page: pageIndex + 1,
                    shown: visibleAuditEntries.length,
                    total: auditEntries.length,
                  })
                : t('Page {page} · {count} rows', { page: pageIndex + 1, count: visibleRowCount })}
            </span>
            <button
              type="button"
              disabled={exportRows.length === 0}
              onClick={() => {
                const csv = buildHistoryCsv(effectiveTab, exportRows);
                downloadCsvFile(`fushinban-history-${effectiveTab}.csv`, csv);
              }}
              className="inline-flex h-8 items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 font-sans font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
            >
              <Download className="h-3.5 w-3.5" aria-hidden="true" /> {t('Export CSV')}
            </button>
            <button
              type="button"
              disabled={pageIndex === 0 || isFetching}
              onClick={() => goToPage(cursorStack, Math.max(0, pageIndex - 1))}
              aria-label={t('Previous history page')}
              className="inline-flex h-8 items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 font-sans font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
            >
              <ChevronLeft className="h-3.5 w-3.5" aria-hidden="true" /> {t('Previous')}
            </button>
            <button
              type="button"
              disabled={!hasNext || isFetching}
              onClick={handleNextPage}
              aria-label={t('Next history page')}
              className="inline-flex h-8 items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 font-sans font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
            >
              {t('Next')} <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
            </button>
          </div>
        </div>

        <input
          aria-label={t('Search history and audit logs')}
          value={q}
          onChange={(e) => handleQueryChange(e.target.value)}
          placeholder={t('Search host, actor, action, output…')}
          className="h-8 w-full max-w-md rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 text-xs focus:border-sky-500 focus:outline-none"
        />
      </div>

      {hasActiveChips && (
        <div className="flex flex-wrap items-center gap-2 text-xs">
          {host && (
            <span className="inline-flex items-center gap-1 rounded-full border border-sky-500/35 bg-sky-500/10 px-2.5 py-0.5 font-mono text-[11px] text-sky-800 dark:text-sky-300">
              {t('host:')} {host}
              <button
                type="button"
                aria-label={t('Clear host filter')}
                onClick={() => setFilter('host', '')}
                className="rounded-full p-0.5 hover:bg-sky-500/20"
              >
                <X className="h-3 w-3" aria-hidden="true" />
              </button>
            </span>
          )}
          {service && (
            <span className="inline-flex items-center gap-1 rounded-full border border-sky-500/35 bg-sky-500/10 px-2.5 py-0.5 font-mono text-[11px] text-sky-800 dark:text-sky-300">
              {t('Service:')} {service}
              <button
                type="button"
                aria-label={t('Clear service filter')}
                onClick={() => setFilter('service', '')}
                className="rounded-full p-0.5 hover:bg-sky-500/20"
              >
                <X className="h-3 w-3" aria-hidden="true" />
              </button>
            </span>
          )}
          {activeState && (
            <span className="inline-flex items-center gap-1 rounded-full border border-sky-500/35 bg-sky-500/10 px-2.5 py-0.5 font-mono text-[11px] text-sky-800 dark:text-sky-300">
              {t('State')}: {activeState}
              <button
                type="button"
                aria-label={t('Clear state filter')}
                onClick={() => setFilter('state', '')}
                className="rounded-full p-0.5 hover:bg-sky-500/20"
              >
                <X className="h-3 w-3" aria-hidden="true" />
              </button>
            </span>
          )}
          {activeStateType && (
            <span className="inline-flex items-center gap-1 rounded-full border border-sky-500/35 bg-sky-500/10 px-2.5 py-0.5 font-mono text-[11px] text-sky-800 dark:text-sky-300">
              {activeStateType}
              <button
                type="button"
                aria-label={t('Clear state type filter')}
                onClick={() => setFilter('stateType', '')}
                className="rounded-full p-0.5 hover:bg-sky-500/20"
              >
                <X className="h-3 w-3" aria-hidden="true" />
              </button>
            </span>
          )}
          {effectiveTab === 'audit' && actor && (
            <span className="inline-flex items-center gap-1 rounded-full border border-sky-500/35 bg-sky-500/10 px-2.5 py-0.5 font-mono text-[11px] text-sky-800 dark:text-sky-300">
              {t('Actor')}: {actor}
              <button
                type="button"
                aria-label={t('Clear actor filter')}
                onClick={() => setFilter('actor', '')}
                className="rounded-full p-0.5 hover:bg-sky-500/20"
              >
                <X className="h-3 w-3" aria-hidden="true" />
              </button>
            </span>
          )}
          {effectiveTab === 'audit' && action && (
            <span className="inline-flex items-center gap-1 rounded-full border border-sky-500/35 bg-sky-500/10 px-2.5 py-0.5 font-mono text-[11px] text-sky-800 dark:text-sky-300">
              {t('Action')}: {action}
              <button
                type="button"
                aria-label={t('Clear action filter')}
                onClick={() => setFilter('action', '')}
                className="rounded-full p-0.5 hover:bg-sky-500/20"
              >
                <X className="h-3 w-3" aria-hidden="true" />
              </button>
            </span>
          )}
          {hasCustomTimeRange && (
            <span className="inline-flex items-center gap-1 rounded-full border border-sky-500/35 bg-sky-500/10 px-2.5 py-0.5 font-mono text-[11px] text-sky-800 dark:text-sky-300">
              {from || '…'} → {to || '…'}
              <button
                type="button"
                aria-label={t('Clear custom time range')}
                onClick={() => setFilters({ from: '', to: '' })}
                className="rounded-full p-0.5 hover:bg-sky-500/20"
              >
                <X className="h-3 w-3" aria-hidden="true" />
              </button>
            </span>
          )}
          <button
            type="button"
            onClick={() =>
              setFilters({
                host: '',
                service: '',
                state: '',
                stateType: '',
                actor: '',
                action: '',
                from: '',
                to: '',
              })
            }
            className="text-xs font-medium text-sky-700 hover:underline dark:text-sky-400"
          >
            {t('Clear filters')}
          </button>
        </div>
      )}

      <div {...tabPanelProps('history', effectiveTab)}>
        <QueryStateGuard
          isLoading={isLoading}
          isError={isError}
          error={error}
          hasData={data !== undefined}
          loadingLabel={t('Loading logs…')}
          title={t('Unable to load history & audit logs')}
          onRetry={() => void refetch()}
        >
          <div
            ref={scrollRef}
            data-testid="history-virtual-scroll"
            role="region"
            aria-label={t('History entries')}
            tabIndex={0}
            className="max-h-[70vh] overflow-auto rounded-2xl border border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900/70 md:max-h-none md:h-[calc(100vh-22rem)] md:min-h-[24rem]"
          >
            {visibleRowCount === 0 ? (
              hasAuditPageFilters && auditEntries.length > 0 ? (
                <div
                  data-testid="audit-page-empty-state"
                  className="flex flex-col items-center justify-center gap-2.5 py-12 text-center text-sm text-slate-600 dark:text-slate-400"
                >
                  <p>{t('No matching entries on this page.')}</p>
                  <button
                    type="button"
                    onClick={() => setFilters({ actor: '', action: '' })}
                    className="rounded-lg border border-slate-300 px-3 py-1 text-xs font-medium text-sky-700 hover:bg-slate-100 dark:border-slate-700 dark:text-sky-400 dark:hover:bg-slate-800"
                  >
                    {t('Clear filters')}
                  </button>
                </div>
              ) : (
                <div className="py-12 text-center text-sm text-slate-600 dark:text-slate-400">
                  {t('No entries recorded yet.')}
                </div>
              )
            ) : (
              (() => {
                switch (effectiveTab) {
                  case 'state':
                    return (
                      <DataTable
                        items={stateEntries}
                        rowKey={(e) => e.id}
                        cellPadding="px-4 py-2"
                        className="min-w-[860px] table-fixed text-xs"
                        rowClassName="font-mono"
                        rows={virtualRows}
                        columns={[
                          {
                            label: t('Time'),
                            width: 'w-[17%]',
                            className: 'text-slate-600 dark:text-slate-400 tabular-nums truncate align-top',
                            cell: (e) => <Timestamp value={e.occurred_at} stacked />,
                          },
                          {
                            label: t('Target'),
                            width: 'w-[23%]',
                            card: 'title',
                            className: 'truncate align-top',
                            cell: (e) =>
                              e.host_name ? (
                                <InspectLink
                                  target={inspectObject(e.host_name, e.service_desc)}
                                  className="font-semibold text-sky-700 hover:underline dark:text-sky-400"
                                >
                                  {objectLabel(e.host_name, e.service_desc)}
                                </InspectLink>
                              ) : (
                                objectLabel(e.host_name, e.service_desc)
                              ),
                          },
                          {
                            label: t('State'),
                            width: 'w-[18%]',
                            className: 'align-top',
                            cell: (e) => (
                              <div className="flex gap-1.5">
                                <StateBadge state={e.state} />
                                <StateTypePill stateType={e.state_type} />
                              </div>
                            ),
                          },
                          {
                            label: t('Output'),
                            width: 'w-[42%]',
                            className: 'text-slate-600 dark:text-slate-400 align-top',
                            cell: (e) => {
                              const isExpanded =
                                expandedRow?.tab === 'state' && expandedRow.id === e.id;
                              if (!e.output) return <span>—</span>;
                              return (
                                <div className="min-w-0">
                                  <button
                                    type="button"
                                    aria-expanded={isExpanded}
                                    title={e.output}
                                    onClick={() => toggleExpand(e.id)}
                                    className="flex w-full items-start gap-1.5 text-left hover:text-slate-900 dark:hover:text-slate-100"
                                  >
                                    {isExpanded ? (
                                      <ChevronDown
                                        className="mt-0.5 h-3.5 w-3.5 shrink-0 text-sky-600 dark:text-sky-400"
                                        aria-hidden="true"
                                      />
                                    ) : (
                                      <ChevronRight
                                        className="mt-0.5 h-3.5 w-3.5 shrink-0 text-slate-400"
                                        aria-hidden="true"
                                      />
                                    )}
                                    {isExpanded ? (
                                      <span className="text-[10px] font-sans font-semibold uppercase tracking-wider text-sky-700 dark:text-sky-400">
                                        {t('Attempt {attempt}', { attempt: e.attempt })}
                                      </span>
                                    ) : (
                                      <span className="truncate">{e.output}</span>
                                    )}
                                  </button>
                                  {isExpanded && (
                                    <pre className="mt-1.5 whitespace-pre-wrap break-words rounded-lg border border-slate-200 bg-slate-50 p-2 font-mono text-[11px] text-slate-800 dark:border-slate-700 dark:bg-slate-950/80 dark:text-slate-200">
                                      {e.output}
                                    </pre>
                                  )}
                                </div>
                              );
                            },
                          },
                        ]}
                      />
                    );
                  case 'notification':
                    return (
                      <DataTable
                        items={notificationEntries}
                        rowKey={(e) => e.id}
                        cellPadding="px-4 py-2"
                        className="min-w-[1040px] table-fixed text-xs"
                        rowClassName="font-mono"
                        rows={virtualRows}
                        columns={[
                          {
                            label: t('Time'),
                            width: 'w-[14%]',
                            className: 'text-slate-600 dark:text-slate-400 tabular-nums truncate',
                            cell: (e) => <Timestamp value={e.occurred_at} stacked />,
                          },
                          {
                            label: t('Status'),
                            width: 'w-[10%]',
                            cell: (e) =>
                              e.success ? (
                                <span className="inline-flex rounded-full border border-emerald-500/35 bg-emerald-500/15 px-2 py-0.5 font-sans text-[10px] font-semibold text-emerald-800 dark:text-emerald-300">
                                  {t('Delivered')}
                                </span>
                              ) : (
                                <span className="inline-flex rounded-full border border-rose-500/40 bg-rose-500/15 px-2 py-0.5 font-sans text-[10px] font-semibold text-rose-800 dark:text-rose-300">
                                  {t('Failed')}
                                </span>
                              ),
                          },
                          {
                            label: t('State'),
                            width: 'w-[11%]',
                            cell: (e) => <StateBadge state={e.state} />,
                          },
                          {
                            label: t('Type'),
                            width: 'w-[10%]',
                            className: 'font-semibold truncate',
                            cell: (e) => e.notification_type,
                          },
                          {
                            label: t('Target'),
                            width: 'w-[17%]',
                            card: 'title',
                            className: 'truncate',
                            cell: (e) =>
                              e.host_name ? (
                                <InspectLink
                                  target={inspectObject(e.host_name, e.service_desc)}
                                  className="font-semibold text-sky-700 hover:underline dark:text-sky-400"
                                >
                                  {objectLabel(e.host_name, e.service_desc)}
                                </InspectLink>
                              ) : (
                                objectLabel(e.host_name, e.service_desc)
                              ),
                          },
                          {
                            label: t('Contact'),
                            width: 'w-[11%]',
                            className: 'truncate',
                            cell: (e) => e.contact_name,
                          },
                          {
                            label: t('Command'),
                            width: 'w-[12%]',
                            className: 'truncate text-slate-700 dark:text-slate-300',
                            cell: (e) => (
                              <span title={e.command_name || undefined}>{e.command_name || '—'}</span>
                            ),
                          },
                          {
                            label: t('Result'),
                            width: 'w-[15%]',
                            className: 'text-slate-600 dark:text-slate-400 truncate',
                            cell: (e) => <span title={e.output || undefined}>{e.output || '—'}</span>,
                          },
                        ]}
                      />
                    );
                  case 'audit':
                    return (
                      <DataTable
                        items={visibleAuditEntries}
                        rowKey={(e) => e.id}
                        cellPadding="px-4 py-2"
                        className="min-w-[860px] table-fixed text-xs"
                        rowClassName="font-mono"
                        rows={virtualRows}
                        columns={[
                          {
                            label: t('Time'),
                            width: 'w-[16%]',
                            className: 'text-slate-600 dark:text-slate-400 tabular-nums truncate align-top',
                            cell: (e) => <Timestamp value={e.occurred_at} stacked />,
                          },
                          {
                            label: t('Actor'),
                            width: 'w-[12%]',
                            className: 'font-semibold text-emerald-800 dark:text-emerald-400 truncate align-top',
                            cell: (e) => e.actor,
                          },
                          {
                            label: t('Action'),
                            width: 'w-[17%]',
                            card: 'title',
                            className: 'text-sky-700 dark:text-sky-400 truncate align-top',
                            cell: (e) => e.action,
                          },
                          {
                            label: t('Target'),
                            width: 'w-[20%]',
                            className: 'text-slate-700 dark:text-slate-300 truncate align-top',
                            cell: (e) => e.target,
                          },
                          {
                            label: t('Details'),
                            width: 'w-[35%]',
                            className: 'text-slate-600 dark:text-slate-400 align-top',
                            cell: (e) => {
                              const summary = formatAuditDetailsSummary(e.details);
                              if (summary === '—') return <span>—</span>;
                              const isExpanded =
                                expandedRow?.tab === 'audit' && expandedRow.id === e.id;
                              const fields = isExpanded ? extractAuditDetailFields(e.details) : [];
                              const pretty = isExpanded ? formatAuditDetailsPretty(e.details) : '';
                              return (
                                <div className="min-w-0">
                                  <button
                                    type="button"
                                    aria-expanded={isExpanded}
                                    title={summary}
                                    onClick={() => toggleExpand(e.id)}
                                    className="flex w-full items-start gap-1.5 text-left hover:text-slate-900 dark:hover:text-slate-100"
                                  >
                                    {isExpanded ? (
                                      <ChevronDown
                                        className="mt-0.5 h-3.5 w-3.5 shrink-0 text-sky-600 dark:text-sky-400"
                                        aria-hidden="true"
                                      />
                                    ) : (
                                      <ChevronRight
                                        className="mt-0.5 h-3.5 w-3.5 shrink-0 text-slate-400"
                                        aria-hidden="true"
                                      />
                                    )}
                                    <span className="truncate">{summary}</span>
                                  </button>
                                  {isExpanded && (
                                    <div className="mt-2 space-y-2 rounded-lg border border-slate-200 bg-slate-50 p-2.5 text-[11px] dark:border-slate-700 dark:bg-slate-950/80">
                                      {fields.length > 0 && (
                                        <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1">
                                          {fields.map((field) => (
                                            <div key={field.key} className="contents">
                                              <dt className="font-semibold text-sky-700 dark:text-sky-400">
                                                {field.key}
                                              </dt>
                                              <dd className="break-all text-slate-800 dark:text-slate-200">
                                                {field.value}
                                              </dd>
                                            </div>
                                          ))}
                                        </dl>
                                      )}
                                      {pretty && (
                                        <pre className="max-h-48 overflow-auto rounded bg-slate-900 p-2 font-mono text-[10px] text-emerald-300">
                                          {pretty}
                                        </pre>
                                      )}
                                    </div>
                                  )}
                                </div>
                              );
                            },
                          },
                        ]}
                      />
                    );
                  default:
                    return assertNever(effectiveTab, 'HistoryPage table');
                }
              })()
            )}
          </div>
        </QueryStateGuard>
      </div>
    </div>
  );
};
