// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ConfigFileEntry } from '../../api/types';
import { QueryStateGuard } from '../QueryStateGuard';
import { t } from '../../i18n/i18n';

interface Props {
  canEditConfig: boolean;
  files: readonly ConfigFileEntry[];
  isLoading: boolean;
  isError: boolean;
  error: unknown;
  creatingNew: boolean;
  selectedPath: string;
  mutating: boolean;
  onSelectFile: (path: string) => void;
  onRetry: () => void;
}

export const ConfigFileListSidebar: React.FC<Props> = ({
  canEditConfig,
  files,
  isLoading,
  isError,
  error,
  creatingNew,
  selectedPath,
  mutating,
  onSelectFile,
  onRetry,
}) => (
  <aside className="p-4 space-y-2 bg-slate-50/50 dark:bg-slate-950/40">
    <div className="text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
      {t('Managed Files ({count})', { count: files.length })}
    </div>
    {!canEditConfig ? (
      <div className="rounded-lg border border-amber-500/30 bg-amber-500/10 p-3 text-xs text-amber-800 dark:text-amber-300">
        {t('Administrator or delegated config editor access required to inspect or edit config files.')}
      </div>
    ) : (
      <QueryStateGuard
        compact
        isLoading={isLoading}
        isError={isError}
        error={error}
        hasData={files.length > 0}
        loadingLabel={t('Loading .cfg files…')}
        title={t('Unable to load config files')}
        onRetry={onRetry}
      >
        {files.length === 0 ? (
          <div className="py-6 text-center text-xs text-slate-600 dark:text-slate-400">
            {t('No editable .cfg files found.')}
          </div>
        ) : (
          <div className="space-y-1 max-h-[420px] overflow-y-auto pr-1">
            {files.map((f) => {
              const isSelected = !creatingNew && selectedPath === f.path;
              return (
                <button
                  key={f.path}
                  type="button"
                  disabled={mutating}
                  onClick={() => onSelectFile(f.path)}
                  className={`w-full rounded-xl border px-3 py-2 text-left transition-colors disabled:cursor-not-allowed disabled:opacity-50 ${
                    isSelected
                      ? 'border-sky-500 bg-sky-500/10 text-sky-700 dark:text-sky-300'
                      : 'border-transparent hover:bg-slate-200/60 dark:hover:bg-slate-800/70 text-slate-700 dark:text-slate-300'
                  }`}
                >
                  <div className="truncate font-mono text-xs font-semibold">{f.path}</div>
                  <div className="mt-0.5 flex items-center justify-between font-mono text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
                    <span>{f.size} B</span>
                    <span>{f.sha256.slice(0, 8)}</span>
                  </div>
                </button>
              );
            })}
          </div>
        )}
      </QueryStateGuard>
    )}
  </aside>
);
