// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { ChevronLeft, ChevronRight, Download, X } from 'lucide-react';
import { api } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import type { AuditEntry, AuthUser, NotificationLogEntry, StateHistoryEntry } from '../api/types';
import { StateBadge, StateTypePill } from '../components/StateBadge';
import { QueryStateGuard } from '../components/QueryStateGuard';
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
import { DataTable } from '../components/DataTable';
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
  from: string;
  to: string;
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
  host: { kind: 'string' },
  service: { kind: 'string' },
  from: { kind: 'string' },
  to: { kind: 'string' },
} as const satisfies UrlFilterSchema;

export const HistoryPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const isAdmin = user.role === 'admin';
  const { filters, setFilter, setFilters } = useUrlSyncedFilters(HISTORY_URL_SCHEMA);
  const { tab, q, host, service, from, to } = filters;
  const effectiveTab = !isAdmin && tab === 'audit' ? 'state' : tab;
  const visibleTabs = isAdmin
    ? (['state', 'notification', 'audit'] as const)
    : (['state', 'notification'] as const);
  const debouncedQ = useDebouncedValue(q, 250);
  const [paging, setPaging] = useState<HistoryPaging>({
    tab: effectiveTab,
    q: debouncedQ,
    host,
    service,
    from,
    to,
    stack: INITIAL_STACK,
    pageIndex: 0,
  });
  const refetchInterval = useFallbackRefetchInterval(15_000, 30_000);

  // A cursor of another log or another search is never sent, whatever changed them: a click, typing
  // once it is debounced, or the Back button.
  const pagingApplies =
    paging.tab === effectiveTab &&
    paging.q === debouncedQ &&
    paging.host === host &&
    paging.service === service &&
    paging.from === from &&
    paging.to === to;
  const cursorStack = pagingApplies ? paging.stack : INITIAL_STACK;
  const pageIndex = pagingApplies ? paging.pageIndex : 0;
  const goToPage = (stack: HistoryCursorEntry[], index: number) =>
    setPaging({ tab: effectiveTab, q: debouncedQ, host, service, from, to, stack, pageIndex: index });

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
      host,
      service,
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
        ...(from ? { from } : {}),
        ...(to ? { to } : {}),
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

  const { scrollRef, ...virtualRows } = useVirtualList({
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
        <TabBar
          label={t('History log category')}
          idPrefix="history"
          activeId={effectiveTab}
          onChange={handleTabChange}
          tabs={visibleTabs.map((id) => ({ id, label: historyTabLabel(id) }))}
        />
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

      {(host || service || from || to) && (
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
          {(from || to) && (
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
            onClick={() => setFilters({ host: '', service: '', from: '', to: '' })}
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
          className="max-h-[70vh] overflow-auto rounded-2xl border border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900/70 md:max-h-none md:h-[calc(100vh-20rem)] md:min-h-[24rem]"
        >
          {rows.length === 0 ? (
            <div className="py-12 text-center text-sm text-slate-600 dark:text-slate-400">{t('No entries recorded yet.')}</div>
          ) : (() => {
            switch (effectiveTab) {
              case 'state':
                return (
                  <DataTable
                    items={rows.filter(isStateHistoryEntry)}
                    rowKey={(e) => e.id}
                    cellPadding="px-4 py-2"
                    className="min-w-[860px] table-fixed text-xs"
                    rowClassName="font-mono"
                    rows={virtualRows}
                    columns={[
                      {
                        label: t('Time'),
                        width: 'w-[18%]',
                        className: 'text-slate-600 dark:text-slate-400 tabular-nums truncate',
                        cell: (e) => <Timestamp value={e.occurred_at} stacked />,
                      },
                      {
                        label: t('Target'),
                        width: 'w-[24%]',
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
                        label: t('State'),
                        width: 'w-[18%]',
                        cell: (e) => (
                          <div className="flex gap-1.5">
                            <StateBadge state={e.state} />
                            <StateTypePill stateType={e.state_type} />
                          </div>
                        ),
                      },
                      {
                        label: t('Output'),
                        width: 'w-[40%]',
                        className: 'text-slate-600 dark:text-slate-400 truncate',
                        cell: (e) => e.output,
                      },
                    ]}
                  />
                );
              case 'notification':
                return (
                  <DataTable
                    items={rows.filter(isNotificationLogEntry)}
                    rowKey={(e) => e.id}
                    cellPadding="px-4 py-2"
                    className="min-w-[860px] table-fixed text-xs"
                    rowClassName="font-mono"
                    rows={virtualRows}
                    columns={[
                      {
                        label: t('Time'),
                        width: 'w-[18%]',
                        className: 'text-slate-600 dark:text-slate-400 tabular-nums truncate',
                        cell: (e) => <Timestamp value={e.occurred_at} stacked />,
                      },
                      {
                        label: t('Type'),
                        width: 'w-[14%]',
                        className: 'font-semibold truncate',
                        cell: (e) => e.notification_type,
                      },
                      {
                        label: t('Target'),
                        width: 'w-[24%]',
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
                        width: 'w-[16%]',
                        className: 'truncate',
                        cell: (e) => e.contact_name,
                      },
                      {
                        label: t('Result'),
                        width: 'w-[28%]',
                        className: 'text-slate-600 dark:text-slate-400 truncate',
                        cell: (e) => e.output,
                      },
                    ]}
                  />
                );
              case 'audit':
                return (
                  <DataTable
                    items={rows.filter(isAuditEntry)}
                    rowKey={(e) => e.id}
                    cellPadding="px-4 py-2"
                    className="min-w-[860px] table-fixed text-xs"
                    rowClassName="font-mono"
                    rows={virtualRows}
                    columns={[
                      {
                        label: t('Time'),
                        width: 'w-[17%]',
                        className: 'text-slate-600 dark:text-slate-400 tabular-nums truncate',
                        cell: (e) => <Timestamp value={e.occurred_at} stacked />,
                      },
                      {
                        label: t('Actor'),
                        width: 'w-[13%]',
                        className: 'font-semibold text-emerald-800 dark:text-emerald-400 truncate',
                        cell: (e) => e.actor,
                      },
                      {
                        label: t('Action'),
                        width: 'w-[18%]',
                        card: 'title',
                        className: 'text-sky-700 dark:text-sky-400 truncate',
                        cell: (e) => e.action,
                      },
                      {
                        label: t('Target'),
                        width: 'w-[22%]',
                        className: 'text-slate-700 dark:text-slate-300 truncate',
                        cell: (e) => e.target,
                      },
                      {
                        label: t('Details'),
                        width: 'w-[30%]',
                        className: 'text-slate-600 dark:text-slate-400 truncate',
                        cell: (e) => {
                          const details = formatAuditDetails(e.details);
                          return <span title={details === '—' ? undefined : details}>{details}</span>;
                        },
                      },
                    ]}
                  />
                );
              default:
                return assertNever(effectiveTab, 'HistoryPage table');
            }
          })()}
        </div>
      </QueryStateGuard>
      </div>
    </div>
  );
};
