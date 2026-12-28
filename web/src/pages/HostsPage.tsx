// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Search } from 'lucide-react';
import { api } from '../api/client';
import { hostStateName } from '../api/types';
import { BusinessImpactBar, ImpactTag, StateBadge, StateTypePill } from '../components/StateBadge';

export const HostsPage: React.FC = () => {
  const [q, setQ] = useState('');
  const [state, setState] = useState('');
  const [unhandled, setUnhandled] = useState(false);

  const params = new URLSearchParams();
  if (q) params.set('q', q);
  if (state) params.set('state', state);
  if (unhandled) params.set('unhandled', '1');
  params.set('sort', 'impact');

  const { data: hosts = [], isLoading } = useQuery({
    queryKey: ['hosts', params.toString()],
    queryFn: () => api.hosts(params.toString()),
    refetchInterval: 5000,
  });

  return (
    <div className="space-y-5">
      <div>
        <h1 className="text-2xl font-bold tracking-tight">Hosts</h1>
        <p className="text-sm text-slate-500 dark:text-slate-400">Live inventory with parent reachability, realms, and business impact.</p>
      </div>

      <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3">
        <div className="relative flex-1 min-w-[220px]">
          <Search className="absolute left-3 top-2.5 h-4 w-4 text-slate-400" />
          <input
            value={q}
            onChange={(e) => setQ(e.target.value)}
            placeholder="Filter by host, alias, IP, output…"
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent pl-9 pr-3 py-1.5 text-sm focus:border-sky-500 focus:outline-none"
          />
        </div>
        <select
          value={state}
          onChange={(e) => setState(e.target.value)}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 text-sm"
        >
          <option value="">All states</option>
          <option value="UP">UP</option>
          <option value="DOWN">DOWN</option>
          <option value="UNREACHABLE">UNREACHABLE</option>
          <option value="PENDING">PENDING</option>
        </select>
        <label className="flex items-center gap-1.5 text-xs font-medium text-slate-400">
          <input type="checkbox" checked={unhandled} onChange={(e) => setUnhandled(e.target.checked)} /> Unhandled only
        </label>
      </div>

      <div className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
        <table className="w-full text-left text-sm">
          <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
            <tr>
              <th className="px-4 py-3">Host</th>
              <th className="px-4 py-3">State</th>
              <th className="px-4 py-3">Realm</th>
              <th className="px-4 py-3">BI</th>
              <th className="px-4 py-3">Flags</th>
              <th className="px-4 py-3">Output</th>
              <th className="px-4 py-3">Last Check</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
            {isLoading ? (
              <tr><td colSpan={7} className="px-4 py-8 text-center text-slate-400">Loading hosts…</td></tr>
            ) : hosts.length === 0 ? (
              <tr><td colSpan={7} className="px-4 py-8 text-center text-slate-400">No hosts match current filters.</td></tr>
            ) : (
              hosts.map((h) => (
                <tr key={h.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                  <td className="px-4 py-3">
                    <Link to={`/hosts/${encodeURIComponent(h.name)}`} className="font-mono text-xs font-bold text-sky-400 hover:underline">
                      {h.name}
                    </Link>
                    <div className="text-[11px] text-slate-500 font-mono">{h.address}</div>
                  </td>
                  <td className="px-4 py-3">
                    <div className="flex items-center gap-1.5">
                      <StateBadge state={hostStateName(h.state)} />
                      <StateTypePill stateType={h.state_type} />
                    </div>
                  </td>
                  <td className="px-4 py-3 font-mono text-xs text-slate-400">{h.realm}</td>
                  <td className="px-4 py-3"><BusinessImpactBar value={h.effective_business_impact} base={h.business_impact} /></td>
                  <td className="px-4 py-3">
                    <div className="flex flex-wrap gap-1">
                      <ImpactTag isProblem={h.is_problem} isImpact={h.is_impact} />
                      {h.acknowledged && <span className="rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] text-sky-300">ACK</span>}
                      {h.in_downtime && <span className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] text-amber-300">DT</span>}
                      {h.flapping && <span className="rounded bg-orange-500/20 px-1.5 py-0.5 text-[10px] text-orange-300">FLAP</span>}
                    </div>
                  </td>
                  <td className="px-4 py-3 max-w-[300px] truncate font-mono text-xs text-slate-400">{h.output}</td>
                  <td className="px-4 py-3 font-mono text-xs tabular-nums text-slate-500">
                    {h.last_check ? new Date(h.last_check).toLocaleTimeString() : '—'}
                  </td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    </div>
  );
};
