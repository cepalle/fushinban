// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { RefreshCw } from 'lucide-react';
import { api } from '../api/client';
import { invalidateAfterConfigChange, queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { ConfigFileEditor } from '../components/ConfigFileEditor';
import { LegacyConfigImporter } from '../components/LegacyConfigImporter';
import { ValidatorSandbox } from '../components/config/ValidatorSandbox';
import { ObjectBrowser } from '../components/config/ObjectBrowser';
import { QueryStateGuard } from '../components/QueryStateGuard';

export const ConfigPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const { data: cfg, isLoading, isError, error, refetch } = useQuery({
    queryKey: queryKeys.config,
    queryFn: api.configObjects,
  });
  const [reloadMsg, setReloadMsg] = useState('');
  const [reloadError, setReloadError] = useState('');

  const reloadMutation = useMutation({
    mutationFn: api.reloadConfig,
    onSuccess: (res) => {
      setReloadError('');
      setReloadMsg(
        res.message || (res.config_hash ? `Reloaded (${res.config_hash})` : 'Reloaded'),
      );
      void invalidateAfterConfigChange(qc, { includePacks: true, includeRuntime: true });
    },
    onError: (err) => {
      setReloadMsg('');
      setReloadError(err instanceof Error ? err.message : 'Reload failed');
    },
  });

  const counts = cfg?.counts ?? {};

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">Config &amp; Validator</h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">
            Active compiled snapshot, live hot reload, and Nagios/Shinken .cfg validation sandbox.
          </p>
          {cfg?.hash && (
            <div className="mt-1 font-mono text-[11px] text-slate-500 dark:text-slate-400">
              hash={cfg.hash} · source={cfg.source || '—'}
              {cfg.loaded_at ? ` · loaded ${new Date(cfg.loaded_at).toLocaleString()}` : ''}
            </div>
          )}
        </div>
        {user.role === 'admin' && (
          <button
            type="button"
            disabled={reloadMutation.isPending}
            onClick={() => {
              setReloadMsg('');
              setReloadError('');
              reloadMutation.mutate();
            }}
            className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
          >
            <RefreshCw
              className={`h-3.5 w-3.5 ${reloadMutation.isPending ? 'animate-spin' : ''}`}
              aria-hidden="true"
            />
            {reloadMutation.isPending ? 'Reloading…' : 'Hot Reload Arbiter'}
          </button>
        )}
      </div>

      {reloadMsg && (
        <div
          role="status"
          className="rounded-xl border border-sky-500/30 bg-sky-500/10 px-4 py-2.5 font-mono text-xs text-sky-700 dark:text-sky-300"
        >
          {reloadMsg}
        </div>
      )}

      {reloadError && (
        <div
          role="alert"
          className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 font-mono text-xs text-rose-700 dark:text-rose-300"
        >
          {reloadError}
        </div>
      )}

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError}
        error={error}
        hasData={Boolean(cfg)}
        loadingLabel="Loading active configuration snapshot…"
        title="Unable to load compiled configuration snapshot"
        onRetry={() => void refetch()}
      >
        <div className="grid gap-3 sm:grid-cols-3 lg:grid-cols-6">
          {['hosts', 'services', 'commands', 'contacts', 'time_periods', 'realms'].map((k) => (
            <div
              key={k}
              className="rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3"
            >
              <div className="text-[10px] font-semibold uppercase tracking-wider text-slate-500">
                {k.replace('_', ' ')}
              </div>
              <div className="mt-1 font-mono text-xl font-bold tabular-nums">{counts[k] ?? 0}</div>
            </div>
          ))}
        </div>
      </QueryStateGuard>

      <ValidatorSandbox />

      <ConfigFileEditor user={user} />

      <LegacyConfigImporter user={user} />

      <ObjectBrowser cfg={cfg} />
    </div>
  );
};
