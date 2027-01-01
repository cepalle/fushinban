// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { RefreshCw } from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import { invalidateAfterConfigChange, queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { ConfigFileEditor } from '../components/ConfigFileEditor';
import { LegacyConfigImporter } from '../components/LegacyConfigImporter';
import { ValidatorSandbox } from '../components/config/ValidatorSandbox';
import { ObjectBrowser } from '../components/config/ObjectBrowser';
import { ObjectFormEditor } from '../components/config/ObjectFormEditor';
import { DraftWorkbench } from '../components/config/DraftWorkbench';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { assertNever } from '../utils/assertNever';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';
import { type Message, msg, t } from '../i18n/i18n';

type ConfigSection = 'editor' | 'forms' | 'drafts' | 'validator' | 'migration' | 'objects';

const CONFIG_SECTIONS: ReadonlyArray<{ id: ConfigSection; label: Message }> = [
  { id: 'editor', label: msg('File Editor') },
  { id: 'forms', label: msg('Object Forms') },
  { id: 'drafts', label: msg('Change Drafts') },
  { id: 'validator', label: msg('Validator Sandbox') },
  { id: 'migration', label: msg('Legacy Importer') },
  { id: 'objects', label: msg('Compiled Objects') },
];

const CONFIG_URL_SCHEMA = {
  section: {
    kind: 'enum',
    values: ['editor', 'forms', 'drafts', 'validator', 'migration', 'objects'],
    defaultValue: 'editor',
  },
} as const satisfies UrlFilterSchema;

export const ConfigPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [dateFormat] = useDateFormat();
  const { filters, setFilter } = useUrlSyncedFilters(CONFIG_URL_SCHEMA);
  const activeSection = filters.section;
  const setActiveSection = (section: ConfigSection) => {
    setFilter('section', section, { replace: false });
  };
  // Lazy-fetch compiled config objects only when the Compiled Objects tab is active
  // so opening the Editor, Validator, or Legacy Importer doesn't eagerly download & parse the snapshot.
  const { data: cfg, isLoading, isError, error, refetch } = useQuery({
    queryKey: queryKeys.config,
    queryFn: api.configObjects,
    enabled: activeSection === 'objects',
  });
  const [reloadNotice, setReloadNotice] = useState<ToastNotice | null>(null);

  const reloadMutation = useMutation({
    mutationFn: api.reloadConfig,
    onSuccess: (res) => {
      setReloadNotice({
        kind: 'success',
        message: res.message || (res.config_hash ? t('Reloaded ({hash})', { hash: res.config_hash }) : t('Reloaded')),
      });
      void invalidateAfterConfigChange(qc, { includePacks: true, includeRuntime: true });
    },
    onError: (err) => {
      setReloadNotice({ kind: 'error', message: getErrorMessage(err, t('Reload failed')) });
    },
  });

  const counts = cfg?.counts ?? {};

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div className="min-w-0">
          <h1 className="text-2xl font-bold tracking-tight">{t('Config & Validator')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Active compiled snapshot, live hot reload, and Nagios/Shinken .cfg validation sandbox.')}
          </p>
          {cfg?.hash && (
            <div className="mt-1 font-mono text-[11px] text-slate-600 dark:text-slate-400 [overflow-wrap:anywhere]">
              <span className="break-all">hash={cfg.hash}</span>{' '}· source={cfg.source || '—'}
              {cfg.loaded_at &&
                ` · ${t('loaded {date}', { date: formatNagiosDate(cfg.loaded_at, dateFormat) })}`}
            </div>
          )}
        </div>
        {user.role === 'admin' && (
          <button
            type="button"
            disabled={reloadMutation.isPending}
            onClick={() => {
              setReloadNotice(null);
              reloadMutation.mutate();
            }}
            className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
          >
            <RefreshCw
              className={`h-3.5 w-3.5 ${reloadMutation.isPending ? 'animate-spin' : ''}`}
              aria-hidden="true"
            />
            {reloadMutation.isPending ? t('Reloading…') : t('Hot Reload Arbiter')}
          </button>
        )}
      </div>

      <ToastBanner notice={reloadNotice} onDismiss={() => setReloadNotice(null)} />

      <div
        role="tablist"
        aria-label={t('Configuration sections')}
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
                ? 'bg-sky-700 text-white shadow-xs'
                : 'border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'
            }`}
          >
            {t(sec.label)}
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
                    loadingLabel={t('Loading active configuration snapshot…')}
                    title={t('Unable to load compiled configuration snapshot')}
                    onRetry={() => void refetch()}
                  >
                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-3 lg:grid-cols-6">
                      {['hosts', 'services', 'commands', 'contacts', 'time_periods', 'realms'].map(
                        (k) => (
                          <div
                            key={k}
                            className="rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3"
                          >
                            <div className="text-[10px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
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
