// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import type { AuditEntry, NotificationLogEntry, StateHistoryEntry } from '../api/types';
import { StateBadge, StateTypePill } from '../components/StateBadge';

export const HistoryPage: React.FC = () => {
  const [tab, setTab] = useState<'state' | 'notification' | 'audit'>('state');
  const [q, setQ] = useState('');

  const { data = [], isLoading } = useQuery({
    queryKey: ['history', tab, q],
    queryFn: () => api.history(tab, q),
    refetchInterval: 5000,
  });

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">History & Audit</h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">State transitions, Reactionner alert deliveries, and operator audit logs.</p>
        </div>
        <div className="flex rounded-lg border border-slate-300 dark:border-slate-700 p-0.5 text-xs">
          {(['state', 'notification', 'audit'] as const).map((t) => (
            <button key={t} onClick={() => setTab(t)} className={`rounded-md px-3 py-1.5 font-medium capitalize ${tab === t ? 'bg-sky-600 text-white' : 'text-slate-400'}`}>
              {t === 'state' ? 'State Alerts' : t === 'notification' ? 'Notifications' : 'Audit Log'}
            </button>
          ))}
        </div>
      </div>

      <input
        value={q}
        onChange={(e) => setQ(e.target.value)}
        placeholder="Search host, actor, action, output…"
        className="w-full max-w-md rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 text-sm"
      />

      <div className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
        {isLoading ? (
          <div className="py-12 text-center text-sm text-slate-400">Loading logs…</div>
        ) : data.length === 0 ? (
          <div className="py-12 text-center text-sm text-slate-500">No entries recorded yet.</div>
        ) : tab === 'state' ? (
          <table className="w-full text-left text-xs">
            <thead className="border-b border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
              <tr><th className="px-4 py-2.5">Time</th><th className="px-4 py-2.5">Target</th><th className="px-4 py-2.5">State</th><th className="px-4 py-2.5">Output</th></tr>
            </thead>
            <tbody className="divide-y divide-slate-800/70 font-mono">
              {(data as StateHistoryEntry[]).map((e) => (
                <tr key={e.id}>
                  <td className="px-4 py-2 text-slate-500 tabular-nums">{new Date(e.occurred_at).toLocaleString()}</td>
                  <td className="px-4 py-2 font-semibold text-sky-400">{e.host_name}{e.service_desc ? ` / ${e.service_desc}` : ''}</td>
                  <td className="px-4 py-2"><div className="flex gap-1.5"><StateBadge state={e.state} /><StateTypePill stateType={e.state_type} /></div></td>
                  <td className="px-4 py-2 text-slate-400">{e.output}</td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : tab === 'notification' ? (
          <table className="w-full text-left text-xs">
            <thead className="border-b border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
              <tr><th className="px-4 py-2.5">Time</th><th className="px-4 py-2.5">Type</th><th className="px-4 py-2.5">Target</th><th className="px-4 py-2.5">Contact</th><th className="px-4 py-2.5">Result</th></tr>
            </thead>
            <tbody className="divide-y divide-slate-800/70 font-mono">
              {(data as NotificationLogEntry[]).map((e) => (
                <tr key={e.id}>
                  <td className="px-4 py-2 text-slate-500 tabular-nums">{new Date(e.occurred_at).toLocaleString()}</td>
                  <td className="px-4 py-2 font-semibold">{e.notification_type}</td>
                  <td className="px-4 py-2 text-sky-400">{e.host_name}{e.service_desc ? ` / ${e.service_desc}` : ''}</td>
                  <td className="px-4 py-2">{e.contact_name}</td>
                  <td className="px-4 py-2 text-slate-400">{e.output}</td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : (
          <table className="w-full text-left text-xs">
            <thead className="border-b border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
              <tr><th className="px-4 py-2.5">Time</th><th className="px-4 py-2.5">Actor</th><th className="px-4 py-2.5">Action</th><th className="px-4 py-2.5">Target</th></tr>
            </thead>
            <tbody className="divide-y divide-slate-800/70 font-mono">
              {(data as AuditEntry[]).map((e) => (
                <tr key={e.id}>
                  <td className="px-4 py-2 text-slate-500 tabular-nums">{new Date(e.occurred_at).toLocaleString()}</td>
                  <td className="px-4 py-2 font-semibold text-emerald-400">{e.actor}</td>
                  <td className="px-4 py-2 text-sky-400">{e.action}</td>
                  <td className="px-4 py-2 text-slate-300">{e.target}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
};
