// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useSearchParams } from 'react-router-dom';
import { RefreshCw } from 'lucide-react';
import { api } from '../api/client';
import { invalidateAfterConfigChange, queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { ConfigFileEditor } from '../components/ConfigFileEditor';
import { LegacyConfigImporter } from '../components/LegacyConfigImporter';
import { ValidatorSandbox } from '../components/config/ValidatorSandbox';
import { ObjectBrowser } from '../components/config/ObjectBrowser';
import { ObjectFormEditor } from '../components/config/ObjectFormEditor';
import { DraftWorkbench } from '../components/config/DraftWorkbench';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { assertNever } from '../utils/assertNever';

type ConfigSection = 'editor' | 'forms' | 'drafts' | 'validator' | 'migration' | 'objects';

const CONFIG_SECTIONS: ReadonlyArray<{ id: ConfigSection; label: string }> = [
  { id: 'editor', label: 'File Editor' },
  { id: 'forms', label: 'Object Forms' },
  { id: 'drafts', label: 'Change Drafts' },
  { id: 'validator', label: 'Validator Sandbox' },
  { id: 'migration', label: 'Legacy Importer' },
  { id: 'objects', label: 'Compiled Objects' },
];

function parseInitialSection(raw: string | null): ConfigSection {
  if (raw === null) return 'editor';
  switch (raw) {
    case 'editor':
    case 'forms':
    case 'drafts':
    case 'validator':
    case 'migration':
    case 'objects':
      return raw;
    default:
      return 'editor';
  }
}

export const ConfigPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [searchParams] = useSearchParams();
  const [activeSection, setActiveSection] = useState<ConfigSection>(() =>
    parseInitialSection(searchParams.get('section')),
  );
  // Lazy-fetch compiled config objects only when the Compiled Objects tab is active
  // so opening the Editor, Validator, or Legacy Importer doesn't eagerly download & parse the snapshot.
  const { data: cfg, isLoading, isError, error, refetch } = useQuery({
    queryKey: queryKeys.config,
    queryFn: api.configObjects,
    enabled: activeSection === 'objects',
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

      <div
        role="tablist"
        aria-label="Configuration sections"
        className="flex flex-wrap gap-2 border-b border-slate-200 dark:border-slate-800 pb-3"
      >
        {CONFIG_SECTIONS.map((sec) => (
          <button
            key={sec.id}
            id={`config-section-tab-${sec.id}`}
            type="button"
            role="tab"
            aria-selected={activeSection === sec.id}
            aria-controls={`config-section-panel-${sec.id}`}
            onClick={() => setActiveSection(sec.id)}
            className={`rounded-lg px-3.5 py-2 text-xs font-semibold transition-colors ${
              activeSection === sec.id
                ? 'bg-sky-600 text-white shadow-xs'
                : 'border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'
            }`}
          >
            {sec.label}
          </button>
        ))}
      </div>

      <div
        role="tabpanel"
        id={`config-section-panel-${activeSection}`}
        aria-labelledby={`config-section-tab-${activeSection}`}
        className="space-y-6"
      >
        {(() => {
          switch (activeSection) {
            case 'editor':
              return <ConfigFileEditor user={user} />;
            case 'forms':
              return <ObjectFormEditor user={user} onDraftCreated={() => setActiveSection('drafts')} />;
            case 'drafts':
              return <DraftWorkbench user={user} />;
            case 'validator':
              return <ValidatorSandbox />;
            case 'migration':
              return <LegacyConfigImporter user={user} />;
            case 'objects':
              return (
                <>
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
                      {['hosts', 'services', 'commands', 'contacts', 'time_periods', 'realms'].map(
                        (k) => (
                          <div
                            key={k}
                            className="rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3"
                          >
                            <div className="text-[10px] font-semibold uppercase tracking-wider text-slate-500">
                              {k.replace('_', ' ')}
                            </div>
                            <div className="mt-1 font-mono text-xl font-bold tabular-nums">
                              {counts[k] ?? 0}
                            </div>
                          </div>
                        ),
                      )}
                    </div>
                  </QueryStateGuard>

                  <ObjectBrowser cfg={cfg} />
                </>
              );
            default:
              return assertNever(activeSection, 'ConfigPage activeSection');
          }
        })()}
      </div>
    </div>
  );
};
