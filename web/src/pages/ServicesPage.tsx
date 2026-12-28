// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Search } from 'lucide-react';
import { api } from '../api/client';
import { serviceStateName } from '../api/types';
import { BusinessImpactBar, ImpactTag, StateBadge, StateTypePill } from '../components/StateBadge';

export const ServicesPage: React.FC = () => {
  const [q, setQ] = useState('');
  const [state, setState] = useState('');
  const [bpOnly, setBpOnly] = useState(false);

  const params = new URLSearchParams();
  if (q) params.set('q', q);
  if (state) params.set('state', state);
  if (bpOnly) params.set('bp_only', '1');
  params.set('sort', 'impact');

  const { data: services = [], isLoading } = useQuery({
    queryKey: ['services', params.toString()],
    queryFn: () => api.services(params.toString()),
    refetchInterval: 5000,
  });

  return (
    <div className="space-y-5">
      <div>
        <h1 className="text-2xl font-bold tracking-tight">Services</h1>
        <p className="text-sm text-slate-500 dark:text-slate-400">Active checks, passive checks, and composite Shinken Business Process rules.</p>
      </div>

      <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3">
        <div className="relative flex-1 min-w-[220px]">
          <Search className="absolute left-3 top-2.5 h-4 w-4 text-slate-400" />
          <input
            value={q}
            onChange={(e) => setQ(e.target.value)}
            placeholder="Filter by host, service, output…"
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent pl-9 pr-3 py-1.5 text-sm focus:border-sky-500 focus:outline-none"
          />
        </div>
        <select
          value={state}
          onChange={(e) => setState(e.target.value)}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 text-sm"
        >
          <option value="">All states</option>
          <option value="OK">OK</option>
          <option value="WARNING">WARNING</option>
          <option value="CRITICAL">CRITICAL</option>
          <option value="UNKNOWN">UNKNOWN</option>
        </select>
        <label className="flex items-center gap-1.5 text-xs font-medium text-sky-400">
          <input type="checkbox" checked={bpOnly} onChange={(e) => setBpOnly(e.target.checked)} /> BP Rules only
        </label>
      </div>

      <div className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
        <table className="w-full text-left text-sm">
          <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
            <tr>
              <th className="px-4 py-3">Host / Service</th>
              <th className="px-4 py-3">State</th>
              <th className="px-4 py-3">BI</th>
              <th className="px-4 py-3">Tags</th>
              <th className="px-4 py-3">Output</th>
              <th className="px-4 py-3">Last Check</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
            {isLoading ? (
              <tr><td colSpan={6} className="px-4 py-8 text-center text-slate-400">Loading services…</td></tr>
            ) : services.length === 0 ? (
              <tr><td colSpan={6} className="px-4 py-8 text-center text-slate-400">No services match current filters.</td></tr>
            ) : (
              services.map((s) => (
                <tr key={`${s.host_name}/${s.description}`} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                  <td className="px-4 py-3">
                    <Link to={`/services/${encodeURIComponent(s.host_name)}/${encodeURIComponent(s.description)}`} className="font-mono text-xs font-bold text-sky-400 hover:underline">
                      {s.description}
                    </Link>
                    <div className="font-mono text-[11px] text-slate-500">{s.host_name}</div>
                  </td>
                  <td className="px-4 py-3">
                    <div className="flex items-center gap-1.5">
                      <StateBadge state={serviceStateName(s.state)} />
                      <StateTypePill stateType={s.state_type} />
                    </div>
                  </td>
                  <td className="px-4 py-3"><BusinessImpactBar value={s.effective_business_impact} base={s.business_impact} /></td>
                  <td className="px-4 py-3"><ImpactTag isProblem={s.is_problem} isImpact={s.is_impact} isBP={Boolean(s.bp_rule)} /></td>
                  <td className="px-4 py-3 max-w-[340px] truncate font-mono text-xs text-slate-400">{s.output}</td>
                  <td className="px-4 py-3 font-mono text-xs tabular-nums text-slate-500">
                    {s.last_check ? new Date(s.last_check).toLocaleTimeString() : '—'}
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
