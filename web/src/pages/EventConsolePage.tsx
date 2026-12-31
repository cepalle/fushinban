// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Check, Inbox, RefreshCw, Search } from 'lucide-react';
import { api } from '../api/client';
import { enterpriseApi, type ConsoleEvent } from '../api/enterprise';
import { useFallbackRefetchInterval } from '../api/sse';
import type { AuthUser } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { StateBadge } from '../components/StateBadge';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';

export const EventConsolePage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [dateFormat] = useDateFormat();
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const [kind, setKind] = useState('');
  const [stateFilter, setStateFilter] = useState('');
  const [q, setQ] = useState('');
  const [unhandledOnly, setUnhandledOnly] = useState(false);
  const [selected, setSelected] = useState<Record<string, boolean>>({});
  const [ackComment, setAckComment] = useState('Acknowledged from Event Console');
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const refetchInterval = useFallbackRefetchInterval(10_000);
  const query = useQuery({
    queryKey: ['event-console', kind, stateFilter, q, unhandledOnly],
    queryFn: () =>
      enterpriseApi.events({
        kind: kind || undefined,
        state: stateFilter || undefined,
        q: q.trim() || undefined,
        unhandled: unhandledOnly || undefined,
        limit: 150,
      }),
    refetchInterval,
  });

  const events = query.data?.events ?? [];
  const selectedProblems = events.filter((ev) => ev.kind === 'problem' && selected[ev.id]);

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
            Unified event tray combining root problems, state transitions, and notifications with bulk acknowledgement.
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
        <div className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wide text-slate-500">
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
                events.map((ev) => (
                  <tr key={ev.id} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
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
                      <span className="rounded border border-slate-300 dark:border-slate-700 px-1.5 py-0.5">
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
                ))
              )}
            </tbody>
          </table>
        </div>
      </QueryStateGuard>
    </div>
  );
};
