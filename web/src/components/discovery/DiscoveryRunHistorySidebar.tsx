// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Clock } from 'lucide-react';
import type { DiscoveryRun } from '../../api/types';
import { Timestamp } from '../Timestamp';
import { t } from '../../i18n/i18n';

interface Props {
  runs: readonly DiscoveryRun[];
  activeRunId?: string;
  loading: boolean;
  onSelectRun: (runId: string) => void;
}

export const DiscoveryRunHistorySidebar: React.FC<Props> = ({
  runs,
  activeRunId,
  loading,
  onSelectRun,
}) => {

  return (
    <aside
      aria-label={t('Scan history')}
      className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-3 h-fit">
      <div className="flex items-center justify-between">
        <h2 className="inline-flex items-center gap-2 text-sm font-semibold">
          <Clock className="h-4 w-4 text-slate-400" aria-hidden="true" />
          {t('Scan History ({count})', { count: runs.length })}
        </h2>
      </div>

      {loading ? (
        <div className="py-6 text-center text-xs text-slate-600 dark:text-slate-400">{t('Loading history…')}</div>
      ) : runs.length === 0 ? (
        <div className="py-6 text-center text-xs text-slate-600 dark:text-slate-400">{t('No persisted scans yet.')}</div>
      ) : (
        <div className="space-y-2 max-h-[600px] overflow-y-auto pr-1">
          {runs.map((run) => {
            const isSelected = activeRunId === run.id;
            return (
              <button
                key={run.id}
                type="button"
                onClick={() => onSelectRun(run.id)}
                className={`w-full rounded-xl border p-3 text-left transition-colors ${
                  isSelected
                    ? 'border-sky-500 bg-sky-500/10'
                    : 'border-slate-200 dark:border-slate-800 hover:bg-slate-50 dark:hover:bg-slate-800/60'
                }`}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="truncate font-mono text-xs font-semibold text-slate-900 dark:text-slate-100">
                    {run.targets}
                  </span>
                  <span className="shrink-0 rounded bg-emerald-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-emerald-800 dark:text-emerald-300 tabular-nums">
                    {t('{count} found', { count: run.hosts_found })}
                  </span>
                </div>
                <div className="mt-1 flex items-center justify-between text-[11px] text-slate-600 dark:text-slate-400 font-mono">
                  <span>{t('by {name}', { name: run.triggered_by })}</span>
                  <span className="tabular-nums">
                    <Timestamp value={run.started_at} />
                  </span>
                </div>
              </button>
            );
          })}
        </div>
      )}
    </aside>
  );
};
