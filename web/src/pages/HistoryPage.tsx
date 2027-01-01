// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { ChevronLeft, ChevronRight, Download } from 'lucide-react';
import { api } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import type { AuditEntry, AuthUser, NotificationLogEntry, StateHistoryEntry } from '../api/types';
import { StateBadge, StateTypePill } from '../components/StateBadge';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { Timestamp } from '../components/Timestamp';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { useVirtualList } from '../hooks/useVirtualList';
import { assertNever } from '../utils/assertNever';
import { buildHistoryCsv, downloadCsvFile } from '../utils/bulkActions';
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

interface HistoryCursorEntry {
  cursor: string;
  offset: number;
}

const INITIAL_STACK: HistoryCursorEntry[] = [{ cursor: '', offset: 0 }];

/** The pages gone through, which only make sense for the log and the search they were read with. */
interface HistoryPaging {
  tab: HistoryTab;
  q: string;
  stack: HistoryCursorEntry[];
  pageIndex: number;
}

function formatAuditDetails(details: AuditEntry['details']): string {
  if (details === undefined || details === null) return '—';
  if (typeof details === 'string') return details.trim() || '—';
  if (typeof details === 'number' || typeof details === 'boolean') return String(details);
  if (Array.isArray(details)) return details.length > 0 ? JSON.stringify(details) : '—';
  const keys = Object.keys(details);
  return keys.length > 0 ? JSON.stringify(details) : '—';
}

const HISTORY_URL_SCHEMA = {
  tab: { kind: 'enum', values: ['state', 'notification', 'audit'], defaultValue: 'state' },
  q: { kind: 'string' },
} as const satisfies UrlFilterSchema;

export const HistoryPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const isAdmin = user.role === 'admin';
  const { filters, setFilter } = useUrlSyncedFilters(HISTORY_URL_SCHEMA);
  const { tab, q } = filters;
  const effectiveTab = !isAdmin && tab === 'audit' ? 'state' : tab;
  const visibleTabs = isAdmin
    ? (['state', 'notification', 'audit'] as const)
    : (['state', 'notification'] as const);
  const debouncedQ = useDebouncedValue(q, 250);
  const [paging, setPaging] = useState<HistoryPaging>({
    tab: effectiveTab,
    q: debouncedQ,
    stack: INITIAL_STACK,
    pageIndex: 0,
  });
  const refetchInterval = useFallbackRefetchInterval(15_000, 30_000);

  // A cursor of another log or another search is never sent, whatever changed them: a click, typing
  // once it is debounced, or the Back button.
  const pagingApplies = paging.tab === effectiveTab && paging.q === debouncedQ;
  const cursorStack = pagingApplies ? paging.stack : INITIAL_STACK;
  const pageIndex = pagingApplies ? paging.pageIndex : 0;
  const goToPage = (stack: HistoryCursorEntry[], index: number) =>
    setPaging({ tab: effectiveTab, q: debouncedQ, stack, pageIndex: index });

  const handleTabChange = (nextTab: HistoryTab) => {
    goToPage(INITIAL_STACK, 0);
    setFilter('tab', nextTab, { replace: false });
  };

  const handleQueryChange = (value: string) => {
    setFilter('q', value);
  };

  const currentEntry = cursorStack[pageIndex] ?? { cursor: '', offset: 0 };

  const { data, isLoading, isError, error, isFetching, refetch } = useQuery({
    queryKey: [
      ...queryKeys.history,
      effectiveTab,
      debouncedQ,
      PAGE_SIZE,
      currentEntry.cursor,
      currentEntry.offset,
    ],
    queryFn: () =>
      api.historyPage(effectiveTab, debouncedQ, PAGE_SIZE, {
        cursor: currentEntry.cursor || undefined,
        offset: currentEntry.cursor ? undefined : currentEntry.offset,
      }),
    enabled: effectiveTab !== 'audit' || isAdmin,
    refetchInterval,
  });

  const rows = data?.items ?? [];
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

  const { scrollRef, virtualizer, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: rows.length,
    estimateSize: 46,
    overscan: 8,
  });

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('History & Audit')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('State transitions, Reactionner alert deliveries, and operator audit logs.')}
          </p>
        </div>
        <div
          role="tablist"
          aria-label={t('History log category')}
          className="flex flex-wrap rounded-lg border border-slate-300 dark:border-slate-700 p-0.5 text-xs"
        >
          {visibleTabs.map((tab) => (
            <button
              key={tab}
              type="button"
              role="tab"
              aria-selected={effectiveTab === tab}
              onClick={() => handleTabChange(tab)}
              className={`rounded-md px-3 py-1.5 font-medium capitalize ${
                effectiveTab === tab ? 'bg-sky-700 text-white' : 'text-slate-600 dark:text-slate-400'
              }`}
            >
              {historyTabLabel(tab)}
            </button>
          ))}
        </div>
      </div>

      <div className="flex flex-wrap items-center justify-between gap-3">
        <input
          aria-label={t('Search history and audit logs')}
          value={q}
          onChange={(e) => handleQueryChange(e.target.value)}
          placeholder={t('Search host, actor, action, output…')}
          className="w-full max-w-md rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
        />

        <div className="flex items-center gap-2 text-xs font-mono text-slate-600 dark:text-slate-400">
          <span>
            {t('Page {page} · {count} rows', { page: pageIndex + 1, count: rows.length })}
          </span>
          <button
            type="button"
            disabled={rows.length === 0}
            onClick={() => {
              const csv = buildHistoryCsv(effectiveTab, rows);
              downloadCsvFile(`fushinban-history-${effectiveTab}.csv`, csv);
            }}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 font-sans font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
          >
            <Download className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Export CSV')}
          </button>
          <button
            type="button"
            disabled={pageIndex === 0 || isFetching}
            onClick={() => goToPage(cursorStack, Math.max(0, pageIndex - 1))}
            aria-label={t('Previous history page')}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 font-sans font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
          >
            <ChevronLeft className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Previous')}
          </button>
          <button
            type="button"
            disabled={!hasNext || isFetching}
            onClick={handleNextPage}
            aria-label={t('Next history page')}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 font-sans font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
          >
            {t('Next')}{' '}<ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
          </button>
        </div>
      </div>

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
          className="max-h-[620px] overflow-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70"
        >
          {rows.length === 0 ? (
            <div className="py-12 text-center text-sm text-slate-600 dark:text-slate-400">{t('No entries recorded yet.')}</div>
          ) : (() => {
            switch (effectiveTab) {
              case 'state':
                return (
                  <table className="card-table w-full min-w-[860px] table-fixed text-left text-xs">
                    <colgroup>
                      <col className="w-[18%]" />
                      <col className="w-[24%]" />
                      <col className="w-[18%]" />
                      <col className="w-[40%]" />
                    </colgroup>
                    <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
                      <tr>
                        <th className="px-4 py-2.5">{t('Time')}</th>
                        <th className="px-4 py-2.5">{t('Target')}</th>
                        <th className="px-4 py-2.5">{t('State')}</th>
                        <th className="px-4 py-2.5">{t('Output')}</th>
                      </tr>
                    </thead>
                    <tbody className="font-mono">
                      {paddingTop > 0 && (
                        <tr aria-hidden="true">
                          <td colSpan={4} style={{ height: `${paddingTop}px`, padding: 0 }} />
                        </tr>
                      )}
                      {virtualItems.map((vItem) => {
                        const e = rows[vItem.index];
                        if (!isStateHistoryEntry(e)) return null;
                        return (
                          <tr
                            key={e.id}
                            ref={virtualizer.measureElement}
                            data-index={vItem.index}
                            className="border-b border-slate-200 dark:border-slate-800/70"
                          >
                            <td data-label={t('Time')} className="px-4 py-2 text-slate-600 dark:text-slate-400 tabular-nums truncate">
                              <Timestamp value={e.occurred_at} stacked />
                            </td>
                            <td data-card="title" className="px-4 py-2 font-semibold text-sky-700 dark:text-sky-400 truncate">
                              {e.host_name}
                              {e.service_desc ? ` / ${e.service_desc}` : ''}
                            </td>
                            <td data-label={t('State')} className="px-4 py-2">
                              <div className="flex gap-1.5">
                                <StateBadge state={e.state} />
                                <StateTypePill stateType={e.state_type} />
                              </div>
                            </td>
                            <td data-label={t('Output')} className="px-4 py-2 text-slate-600 dark:text-slate-400 truncate">{e.output}</td>
                          </tr>
                        );
                      })}
                      {paddingBottom > 0 && (
                        <tr aria-hidden="true">
                          <td colSpan={4} style={{ height: `${paddingBottom}px`, padding: 0 }} />
                        </tr>
                      )}
                    </tbody>
                  </table>
                );
              case 'notification':
                return (
                  <table className="card-table w-full min-w-[860px] table-fixed text-left text-xs">
                    <colgroup>
                      <col className="w-[18%]" />
                      <col className="w-[14%]" />
                      <col className="w-[24%]" />
                      <col className="w-[16%]" />
                      <col className="w-[28%]" />
                    </colgroup>
                    <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
                      <tr>
                        <th className="px-4 py-2.5">{t('Time')}</th>
                        <th className="px-4 py-2.5">{t('Type')}</th>
                        <th className="px-4 py-2.5">{t('Target')}</th>
                        <th className="px-4 py-2.5">{t('Contact')}</th>
                        <th className="px-4 py-2.5">{t('Result')}</th>
                      </tr>
                    </thead>
                    <tbody className="font-mono">
                      {paddingTop > 0 && (
                        <tr aria-hidden="true">
                          <td colSpan={5} style={{ height: `${paddingTop}px`, padding: 0 }} />
                        </tr>
                      )}
                      {virtualItems.map((vItem) => {
                        const e = rows[vItem.index];
                        if (!isNotificationLogEntry(e)) return null;
                        return (
                          <tr
                            key={e.id}
                            ref={virtualizer.measureElement}
                            data-index={vItem.index}
                            className="border-b border-slate-200 dark:border-slate-800/70"
                          >
                            <td data-label={t('Time')} className="px-4 py-2 text-slate-600 dark:text-slate-400 tabular-nums truncate">
                              <Timestamp value={e.occurred_at} stacked />
                            </td>
                            <td data-label={t('Type')} className="px-4 py-2 font-semibold truncate">{e.notification_type}</td>
                            <td data-card="title" className="px-4 py-2 text-sky-700 dark:text-sky-400 truncate">
                              {e.host_name}
                              {e.service_desc ? ` / ${e.service_desc}` : ''}
                            </td>
                            <td data-label={t('Contact')} className="px-4 py-2 truncate">{e.contact_name}</td>
                            <td data-label={t('Result')} className="px-4 py-2 text-slate-600 dark:text-slate-400 truncate">{e.output}</td>
                          </tr>
                        );
                      })}
                      {paddingBottom > 0 && (
                        <tr aria-hidden="true">
                          <td colSpan={5} style={{ height: `${paddingBottom}px`, padding: 0 }} />
                        </tr>
                      )}
                    </tbody>
                  </table>
                );
              case 'audit':
                return (
                  <table className="card-table w-full min-w-[860px] table-fixed text-left text-xs">
                    <colgroup>
                      <col className="w-[17%]" />
                      <col className="w-[13%]" />
                      <col className="w-[18%]" />
                      <col className="w-[22%]" />
                      <col className="w-[30%]" />
                    </colgroup>
                    <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
                      <tr>
                        <th className="px-4 py-2.5">{t('Time')}</th>
                        <th className="px-4 py-2.5">{t('Actor')}</th>
                        <th className="px-4 py-2.5">{t('Action')}</th>
                        <th className="px-4 py-2.5">{t('Target')}</th>
                        <th className="px-4 py-2.5">{t('Details')}</th>
                      </tr>
                    </thead>
                    <tbody className="font-mono">
                      {paddingTop > 0 && (
                        <tr aria-hidden="true">
                          <td colSpan={5} style={{ height: `${paddingTop}px`, padding: 0 }} />
                        </tr>
                      )}
                      {virtualItems.map((vItem) => {
                        const e = rows[vItem.index];
                        if (!isAuditEntry(e)) return null;
                        const detailsText = formatAuditDetails(e.details);
                        return (
                          <tr
                            key={e.id}
                            ref={virtualizer.measureElement}
                            data-index={vItem.index}
                            className="border-b border-slate-200 dark:border-slate-800/70"
                          >
                            <td data-label={t('Time')} className="px-4 py-2 text-slate-600 dark:text-slate-400 tabular-nums truncate">
                              <Timestamp value={e.occurred_at} stacked />
                            </td>
                            <td data-label={t('Actor')} className="px-4 py-2 font-semibold text-emerald-800 dark:text-emerald-400 truncate">
                              {e.actor}
                            </td>
                            <td data-card="title" className="px-4 py-2 text-sky-700 dark:text-sky-400 truncate">{e.action}</td>
                            <td data-label={t('Target')} className="px-4 py-2 text-slate-700 dark:text-slate-300 truncate">{e.target}</td>
                            <td data-label={t('Details')}
                              title={detailsText !== '—' ? detailsText : undefined}
                              className="px-4 py-2 text-slate-600 dark:text-slate-400 truncate"
                            >
                              {detailsText}
                            </td>
                          </tr>
                        );
                      })}
                      {paddingBottom > 0 && (
                        <tr aria-hidden="true">
                          <td colSpan={5} style={{ height: `${paddingBottom}px`, padding: 0 }} />
                        </tr>
                      )}
                    </tbody>
                  </table>
                );
              default:
                return assertNever(effectiveTab, 'HistoryPage table');
            }
          })()}
        </div>
      </QueryStateGuard>
    </div>
  );
};
