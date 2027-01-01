// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Database, Play, RefreshCw } from 'lucide-react';
import { getErrorMessage } from '../../api/client';
import { enterpriseApi, type SourceSyncOutcome } from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import { QueryStateGuard } from '../QueryStateGuard';
import type { ToastNotice } from '../ToastBanner';

export const ScheduledSourcesPanel: React.FC<{
  onNotice: (notice: ToastNotice | null) => void;
}> = ({ onNotice }) => {
  const qc = useQueryClient();
  const [lastOutcome, setLastOutcome] = useState<SourceSyncOutcome | null>(null);

  const sourcesQuery = useQuery({
    queryKey: queryKeys.collectorSources,
    queryFn: () => enterpriseApi.listSources(),
  });

  const runSourceMutation = useMutation({
    mutationFn: (name: string) => enterpriseApi.runSource(name),
    onSuccess: (outcome) => {
      setLastOutcome(outcome);
      onNotice({
        kind: 'success',
        message: `Synced ${outcome.run.source_name}: +${outcome.run.added_count} added, ~${outcome.run.changed_count} changed, ${outcome.run.missing_count} missing (never auto-deleted).`,
      });
      void qc.invalidateQueries({ queryKey: queryKeys.collectorSources });
      void qc.invalidateQueries({ queryKey: queryKeys.configDrafts });
    },
    onError: (err) => {
      onNotice({ kind: 'error', message: getErrorMessage(err, 'Source run failed') });
    },
  });

  const sources = sourcesQuery.data ?? [];

  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h2 className="inline-flex items-center gap-2 text-base font-semibold">
            <Database className="h-4 w-4 text-sky-500" aria-hidden="true" />
            Scheduled Inventory Sources (<code className="font-mono text-xs">define fushinban_source</code>)
          </h2>
          <p className="text-xs text-slate-600 dark:text-slate-400">
            VMware vSphere, AWS/Azure/GCP/OVH/Scaleway, Kubernetes, CSV/HTTP CMDB, chunked CIDR
            networks, and LDAP/AD inventory. Proposals stage into Change Drafts and never
            auto-delete missing hosts.
          </p>
        </div>
        <button
          type="button"
          onClick={() => void sourcesQuery.refetch()}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
        >
          <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" /> Refresh
        </button>
      </div>

      <QueryStateGuard
        isLoading={sourcesQuery.isLoading}
        isError={sourcesQuery.isError}
        error={sourcesQuery.error}
        hasData={sourcesQuery.data !== undefined}
        loadingLabel="Loading scheduled inventory sources…"
        title="Unable to load scheduled inventory sources"
        onRetry={() => void sourcesQuery.refetch()}
      >
        {sources.length === 0 ? (
          <div className="rounded-xl border border-dashed border-slate-300 dark:border-slate-700 p-4 text-xs text-slate-600 dark:text-slate-400">
            No <code className="font-mono">define fushinban_source</code> blocks compiled yet. Add
            one in your configuration (e.g. <code className="font-mono">source_type vmware</code>,{' '}
            <code className="font-mono">aws</code>, <code className="font-mono">kubernetes</code>,{' '}
            <code className="font-mono">csv</code>, <code className="font-mono">ldap</code>) to
            schedule automated discovery.
          </div>
        ) : (
          <div tabIndex={0} className="overflow-x-auto">
            <table className="card-table w-full text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase text-slate-600 dark:text-slate-400">
                <tr>
                  <th className="py-2 pr-3">Source</th>
                  <th className="py-2 pr-3">Type</th>
                  <th className="py-2 pr-3">Output File</th>
                  <th className="py-2 pr-3">Last Run</th>
                  <th className="py-2 pr-3">Delta</th>
                  <th className="py-2 text-right">Actions</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-100 dark:divide-slate-800/70">
                {sources.map(({ source, last_run }) => (
                  <tr key={source.name}>
                    <td data-card="title" className="py-2.5 pr-3 font-mono font-semibold">{source.name}</td>
                    <td data-label="Type" className="py-2.5 pr-3 font-mono uppercase text-[10px]">
                      <span className="rounded bg-sky-500/10 px-1.5 py-0.5 text-sky-700 dark:text-sky-400">
                        {source.source_type}
                      </span>
                    </td>
                    <td data-label="Output File" className="py-2.5 pr-3 font-mono text-slate-600 dark:text-slate-400">
                      {source.output_file || `sources/${source.name}.cfg`}
                    </td>
                    <td data-label="Last Run" className="py-2.5 pr-3 font-mono">
                      {last_run ? (
                        <span
                          className={
                            last_run.status === 'ok'
                              ? 'text-emerald-800 dark:text-emerald-400'
                              : 'text-rose-800 dark:text-rose-400'
                          }
                        >
                          {last_run.status.toUpperCase()} ({last_run.assets_seen} seen)
                        </span>
                      ) : (
                        <span className="text-slate-600 dark:text-slate-400">Never run</span>
                      )}
                    </td>
                    <td data-label="Delta" className="py-2.5 pr-3 font-mono">
                      {last_run ? (
                        <span>
                          +{last_run.added_count} / ~{last_run.changed_count} / ?
                          {last_run.missing_count}
                        </span>
                      ) : (
                        '—'
                      )}
                    </td>
                    <td data-card="actions" className="py-2.5 text-right space-x-2">
                      {last_run?.draft_id && (
                        <Link
                          to="/config?section=drafts"
                          className="text-xs font-semibold text-sky-700 dark:text-sky-400 hover:underline"
                        >
                          Review Draft
                        </Link>
                      )}
                      <button
                        type="button"
                        disabled={runSourceMutation.isPending}
                        onClick={() => runSourceMutation.mutate(source.name)}
                        className="inline-flex items-center gap-1 rounded-lg bg-sky-700 px-2.5 py-1 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
                      >
                        <Play className="h-3 w-3" aria-hidden="true" /> Run Now
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </QueryStateGuard>

      {lastOutcome && (
        <div className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-3 text-xs space-y-1.5">
          <div className="font-semibold">
            Latest sync: {lastOutcome.run.source_name} — {lastOutcome.added_assets.length} added,{' '}
            {lastOutcome.changed_assets.length} changed, {lastOutcome.missing_assets.length} missing
          </div>
          {lastOutcome.missing_assets.length > 0 && (
            <div className="font-mono text-amber-800 dark:text-amber-400">
              Missing (flagged, NOT deleted): {lastOutcome.missing_assets.join(', ')}
            </div>
          )}
          {lastOutcome.draft && (
            <div>
              Staged draft <code className="font-mono">{lastOutcome.draft.id}</code> —{' '}
              <Link
                to="/config?section=drafts"
                className="font-semibold text-sky-700 dark:text-sky-400 hover:underline"
              >
                Open Change Drafts
              </Link>
            </div>
          )}
        </div>
      )}
    </div>
  );
};
