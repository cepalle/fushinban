// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Clock, Database, Loader2, Play, RefreshCw } from 'lucide-react';
import { getErrorMessage } from '../../api/client';
import { enterpriseApi, type SourceSyncOutcome } from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import { formatGoDuration } from '../../api/types';
import { QueryStateGuard } from '../QueryStateGuard';
import type { ToastNotice } from '../ToastBanner';
import { Trans } from '../../i18n/Trans';
import { DataTable } from '../DataTable';
import { msg, t } from '../../i18n/i18n';

export const ScheduledSourcesPanel: React.FC<{
  onNotice: (notice: ToastNotice | null) => void;
}> = ({ onNotice }) => {
  const qc = useQueryClient();
  const [lastOutcome, setLastOutcome] = useState<SourceSyncOutcome | null>(null);
  const [runningSources, setRunningSources] = useState<ReadonlySet<string>>(() => new Set());

  const sourcesQuery = useQuery({
    queryKey: queryKeys.collectorSources,
    queryFn: () => enterpriseApi.listSources(),
  });

  const runSourceMutation = useMutation({
    mutationFn: (name: string) => enterpriseApi.runSource(name),
    onMutate: (name) => {
      setRunningSources((prev) => {
        const next = new Set(prev);
        next.add(name);
        return next;
      });
    },
    onSuccess: (outcome) => {
      setLastOutcome(outcome);
      onNotice({
        kind: 'success',
        message: t('Synced {name}: +{added} added, ~{changed} changed, {missing} missing (never auto-deleted).', {
          name: outcome.run.source_name,
          added: outcome.run.added_count,
          changed: outcome.run.changed_count,
          missing: outcome.run.missing_count,
        }),
      });
      void qc.invalidateQueries({ queryKey: queryKeys.collectorSources });
      void qc.invalidateQueries({ queryKey: queryKeys.configDrafts });
    },
    onError: (err) => {
      onNotice({ kind: 'error', message: getErrorMessage(err, t('Source run failed')) });
    },
    onSettled: (_data, _err, name) => {
      setRunningSources((prev) => {
        const next = new Set(prev);
        next.delete(name);
        return next;
      });
    },
  });

  const sources = sourcesQuery.data ?? [];

  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h2 className="inline-flex items-center gap-2 text-base font-semibold">
            <Database className="h-4 w-4 text-sky-500" aria-hidden="true" />
            {t('Scheduled Inventory Sources')} (<code className="font-mono text-xs">define fushinban_source</code>)
          </h2>
          <p className="text-xs text-slate-600 dark:text-slate-400">
            {t('VMware vSphere, AWS/Azure/GCP/OVH/Scaleway, Kubernetes, CSV/HTTP CMDB, chunked CIDR networks, and LDAP/AD inventory. Proposals stage into Change Drafts and never auto-delete missing hosts.')}
          </p>
        </div>
        <button
          type="button"
          onClick={() => void sourcesQuery.refetch()}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
        >
          <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" /> {t('Refresh')}
        </button>
      </div>

      <QueryStateGuard
        isLoading={sourcesQuery.isLoading}
        isError={sourcesQuery.isError}
        error={sourcesQuery.error}
        hasData={sourcesQuery.data !== undefined}
        loadingLabel={t('Loading scheduled inventory sources…')}
        title={t('Unable to load scheduled inventory sources')}
        onRetry={() => void sourcesQuery.refetch()}
      >
        {sources.length === 0 ? (
          <div className="rounded-xl border border-dashed border-slate-300 dark:border-slate-700 p-4 text-xs text-slate-600 dark:text-slate-400">
            <Trans
              message={msg('No {block} blocks compiled yet. Add one in your configuration (e.g. {example}, {others}) to schedule automated discovery.')}
              values={{
                block: <code className="font-mono">define fushinban_source</code>,
                example: <code className="font-mono">source_type vmware</code>,
                others: <code className="font-mono">aws, kubernetes, csv, ldap</code>,
              }}
            />
          </div>
        ) : (
          <div tabIndex={0} className="overflow-x-auto">
            <DataTable
              items={sources}
              rowKey={({ source }) => source.name}
              cellPadding="py-2.5 pr-3"
              columns={[
                {
                  label: t('Source'),
                  card: 'title',
                  className: 'font-mono font-semibold',
                  cell: ({ source }) => (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span>{source.name}</span>
                      {source.enabled ? (
                        <span className="rounded-full border border-emerald-500/35 bg-emerald-500/15 px-2 py-0.5 font-sans text-[10px] font-semibold text-emerald-800 dark:text-emerald-300">
                          {t('Enabled')}
                        </span>
                      ) : (
                        <span className="rounded-full border border-slate-400/35 bg-slate-500/10 px-2 py-0.5 font-sans text-[10px] font-semibold text-slate-600 dark:text-slate-400">
                          {t('Disabled')}
                        </span>
                      )}
                    </div>
                  ),
                },
                {
                  label: t('Type'),
                  className: 'font-mono uppercase text-[10px]',
                  cell: ({ source }) => (
                    <span className="rounded bg-sky-500/10 px-1.5 py-0.5 text-sky-700 dark:text-sky-400">
                      {source.source_type}
                    </span>
                  ),
                },
                {
                  label: t('Interval'),
                  className: 'font-mono text-xs text-slate-600 dark:text-slate-300 tabular-nums',
                  cell: ({ source }) => (
                    <span className="inline-flex items-center gap-1 rounded bg-slate-100 px-1.5 py-0.5 text-[11px] dark:bg-slate-800">
                      <Clock className="h-3 w-3 text-slate-500" aria-hidden="true" />
                      {formatGoDuration(source.interval)}
                    </span>
                  ),
                },
                {
                  label: t('Output File'),
                  className: 'font-mono text-slate-600 dark:text-slate-400',
                  cell: ({ source }) => source.output_file || `sources/${source.name}.cfg`,
                },
                {
                  label: t('Last Run'),
                  className: 'font-mono',
                  cell: ({ last_run }) =>
                    last_run ? (
                      <span
                        className={
                          last_run.status === 'ok'
                            ? 'text-emerald-800 dark:text-emerald-400'
                            : 'text-rose-800 dark:text-rose-400'
                        }
                      >
                        {t('{status} ({count} seen)', {
                          status: last_run.status.toUpperCase(),
                          count: last_run.assets_seen,
                        })}
                      </span>
                    ) : (
                      <span className="text-slate-600 dark:text-slate-400">{t('Never run')}</span>
                    ),
                },
                {
                  label: t('Delta'),
                  className: 'font-mono',
                  cell: ({ last_run }) =>
                    last_run ? (
                      <span>
                        +{last_run.added_count} / ~{last_run.changed_count} / ?
                        {last_run.missing_count}
                      </span>
                    ) : (
                      '—'
                    ),
                },
                {
                  label: t('Actions'),
                  card: 'actions',
                  padding: 'py-2.5',
                  align: 'right',
                  className: 'space-x-2',
                  cell: ({ source, last_run }) => {
                    const isRunning = runningSources.has(source.name);
                    return (
                      <>
                        {last_run?.draft_id && (
                          <Link
                            to="/config?section=drafts"
                            className="text-xs font-semibold text-sky-700 dark:text-sky-400 hover:underline"
                          >
                            {t('Review Draft')}
                          </Link>
                        )}
                        <button
                          type="button"
                          disabled={isRunning}
                          onClick={() => runSourceMutation.mutate(source.name)}
                          className="inline-flex items-center gap-1 rounded-lg bg-sky-700 px-2.5 py-1 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
                        >
                          {isRunning ? (
                            <Loader2 className="h-3 w-3 animate-spin" aria-hidden="true" />
                          ) : (
                            <Play className="h-3 w-3" aria-hidden="true" />
                          )}{' '}
                          {isRunning ? t('Running…') : t('Run Now')}
                        </button>
                      </>
                    );
                  },
                },
              ]}
            />
          </div>
        )}
      </QueryStateGuard>

      {lastOutcome && (
        <div className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-3 text-xs space-y-1.5">
          <div className="font-semibold">
            {t('Latest sync: {name} — {added} added, {changed} changed, {missing} missing', {
              name: lastOutcome.run.source_name,
              added: lastOutcome.added_assets.length,
              changed: lastOutcome.changed_assets.length,
              missing: lastOutcome.missing_assets.length,
            })}
          </div>
          {lastOutcome.missing_assets.length > 0 && (
            <div className="font-mono text-amber-800 dark:text-amber-400">
              {t('Missing (flagged, NOT deleted): {names}', {
                names: lastOutcome.missing_assets.join(', '),
              })}
            </div>
          )}
          {lastOutcome.draft && (
            <div>
              {t('Staged draft')} <code className="font-mono">{lastOutcome.draft.id}</code> —{' '}
              <Link
                to="/config?section=drafts"
                className="font-semibold text-sky-700 dark:text-sky-400 hover:underline"
              >
                {t('Open Change Drafts')}
              </Link>
            </div>
          )}
        </div>
      )}
    </div>
  );
};
