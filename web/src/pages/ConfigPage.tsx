// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { CheckCircle2, Play, RefreshCw, XCircle } from 'lucide-react';
import { api } from '../api/client';
import type { AuthUser, ValidationResult } from '../api/types';

const sampleCfg = `define timeperiod {
    timeperiod_name 24x7
    monday          00:00-24:00
}

define command {
    command_name check_dummy
    command_line builtin://check_dummy $ARG1$ $ARG2$
}

define host {
    host_name           api-edge-01
    address             10.0.5.10
    check_command       check_dummy!0!OK
    check_period        24x7
    notification_period 24x7
    business_impact     4
}

define service {
    host_name           api-edge-01
    service_description Edge BP
    bp_rule             api-edge-01
    check_period        24x7
    notification_period 24x7
}`;

export const ConfigPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const { data: cfg } = useQuery({ queryKey: ['config'], queryFn: api.configObjects });
  const [text, setText] = useState(sampleCfg);
  const [valResult, setValResult] = useState<ValidationResult | null>(null);
  const [reloadMsg, setReloadMsg] = useState('');
  const [busy, setBusy] = useState(false);

  const runValidate = async () => {
    setBusy(true);
    try {
      setValResult(await api.validateConfig(text));
    } finally {
      setBusy(false);
    }
  };

  const runReload = async () => {
    setReloadMsg('');
    try {
      const res = await api.reloadConfig();
      setReloadMsg(res.message || `Reloaded (${res.config_hash})`);
      void qc.invalidateQueries();
    } catch (err) {
      setReloadMsg(err instanceof Error ? err.message : 'Reload failed');
    }
  };

  const counts = (cfg?.counts as Record<string, number>) ?? {};

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">Config & Validator</h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">Active compiled snapshot, live hot reload, and Nagios/Shinken .cfg validation sandbox.</p>
        </div>
        {user.role === 'admin' && (
          <button onClick={runReload} className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-500">
            <RefreshCw className="h-3.5 w-3.5" /> Hot Reload Arbiter
          </button>
        )}
      </div>

      {reloadMsg && <div className="rounded-xl border border-sky-500/30 bg-sky-500/10 px-4 py-2.5 font-mono text-xs text-sky-300">{reloadMsg}</div>}

      <div className="grid gap-3 sm:grid-cols-3 lg:grid-cols-6">
        {['hosts', 'services', 'commands', 'contacts', 'time_periods', 'realms'].map((k) => (
          <div key={k} className="rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3">
            <div className="text-[10px] font-semibold uppercase tracking-wider text-slate-500">{k.replace('_', ' ')}</div>
            <div className="mt-1 font-mono text-xl font-bold tabular-nums">{counts[k] ?? 0}</div>
          </div>
        ))}
      </div>

      <div className="grid gap-6 xl:grid-cols-2">
        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
          <div className="flex items-center justify-between">
            <h2 className="text-base font-semibold">Nagios/Shinken .cfg Validator Sandbox</h2>
            <button onClick={runValidate} disabled={busy} className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-emerald-500 disabled:opacity-50">
              <Play className="h-3.5 w-3.5" /> Validate
            </button>
          </div>
          <textarea
            rows={16}
            value={text}
            onChange={(e) => setText(e.target.value)}
            className="w-full rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
          />
        </div>

        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
          <h2 className="text-base font-semibold">Validation Output</h2>
          {!valResult ? (
            <div className="py-16 text-center text-sm text-slate-500">Click <strong>Validate</strong> to compile and verify inheritance, parent cycles, and bp_rule syntax.</div>
          ) : (
            <div className="space-y-3">
              <div className={`flex items-center gap-2 rounded-xl border px-4 py-3 text-sm font-semibold ${valResult.valid ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-400' : 'border-rose-500/30 bg-rose-500/10 text-rose-400'}`}>
                {valResult.valid ? <CheckCircle2 className="h-5 w-5" /> : <XCircle className="h-5 w-5" />}
                {valResult.valid ? `Valid configuration · SHA-256 ${valResult.hash}` : `${valResult.errors?.length ?? 0} error(s) found`}
              </div>
              {valResult.errors?.map((e, i) => (
                <div key={i} className="rounded-lg border border-rose-500/30 bg-rose-500/10 px-3 py-2 font-mono text-xs text-rose-300">
                  [{e.object}]{e.line ? ` line ${e.line}` : ''}: {e.message}
                </div>
              ))}
              {valResult.warnings?.map((w, i) => (
                <div key={i} className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 font-mono text-xs text-amber-300">
                  WARNING [{w.object}]: {w.message}
                </div>
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  );
};
