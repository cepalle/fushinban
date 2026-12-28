// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useState } from 'react';
import { Play } from 'lucide-react';
import { api } from '../api/client';
import type { LivestatusResult } from '../api/types';

const presets = [
  { label: 'Root Problem Hosts', query: 'GET hosts\nColumns: name state_name effective_business_impact realm output\nFilter: is_problem = 1' },
  { label: 'Critical / Warning Services', query: 'GET services\nColumns: host_name description state_name effective_business_impact output\nFilter: state != 0' },
  { label: 'BP Rule Services', query: 'GET services\nColumns: host_name description state_name bp_rule output\nFilter: bp_rule != ' },
  { label: 'Stats by Service State', query: 'GET services\nStats: state = 0\nStats: state = 1\nStats: state = 2' },
  { label: 'Cluster Status', query: 'GET status' },
];

export const LivestatusPage: React.FC = () => {
  const [query, setQuery] = useState(presets[0].query);
  const [result, setResult] = useState<LivestatusResult | null>(null);
  const [error, setError] = useState('');
  const [showJSON, setShowJSON] = useState(false);

  const run = async (q = query) => {
    setError('');
    try {
      setResult(await api.livestatus(q));
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Query failed');
      setResult(null);
    }
  };

  return (
    <div className="space-y-5">
      <div>
        <h1 className="text-2xl font-bold tracking-tight">Livestatus Query Console</h1>
        <p className="text-sm text-slate-500 dark:text-slate-400">Run live Nagios/Shinken Livestatus queries against the cluster state store.</p>
      </div>

      <div className="flex flex-wrap gap-2">
        {presets.map((p) => (
          <button
            key={p.label}
            onClick={() => { setQuery(p.query); void run(p.query); }}
            className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-1.5 text-xs font-medium hover:border-sky-500"
          >
            {p.label}
          </button>
        ))}
      </div>

      <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-3">
        <textarea
          rows={5}
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          className="w-full rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-sky-300 focus:border-sky-500 focus:outline-none"
        />
        <div className="flex items-center justify-between">
          <button onClick={() => void run()} className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-500">
            <Play className="h-3.5 w-3.5" /> Execute Query
          </button>
          {result && (
            <div className="flex items-center gap-3 font-mono text-xs text-slate-400 tabular-nums">
              <span>{result.count} row(s) in {result.duration_ms.toFixed(2)}ms</span>
              <button onClick={() => setShowJSON((v) => !v)} className="text-sky-400 hover:underline">
                {showJSON ? 'Table view' : 'JSON view'}
              </button>
            </div>
          )}
        </div>
      </div>

      {error && <div className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 font-mono text-xs text-rose-300">{error}</div>}

      {result && (showJSON ? (
        <pre className="overflow-x-auto rounded-2xl border border-slate-800 bg-slate-950 p-4 font-mono text-xs text-emerald-300">
          {JSON.stringify(result, null, 2)}
        </pre>
      ) : (
        <div className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
          <table className="w-full text-left text-xs font-mono">
            <thead className="border-b border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
              <tr>{result.columns.map((c) => <th key={c} className="px-4 py-2.5">{c}</th>)}</tr>
            </thead>
            <tbody className="divide-y divide-slate-800/70">
              {result.rows.map((row, ri) => (
                <tr key={ri} className="hover:bg-slate-800/40">
                  {row.map((cell, ci) => <td key={ci} className="px-4 py-2 text-slate-300">{cell === null || cell === undefined ? '—' : String(cell)}</td>)}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ))}
    </div>
  );
};
