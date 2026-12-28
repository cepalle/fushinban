// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { ChevronLeft, ChevronRight } from 'lucide-react';
import { api } from '../api/client';
import { useFallbackRefetchInterval } from '../api/sse';
import type { AuditEntry, NotificationLogEntry, StateHistoryEntry } from '../api/types';
import { StateBadge, StateTypePill } from '../components/StateBadge';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useVirtualList } from '../hooks/useVirtualList';

const PAGE_SIZE = 100;

export const HistoryPage: React.FC = () => {
  const [tab, setTab] = useState<'state' | 'notification' | 'audit'>('state');
  const [q, setQ] = useState('');
  const [pageIndex, setPageIndex] = useState(0);
  const debouncedQ = useDebouncedValue(q, 250);
  const refetchInterval = useFallbackRefetchInterval(15_000);

  useEffect(() => {
    setPageIndex(0);
  }, [tab, debouncedQ]);

  const offset = pageIndex * PAGE_SIZE;

  const { data, isLoading, isError, error, isFetching, refetch } = useQuery({
    queryKey: ['history', tab, debouncedQ, PAGE_SIZE, offset],
    queryFn: () => api.history(tab, debouncedQ, PAGE_SIZE, offset),
    refetchInterval,
  });

  const rows = data ?? [];
  const hasNext = rows.length === PAGE_SIZE;

  const { scrollRef, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: rows.length,
    estimateSize: 40,
    overscan: 8,
  });

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">History &amp; Audit</h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">
            State transitions, Reactionner alert deliveries, and operator audit logs.
          </p>
        </div>
        <div
          role="tablist"
          aria-label="History log category"
          className="flex rounded-lg border border-slate-300 dark:border-slate-700 p-0.5 text-xs"
        >
          {(['state', 'notification', 'audit'] as const).map((t) => (
            <button
              key={t}
              type="button"
              role="tab"
              aria-selected={tab === t}
              onClick={() => setTab(t)}
              className={`rounded-md px-3 py-1.5 font-medium capitalize ${
                tab === t ? 'bg-sky-600 text-white' : 'text-slate-500 dark:text-slate-400'
              }`}
            >
              {t === 'state' ? 'State Alerts' : t === 'notification' ? 'Notifications' : 'Audit Log'}
            </button>
          ))}
        </div>
      </div>

      <div className="flex flex-wrap items-center justify-between gap-3">
        <input
          aria-label="Search history and audit logs"
          value={q}
          onChange={(e) => setQ(e.target.value)}
          placeholder="Search host, actor, action, output…"
          className="w-full max-w-md rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
        />

        <div className="flex items-center gap-2 text-xs font-mono text-slate-500">
          <span>
            Page {pageIndex + 1} · {rows.length} rows
          </span>
          <button
            type="button"
            disabled={pageIndex === 0 || isFetching}
            onClick={() => setPageIndex((p) => Math.max(0, p - 1))}
            aria-label="Previous history page"
            className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 font-sans font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
          >
            <ChevronLeft className="h-3.5 w-3.5" /> Prev
          </button>
          <button
            type="button"
            disabled={!hasNext || isFetching}
            onClick={() => setPageIndex((p) => p + 1)}
            aria-label="Next history page"
            className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 font-sans font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
          >
            Next <ChevronRight className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError}
        error={error}
        hasData={data !== undefined}
        loadingLabel="Loading logs…"
        title="Unable to load history & audit logs"
        onRetry={() => void refetch()}
      >
        <div
          ref={scrollRef}
          data-testid="history-virtual-scroll"
          className="max-h-[620px] overflow-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70"
        >
          {rows.length === 0 ? (
            <div className="py-12 text-center text-sm text-slate-500">No entries recorded yet.</div>
          ) : tab === 'state' ? (
            <table className="w-full text-left text-xs">
              <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Time</th>
                  <th className="px-4 py-2.5">Target</th>
                  <th className="px-4 py-2.5">State</th>
                  <th className="px-4 py-2.5">Output</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70 font-mono">
                {paddingTop > 0 && (
                  <tr aria-hidden="true">
                    <td colSpan={4} style={{ height: `${paddingTop}px`, padding: 0 }} />
                  </tr>
                )}
                {virtualItems.map((vItem) => {
                  const e = rows[vItem.index] as StateHistoryEntry | undefined;
                  if (!e) return null;
                  return (
                    <tr key={e.id}>
                      <td className="px-4 py-2 text-slate-500 tabular-nums">
                        {new Date(e.occurred_at).toLocaleString()}
                      </td>
                      <td className="px-4 py-2 font-semibold text-sky-600 dark:text-sky-400">
                        {e.host_name}
                        {e.service_desc ? ` / ${e.service_desc}` : ''}
                      </td>
                      <td className="px-4 py-2">
                        <div className="flex gap-1.5">
                          <StateBadge state={e.state} />
                          <StateTypePill stateType={e.state_type} />
                        </div>
                      </td>
                      <td className="px-4 py-2 text-slate-600 dark:text-slate-400">{e.output}</td>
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
          ) : tab === 'notification' ? (
            <table className="w-full text-left text-xs">
              <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Time</th>
                  <th className="px-4 py-2.5">Type</th>
                  <th className="px-4 py-2.5">Target</th>
                  <th className="px-4 py-2.5">Contact</th>
                  <th className="px-4 py-2.5">Result</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70 font-mono">
                {paddingTop > 0 && (
                  <tr aria-hidden="true">
                    <td colSpan={5} style={{ height: `${paddingTop}px`, padding: 0 }} />
                  </tr>
                )}
                {virtualItems.map((vItem) => {
                  const e = rows[vItem.index] as NotificationLogEntry | undefined;
                  if (!e) return null;
                  return (
                    <tr key={e.id}>
                      <td className="px-4 py-2 text-slate-500 tabular-nums">
                        {new Date(e.occurred_at).toLocaleString()}
                      </td>
                      <td className="px-4 py-2 font-semibold">{e.notification_type}</td>
                      <td className="px-4 py-2 text-sky-600 dark:text-sky-400">
                        {e.host_name}
                        {e.service_desc ? ` / ${e.service_desc}` : ''}
                      </td>
                      <td className="px-4 py-2">{e.contact_name}</td>
                      <td className="px-4 py-2 text-slate-600 dark:text-slate-400">{e.output}</td>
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
          ) : (
            <table className="w-full text-left text-xs">
              <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Time</th>
                  <th className="px-4 py-2.5">Actor</th>
                  <th className="px-4 py-2.5">Action</th>
                  <th className="px-4 py-2.5">Target</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70 font-mono">
                {paddingTop > 0 && (
                  <tr aria-hidden="true">
                    <td colSpan={4} style={{ height: `${paddingTop}px`, padding: 0 }} />
                  </tr>
                )}
                {virtualItems.map((vItem) => {
                  const e = rows[vItem.index] as AuditEntry | undefined;
                  if (!e) return null;
                  return (
                    <tr key={e.id}>
                      <td className="px-4 py-2 text-slate-500 tabular-nums">
                        {new Date(e.occurred_at).toLocaleString()}
                      </td>
                      <td className="px-4 py-2 font-semibold text-emerald-600 dark:text-emerald-400">
                        {e.actor}
                      </td>
                      <td className="px-4 py-2 text-sky-600 dark:text-sky-400">{e.action}</td>
                      <td className="px-4 py-2 text-slate-700 dark:text-slate-300">{e.target}</td>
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
          )}
        </div>
      </QueryStateGuard>
    </div>
  );
};
