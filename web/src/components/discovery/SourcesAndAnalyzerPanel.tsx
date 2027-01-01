// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Cpu, Database, FilePlus2, Play, RefreshCw } from 'lucide-react';
import {
  enterpriseApi,
  type HostAnalysisResult,
  type SourceSyncOutcome,
} from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import { QueryStateGuard } from '../QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../ToastBanner';

type AnalyzerProtocol = 'snmp' | 'winrm';

function isAnalyzerProtocol(value: string): value is AnalyzerProtocol {
  return value === 'snmp' || value === 'winrm';
}

export const SourcesAndAnalyzerPanel: React.FC = () => {
  const qc = useQueryClient();
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const [lastOutcome, setLastOutcome] = useState<SourceSyncOutcome | null>(null);

  // Single-host analyzer form state.
  const [hostName, setHostName] = useState('');
  const [address, setAddress] = useState('');
  const [protocol, setProtocol] = useState<AnalyzerProtocol>('snmp');
  const [community, setCommunity] = useState('public');
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [analysis, setAnalysis] = useState<HostAnalysisResult | null>(null);

  const sourcesQuery = useQuery({
    queryKey: queryKeys.collectorSources,
    queryFn: () => enterpriseApi.listSources(),
  });

  const runSourceMutation = useMutation({
    mutationFn: (name: string) => enterpriseApi.runSource(name),
    onSuccess: (outcome) => {
      setLastOutcome(outcome);
      setNotice({
        kind: 'success',
        message: `Synced ${outcome.run.source_name}: +${outcome.run.added_count} added, ~${outcome.run.changed_count} changed, ${outcome.run.missing_count} missing (never auto-deleted).`,
      });
      void qc.invalidateQueries({ queryKey: queryKeys.collectorSources });
      void qc.invalidateQueries({ queryKey: queryKeys.configDrafts });
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Source run failed' });
    },
  });

  const analyzeHostMutation = useMutation({
    mutationFn: () =>
      enterpriseApi.analyzeSingleHost({
        host_name: hostName.trim() || undefined,
        address: address.trim(),
        protocol,
        community: protocol === 'snmp' ? community.trim() || 'public' : undefined,
        username: protocol === 'winrm' ? username.trim() : undefined,
        password: protocol === 'winrm' ? password : undefined,
      }),
    onSuccess: (res) => {
      setAnalysis(res);
      setNotice(null);
    },
    onError: (err) => {
      setAnalysis(null);
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Host analysis failed' });
    },
  });

  const stageAnalysisMutation = useMutation({
    mutationFn: async () => {
      if (!analysis) throw new Error('Run host analysis first');
      return enterpriseApi.createConfigDraft({
        title: `Analyzed host ${analysis.host_name} (${analysis.protocol.toUpperCase()})`,
        changes: [
          {
            path: `analyzed-${analysis.host_name}.cfg`,
            action: 'upsert',
            content: analysis.generated_cfg,
            summary: `Host analyzer (${analysis.detected_os})`,
          },
        ],
      });
    },
    onSuccess: (draft) => {
      setNotice({ kind: 'success', message: `Staged draft ${draft.id} — open Config → Change Drafts to validate & apply.` });
      void qc.invalidateQueries({ queryKey: queryKeys.configDrafts });
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Draft staging failed' });
    },
  });

  const sources = sourcesQuery.data ?? [];

  return (
    <div className="space-y-6">
      {notice && <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />}

      <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="inline-flex items-center gap-2 text-base font-semibold">
              <Database className="h-4 w-4 text-sky-500" aria-hidden="true" />
              Scheduled Inventory Sources (<code className="font-mono text-xs">define fushinban_source</code>)
            </h2>
            <p className="text-xs text-slate-500">
              VMware vSphere, AWS/Azure/GCP/OVH/Scaleway, Kubernetes, CSV/HTTP CMDB, chunked CIDR networks, and LDAP/AD inventory. Proposals stage into Change Drafts and never auto-delete missing hosts.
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
            <div className="rounded-xl border border-dashed border-slate-300 dark:border-slate-700 p-4 text-xs text-slate-500">
              No <code className="font-mono">define fushinban_source</code> blocks compiled yet. Add one in your configuration (e.g. <code className="font-mono">source_type vmware</code>, <code className="font-mono">aws</code>, <code className="font-mono">kubernetes</code>, <code className="font-mono">csv</code>, <code className="font-mono">ldap</code>) to schedule automated discovery.
            </div>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left text-xs">
                <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase text-slate-500">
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
                      <td className="py-2.5 pr-3 font-mono font-semibold">{source.name}</td>
                      <td className="py-2.5 pr-3 font-mono uppercase text-[10px]">
                        <span className="rounded bg-sky-500/10 px-1.5 py-0.5 text-sky-600 dark:text-sky-400">
                          {source.source_type}
                        </span>
                      </td>
                      <td className="py-2.5 pr-3 font-mono text-slate-500">{source.output_file || `sources/${source.name}.cfg`}</td>
                      <td className="py-2.5 pr-3 font-mono">
                        {last_run ? (
                          <span className={last_run.status === 'ok' ? 'text-emerald-600 dark:text-emerald-400' : 'text-rose-500'}>
                            {last_run.status.toUpperCase()} ({last_run.assets_seen} seen)
                          </span>
                        ) : (
                          <span className="text-slate-400">Never run</span>
                        )}
                      </td>
                      <td className="py-2.5 pr-3 font-mono">
                        {last_run ? (
                          <span>
                            +{last_run.added_count} / ~{last_run.changed_count} / ?{last_run.missing_count}
                          </span>
                        ) : (
                          '—'
                        )}
                      </td>
                      <td className="py-2.5 text-right space-x-2">
                        {last_run?.draft_id && (
                          <Link
                            to="/config?section=drafts"
                            className="text-xs font-semibold text-sky-600 dark:text-sky-400 hover:underline"
                          >
                            Review Draft
                          </Link>
                        )}
                        <button
                          type="button"
                          disabled={runSourceMutation.isPending}
                          onClick={() => runSourceMutation.mutate(source.name)}
                          className="inline-flex items-center gap-1 rounded-lg bg-sky-600 px-2.5 py-1 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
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
              Latest sync: {lastOutcome.run.source_name} — {lastOutcome.added_assets.length} added, {lastOutcome.changed_assets.length} changed, {lastOutcome.missing_assets.length} missing
            </div>
            {lastOutcome.missing_assets.length > 0 && (
              <div className="font-mono text-amber-600 dark:text-amber-400">
                Missing (flagged, NOT deleted): {lastOutcome.missing_assets.join(', ')}
              </div>
            )}
            {lastOutcome.draft && (
              <div>
                Staged draft <code className="font-mono">{lastOutcome.draft.id}</code> —{' '}
                <Link to="/config?section=drafts" className="font-semibold text-sky-600 dark:text-sky-400 hover:underline">
                  Open Change Drafts
                </Link>
              </div>
            )}
          </div>
        )}
      </div>

      <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
        <div>
          <h2 className="inline-flex items-center gap-2 text-base font-semibold">
            <Cpu className="h-4 w-4 text-sky-500" aria-hidden="true" />
            Host Analyzer (SNMPv2c / WinRM)
          </h2>
          <p className="text-xs text-slate-500">
            Inspect a single server or network device to detect OS, disks, services, interfaces, and recommended packs.
          </p>
        </div>

        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-5 text-xs">
          <input
            type="text"
            value={hostName}
            onChange={(e) => setHostName(e.target.value)}
            placeholder="Host name (optional)"
            aria-label="Analyzer host name"
            className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 font-mono"
          />
          <input
            type="text"
            value={address}
            onChange={(e) => setAddress(e.target.value)}
            placeholder="IP / FQDN or WinRM URL"
            aria-label="Analyzer address"
            className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 font-mono"
          />
          <select
            aria-label="Analyzer protocol"
            value={protocol}
            onChange={(e) => {
              if (isAnalyzerProtocol(e.target.value)) {
                setProtocol(e.target.value);
              }
            }}
            className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5"
          >
            <option value="snmp">SNMPv2c</option>
            <option value="winrm">WinRM (Windows WMI)</option>
          </select>
          {protocol === 'snmp' ? (
            <input
              type="text"
              value={community}
              onChange={(e) => setCommunity(e.target.value)}
              placeholder="SNMP community"
              aria-label="SNMP community"
              className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 font-mono"
            />
          ) : (
            <div className="grid grid-cols-2 gap-2">
              <input
                type="text"
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder="WinRM user"
                aria-label="WinRM username"
                className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2 py-1.5 font-mono"
              />
              <input
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder="Password"
                aria-label="WinRM password"
                className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2 py-1.5 font-mono"
              />
            </div>
          )}
          <button
            type="button"
            disabled={analyzeHostMutation.isPending || !address.trim()}
            onClick={() => analyzeHostMutation.mutate()}
            className="inline-flex items-center justify-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
          >
            <Play className="h-3.5 w-3.5" aria-hidden="true" />
            Analyze Host
          </button>
        </div>

        {analysis && (
          <div className="space-y-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-4 text-xs">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="font-mono">
                <span className="font-bold">{analysis.host_name}</span> · OS: {analysis.detected_os} · Packs:{' '}
                <span className="text-sky-600 dark:text-sky-400">{analysis.suggested_packs.join(', ') || 'none'}</span>
              </div>
              <button
                type="button"
                disabled={stageAnalysisMutation.isPending}
                onClick={() => stageAnalysisMutation.mutate()}
                className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-3 py-1.5 font-semibold text-white hover:bg-emerald-500"
              >
                <FilePlus2 className="h-3.5 w-3.5" aria-hidden="true" />
                Stage into Draft
              </button>
            </div>
            <div className="grid gap-2 sm:grid-cols-3 font-mono text-[11px]">
              <div>
                <div className="text-slate-500 uppercase">Disks ({analysis.discovered_disks.length})</div>
                <div>{analysis.discovered_disks.join(', ') || '—'}</div>
              </div>
              <div>
                <div className="text-slate-500 uppercase">Services ({analysis.discovered_services.length})</div>
                <div>{analysis.discovered_services.join(', ') || '—'}</div>
              </div>
              <div>
                <div className="text-slate-500 uppercase">Interfaces ({analysis.interfaces.length})</div>
                <div>{analysis.interfaces.join(', ') || '—'}</div>
              </div>
            </div>
            <pre className="overflow-x-auto rounded-lg bg-slate-950 p-3 font-mono text-[11px] text-slate-200">
              {analysis.generated_cfg}
            </pre>
          </div>
        )}
      </div>
    </div>
  );
};
