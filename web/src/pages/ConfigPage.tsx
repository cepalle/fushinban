// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useRef, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { RefreshCw } from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import { invalidateAfterConfigChange, queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { ConfigFileEditor, type ConfigFileJumpTarget } from '../components/ConfigFileEditor';
import { LegacyConfigImporter } from '../components/LegacyConfigImporter';
import { ValidatorSandbox } from '../components/config/ValidatorSandbox';
import { ObjectBrowser } from '../components/config/ObjectBrowser';
import { ObjectFormEditor } from '../components/config/ObjectFormEditor';
import { DraftWorkbench } from '../components/config/DraftWorkbench';
import { HelpLink } from '../components/HelpLink';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { TabBar } from '../components/TabBar';
import { tabPanelProps } from '../components/tabBarLogic';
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

const CONFIG_OBJECT_COUNTS: ReadonlyArray<{ readonly key: string; readonly label: Message }> = [
  { key: 'hosts', label: msg('Hosts') },
  { key: 'services', label: msg('Services') },
  { key: 'commands', label: msg('Commands') },
  { key: 'contacts', label: msg('Contacts') },
  { key: 'time_periods', label: msg('Time periods') },
  { key: 'realms', label: msg('Realms') },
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
  const canEditConfig = user.role === 'admin' || user.can_manage_config === true;
  const jumpTokenRef = useRef(0);
  const [jumpTarget, setJumpTarget] = useState<ConfigFileJumpTarget | null>(null);
  const openSourceFile = canEditConfig
    ? (path: string, line?: number) => {
        jumpTokenRef.current += 1;
        setJumpTarget({ path, line, token: jumpTokenRef.current });
        setActiveSection('editor');
      }
    : undefined;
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
          <div className="flex items-center gap-2">
            <h1 className="text-2xl font-bold tracking-tight">{t('Config & Validator')}</h1>
            <HelpLink page="configuration" topic={t('Config & Validator')} />
          </div>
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

      <div className="border-b border-slate-200 pb-3 dark:border-slate-800">
        <TabBar
          label={t('Configuration sections')}
          idPrefix="config-section"
          activeId={activeSection}
          onChange={setActiveSection}
          tabs={CONFIG_SECTIONS.map((sec) => ({ id: sec.id, label: t(sec.label) }))}
        />
      </div>

      <div {...tabPanelProps('config-section', activeSection)} className="space-y-6">
        {(() => {
          switch (activeSection) {
            case 'editor':
              return (
                <ConfigFileEditor
                  user={user}
                  jumpTarget={jumpTarget}
                  onJumpConsumed={() => setJumpTarget(null)}
                />
              );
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
                      {CONFIG_OBJECT_COUNTS.map(({ key, label }) => (
                        <div
                          key={key}
                          className="rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3"
                        >
                          <div className="text-[10px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
                            {t(label)}
                          </div>
                          <div className="mt-1 font-mono text-xl font-bold tabular-nums">
                            {counts[key] ?? 0}
                          </div>
                        </div>
                      ))}
                    </div>
                  </QueryStateGuard>

                  <ObjectBrowser cfg={cfg} onOpenSourceFile={openSourceFile} />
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
