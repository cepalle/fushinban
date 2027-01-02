// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Download,
  FileCode2,
  Package,
  RefreshCw,
  Search,
  Tag,
  X,
} from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import { invalidateAfterConfigChange, queryKeys } from '../api/queryKeys';
import type { AuthUser, InstallPackResponse, PackManifest } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { ToastBanner } from '../components/ToastBanner';
import { t } from '../i18n/i18n';

const categoryStyles: Record<string, string> = {
  web: 'border-sky-500/35 bg-sky-500/10 text-sky-700 dark:text-sky-300',
  database: 'border-indigo-500/35 bg-indigo-500/10 text-indigo-700 dark:text-indigo-300',
  cache: 'border-amber-500/35 bg-amber-500/10 text-amber-800 dark:text-amber-300',
  os: 'border-emerald-500/35 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300',
  system: 'border-emerald-500/35 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300',
  linux: 'border-emerald-500/35 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300',
  network: 'border-violet-500/35 bg-violet-500/10 text-violet-700 dark:text-violet-300',
  container: 'border-cyan-500/35 bg-cyan-500/10 text-cyan-700 dark:text-cyan-300',
  kubernetes: 'border-cyan-500/35 bg-cyan-500/10 text-cyan-700 dark:text-cyan-300',
  orchestration: 'border-cyan-500/35 bg-cyan-500/10 text-cyan-700 dark:text-cyan-300',
  cloud: 'border-teal-500/35 bg-teal-500/10 text-teal-700 dark:text-teal-300',
};

function categoryClass(category: string): string {
  return (
    categoryStyles[category.toLowerCase()] ??
    'border-slate-400/35 bg-slate-500/10 text-slate-700 dark:text-slate-300'
  );
}

export const PacksPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const isAdmin = user.role === 'admin';

  const {
    data: packsData,
    isLoading,
    isError: loadIsError,
    error: loadError,
    refetch,
  } = useQuery({
    queryKey: queryKeys.packs,
    queryFn: api.listPacks,
  });
  const packs = useMemo(() => packsData ?? [], [packsData]);

  const [categoryFilter, setCategoryFilter] = useState<string>('all');
  const [search, setSearch] = useState('');
  const [expandedPacks, setExpandedPacks] = useState<Record<string, boolean>>({});
  const [selectedFileByPack, setSelectedFileByPack] = useState<Record<string, string>>({});
  const [installingPack, setInstallingPack] = useState<string | null>(null);
  const [banner, setBanner] = useState<InstallPackResponse | null>(null);
  const [installError, setInstallError] = useState('');

  const categories = useMemo(() => {
    const set = new Set<string>();
    for (const p of packs) {
      if (p.category) set.add(p.category);
    }
    return ['all', ...Array.from(set).sort()];
  }, [packs]);

  const filteredPacks = useMemo(() => {
    const q = search.trim().toLowerCase();
    return packs.filter((p) => {
      if (categoryFilter !== 'all' && p.category !== categoryFilter) return false;
      if (!q) return true;
      return (
        p.name.toLowerCase().includes(q) ||
        p.description.toLowerCase().includes(q) ||
        p.category.toLowerCase().includes(q) ||
        (p.tags ?? []).some((t) => t.toLowerCase().includes(q))
      );
    });
  }, [packs, categoryFilter, search]);

  const installedCount = packs.filter((p) => p.installed).length;

  const toggleExpand = (pack: PackManifest) => {
    setExpandedPacks((prev) => ({ ...prev, [pack.name]: !prev[pack.name] }));
    if (!selectedFileByPack[pack.name] && pack.files) {
      const firstFile = Object.keys(pack.files).sort()[0];
      if (firstFile) {
        setSelectedFileByPack((prev) => ({ ...prev, [pack.name]: firstFile }));
      }
    }
  };

  const handleInstall = async (packName: string) => {
    setInstallingPack(packName);
    setInstallError('');
    try {
      const res = await api.installPack(packName);
      setBanner(res);
      await invalidateAfterConfigChange(qc, { includePacks: true, includeRevisions: false });
    } catch (err) {
      setInstallError(getErrorMessage(err, t('Failed to install pack {name}', { name: packName })));
    } finally {
      setInstallingPack(null);
    }
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('Monitoring Packs')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Turnkey configuration packs with commands, templates, discovery rules, and triggers.')}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <span className="rounded-full border border-emerald-500/30 bg-emerald-500/10 px-3 py-1 font-mono text-xs font-semibold text-emerald-800 dark:text-emerald-300 tabular-nums">
            {t('{installed} / {total} installed', { installed: installedCount, total: packs.length })}
          </span>
          <button
            type="button"
            onClick={() => void qc.invalidateQueries({ queryKey: queryKeys.packs })}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" />{' '}{t('Refresh')}
          </button>
        </div>
      </div>

      {banner && (
        <div
          role="status"
          className="flex flex-wrap items-start justify-between gap-3 rounded-2xl border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-xs text-emerald-800 dark:text-emerald-200"
        >
          <div className="flex items-start gap-2.5">
            <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0 text-emerald-500" />
            <div className="space-y-1">
              <div className="font-semibold">
                {t('Installed pack')}{' '}<span className="font-mono">{banner.pack}</span> →{' '}
                <span className="font-mono">{banner.path}</span>
              </div>
              <div className="font-mono text-[11px] text-emerald-800 dark:text-emerald-300">
                {banner.config_hash ? `SHA-256 ${banner.config_hash}` : ''}
                {banner.config_hash && banner.message ? ' · ' : ''}
                {banner.message || ''}
              </div>
            </div>
          </div>
          <button
            type="button"
            aria-label={t('Dismiss notification')}
            onClick={() => setBanner(null)}
            className="rounded-md p-1 text-emerald-800 dark:text-emerald-300 hover:bg-emerald-500/20"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      <ToastBanner
        notice={installError ? { kind: 'error', message: installError } : null}
        onDismiss={() => setInstallError('')}
      />

      {/* Filter Bar */}
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3">
        <div className="flex flex-wrap items-center gap-1.5" role="group" aria-label={t('Filter packs by category')}>
          {categories.map((cat) => (
            <button
              key={cat}
              type="button"
              aria-pressed={categoryFilter === cat}
              onClick={() => setCategoryFilter(cat)}
              className={`rounded-lg px-3 py-1 text-xs font-medium capitalize transition-colors ${
                categoryFilter === cat
                  ? 'bg-sky-700 text-white'
                  : 'text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800'
              }`}
            >
              {cat === 'all' ? t('All') : cat}
            </button>
          ))}
        </div>

        <div className="relative w-full sm:w-64">
          <Search className="absolute left-3 top-2.5 h-3.5 w-3.5 text-slate-400" />
          <input
            aria-label={t('Filter monitoring packs')}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder={t('Filter packs or tags…')}
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 pl-8 pr-3 py-1.5 text-xs focus:border-sky-500 focus:outline-none"
          />
        </div>
      </div>

      <QueryStateGuard
        isLoading={isLoading}
        isError={loadIsError}
        error={loadError}
        hasData={packsData !== undefined}
        loadingLabel={t('Loading monitoring packs…')}
        title={t('Unable to load monitoring packs')}
        onRetry={() => void refetch()}
      >
      {filteredPacks.length === 0 ? (
        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-12 text-center text-sm text-slate-600 dark:text-slate-400">
          {t('No monitoring packs match your filter.')}
        </div>
      ) : (
        <div className="grid grid-cols-1 gap-5 md:grid-cols-2 xl:grid-cols-3">
          {filteredPacks.map((pack) => {
            const fileEntries = Object.entries(pack.files ?? {}).sort(([a], [b]) => a.localeCompare(b));
            const isExpanded = Boolean(expandedPacks[pack.name]);
            const activeFile = selectedFileByPack[pack.name] || fileEntries[0]?.[0] || '';
            const activeFileContent = activeFile && pack.files ? pack.files[activeFile] : '';
            const isInstalling = installingPack === pack.name;

            return (
              <article
                key={pack.name}
                data-testid={`pack-card-${pack.name}`}
                className="flex flex-col rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/75 p-5 shadow-xs space-y-4"
              >
                <div className="flex items-start justify-between gap-3">
                  <div className="flex items-center gap-2.5 min-w-0">
                    <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-sky-500/10 text-sky-600 dark:text-sky-400 border border-sky-500/20">
                      <Package className="h-4 w-4" />
                    </div>
                    <div className="min-w-0">
                      <div className="flex items-center gap-2">
                        <h2 className="truncate font-mono text-sm font-bold text-slate-900 dark:text-slate-100">
                          {pack.name}
                        </h2>
                        <span className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-slate-600 dark:text-slate-300">
                          v{pack.version}
                        </span>
                      </div>
                      <span
                        className={`mt-1 inline-flex rounded border px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase ${categoryClass(
                          pack.category,
                        )}`}
                      >
                        {pack.category}
                      </span>
                    </div>
                  </div>

                  {pack.installed ? (
                    <span className="inline-flex shrink-0 items-center gap-1 rounded-full border border-emerald-500/35 bg-emerald-500/15 px-2.5 py-0.5 font-mono text-[10px] font-semibold uppercase text-emerald-800 dark:text-emerald-300">
                      <CheckCircle2 className="h-3 w-3" />{' '}{t('Installed')}
                    </span>
                  ) : (
                    <span className="inline-flex shrink-0 items-center rounded-full border border-sky-500/30 bg-sky-500/10 px-2.5 py-0.5 font-mono text-[10px] font-semibold uppercase text-sky-700 dark:text-sky-300">
                      {t('Available')}
                    </span>
                  )}
                </div>

                <p className="text-xs leading-relaxed text-slate-600 dark:text-slate-300 flex-1">{pack.description}</p>

                {pack.tags && pack.tags.length > 0 && (
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Tag className="h-3 w-3 text-slate-400" />
                    {pack.tags.map((tag) => (
                      <span
                        key={tag}
                        className="rounded bg-slate-100 dark:bg-slate-800/90 px-1.5 py-0.5 font-mono text-[10px] text-slate-600 dark:text-slate-300"
                      >
                        {tag}
                      </span>
                    ))}
                  </div>
                )}

                {/* Expandable .cfg Preview */}
                {fileEntries.length > 0 && (
                  <div className="border-t border-slate-200 dark:border-slate-800 pt-3 space-y-2.5">
                    <button
                      type="button"
                      aria-expanded={isExpanded}
                      onClick={() => toggleExpand(pack)}
                      className="inline-flex items-center gap-1.5 text-xs font-medium text-sky-700 dark:text-sky-400 hover:underline"
                    >
                      {isExpanded ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                      <FileCode2 className="h-3.5 w-3.5" />
                      {t(isExpanded ? 'Hide .cfg files ({count})' : 'Preview .cfg files ({count})', { count: fileEntries.length })}
                    </button>

                    {isExpanded && (
                      <div className="space-y-2">
                        <div className="flex flex-wrap gap-1">
                          {fileEntries.map(([filename]) => (
                            <button
                              key={filename}
                              type="button"
                              onClick={() =>
                                setSelectedFileByPack((prev) => ({
                                  ...prev,
                                  [pack.name]: filename,
                                }))
                              }
                              className={`rounded-md px-2 py-0.5 font-mono text-[11px] ${
                                activeFile === filename
                                  ? 'bg-sky-700 text-white'
                                  : 'bg-slate-200 dark:bg-slate-800 text-slate-700 dark:text-slate-300 hover:bg-slate-300 dark:hover:bg-slate-700'
                              }`}
                            >
                              {filename}
                            </button>
                          ))}
                        </div>
                        <pre tabIndex={0} className="max-h-56 overflow-auto rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-[11px] text-slate-200">
                          {activeFileContent}
                        </pre>
                      </div>
                    )}
                  </div>
                )}

                <div className="flex items-center justify-between gap-2 border-t border-slate-200 dark:border-slate-800 pt-3">
                  <span className="font-mono text-[11px] text-slate-600 dark:text-slate-400">
                    {t(fileEntries.length === 1 ? '{count} config file' : '{count} config files', { count: fileEntries.length })}
                  </span>

                  {isAdmin ? (
                    <button
                      type="button"
                      disabled={installingPack !== null}
                      onClick={() => void handleInstall(pack.name)}
                      className={`inline-flex items-center gap-1.5 rounded-lg px-3.5 py-1.5 text-xs font-semibold transition-colors disabled:opacity-50 ${
                        pack.installed
                          ? 'border border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300 hover:bg-emerald-500/20'
                          : 'bg-sky-700 text-white hover:bg-sky-800'
                      }`}
                    >
                      <Download className="h-3.5 w-3.5" />
                      {isInstalling
                        ? t('Installing…')
                        : pack.installed
                          ? t('Reinstall Pack')
                          : t('Install Pack')}
                    </button>
                  ) : (
                    <span className="text-[11px] text-slate-600 dark:text-slate-400">{t('Admin role required')}</span>
                  )}
                </div>
              </article>
            );
          })}
        </div>
      )}
      </QueryStateGuard>
    </div>
  );
};
