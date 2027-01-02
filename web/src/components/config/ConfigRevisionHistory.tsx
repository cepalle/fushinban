// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { AlertTriangle, CheckCircle2, ChevronDown, ChevronRight, History, RotateCcw } from 'lucide-react';
import type { ConfigRevision } from '../../api/types';
import { computeLineDiff } from '../../utils/lineDiff';
import { ModalDialog } from '../ModalDialog';
import { QueryStateGuard } from '../QueryStateGuard';
import { Timestamp } from '../Timestamp';
import { VirtualizedDiffViewer } from './VirtualizedDiffViewer';
import { type DisplayText, show, t } from '../../i18n/i18n';

interface Props {
  isAdmin: boolean;
  revisions: readonly ConfigRevision[];
  isLoading: boolean;
  isError: boolean;
  error: unknown;
  selectedPath: string;
  creatingNew: boolean;
  currentContent?: string;
  editorDirty?: boolean;
  filterRevsBySelected: boolean;
  expandedDiffId: number | null;
  rollingBackId: number | null;
  mutating: boolean;
  rollbackBanner: DisplayText;
  rollbackError: DisplayText;
  onSetFilterBySelected: (value: boolean) => void;
  onToggleDiff: (revisionId: number) => void;
  onRequestRollback: (revision: ConfigRevision) => void;
  onRetry: () => void;
}

export const ConfigRevisionHistory: React.FC<Props> = ({
  isAdmin,
  revisions,
  isLoading,
  isError,
  error,
  selectedPath,
  creatingNew,
  currentContent,
  editorDirty = false,
  filterRevsBySelected,
  expandedDiffId,
  rollingBackId,
  mutating,
  rollbackBanner,
  rollbackError,
  onSetFilterBySelected,
  onToggleDiff,
  onRequestRollback,
  onRetry,
}) => {
  const [diffMode, setDiffMode] = useState<'previous' | 'current'>('previous');
  const [confirmRollbackRev, setConfirmRollbackRev] = useState<ConfigRevision | null>(null);

  const expandedRev = useMemo(
    () => (expandedDiffId === null ? undefined : revisions.find((r) => r.id === expandedDiffId)),
    [revisions, expandedDiffId],
  );

  const canDiffVsCurrent = Boolean(
    expandedRev &&
      !creatingNew &&
      selectedPath &&
      expandedRev.path === selectedPath &&
      currentContent !== undefined,
  );
  const effectiveDiffMode = canDiffVsCurrent ? diffMode : 'previous';

  const activeDiffLines = useMemo(() => {
    if (!expandedRev) return [];
    if (effectiveDiffMode === 'current' && currentContent !== undefined) {
      return computeLineDiff(expandedRev.content, currentContent);
    }
    return computeLineDiff(expandedRev.previous_content, expandedRev.content);
  }, [expandedRev, effectiveDiffMode, currentContent]);

  return (
    <div className="border-t border-slate-200 dark:border-slate-800 p-5 space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <History className="h-4 w-4 text-indigo-500" aria-hidden="true" />
          <h3 className="text-sm font-semibold">
            {t('Revision History ({count})', { count: revisions.length })}
          </h3>
        </div>
        {selectedPath && !creatingNew && (
          <div className="flex rounded-lg border border-slate-300 dark:border-slate-700 p-0.5 text-[11px]">
            <button
              type="button"
              onClick={() => onSetFilterBySelected(false)}
              className={`rounded-md px-2.5 py-1 font-medium ${
                !filterRevsBySelected ? 'bg-sky-700 text-white' : 'text-slate-600 dark:text-slate-400'
              }`}
            >
              {t('All Files')}
            </button>
            <button
              type="button"
              onClick={() => onSetFilterBySelected(true)}
              className={`rounded-md px-2.5 py-1 font-medium font-mono ${
                filterRevsBySelected ? 'bg-sky-700 text-white' : 'text-slate-600 dark:text-slate-400'
              }`}
            >
              {selectedPath}
            </button>
          </div>
        )}
      </div>

      {rollbackBanner && (
        <div
          role="status"
          className="flex items-center gap-2 rounded-xl border border-emerald-500/35 bg-emerald-500/10 px-4 py-2.5 font-mono text-xs text-emerald-800 dark:text-emerald-300"
        >
          <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
          <span>{show(rollbackBanner)}</span>
        </div>
      )}

      {rollbackError && (
        <div
          role="alert"
          className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-800 dark:text-rose-300"
        >
          {show(rollbackError)}
        </div>
      )}

      {!isAdmin ? (
        <div className="py-4 text-center text-xs text-slate-600 dark:text-slate-400">
          {t('Administrator access is required to browse full configuration revision history.')}
        </div>
      ) : (
        <QueryStateGuard
          compact
          isLoading={isLoading}
          isError={isError}
          error={error}
          hasData={revisions.length > 0}
          loadingLabel={t('Loading revision history…')}
          title={t('Failed to load revision history')}
          errorTestId="revisions-error-banner"
          onRetry={onRetry}
        >
          {revisions.length === 0 ? (
            <div className="py-6 text-center text-xs text-slate-600 dark:text-slate-400">
              {t('No configuration revisions recorded yet. Save an edit above to create the first revision.')}
            </div>
          ) : (
            <div className="space-y-2.5 max-h-[420px] overflow-y-auto pr-1">
              {revisions.map((rev) => {
                const isDiffOpen = expandedDiffId === rev.id;
                const diffLines = isDiffOpen ? activeDiffLines : [];
                const showVsCurrentToggle =
                  isDiffOpen &&
                  !creatingNew &&
                  Boolean(selectedPath) &&
                  rev.path === selectedPath &&
                  currentContent !== undefined;
                return (
                  <div
                    key={rev.id}
                    data-testid={`config-revision-${rev.id}`}
                    className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-3.5 space-y-2.5"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-2 text-xs">
                        <span className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[11px] font-bold text-indigo-700 dark:text-indigo-300">
                          #{rev.id}
                        </span>
                        <span className="font-mono font-semibold text-sky-700 dark:text-sky-400">
                          {rev.path}
                        </span>
                        <span className="text-slate-700 dark:text-slate-200">
                          {rev.message || t('Config edit')}
                        </span>
                      </div>

                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-mono text-[11px] text-slate-600 dark:text-slate-400">
                          {t('by {name}', { name: rev.author })} · {rev.sha256.slice(0, 8)} ·{' '}
                          <Timestamp value={rev.created_at} />
                        </span>
                        <button
                          type="button"
                          aria-expanded={isDiffOpen}
                          onClick={() => onToggleDiff(rev.id)}
                          className="inline-flex items-center gap-1 rounded-md border border-slate-300 dark:border-slate-700 px-2 py-1 text-[11px] font-medium hover:bg-slate-200/70 dark:hover:bg-slate-800"
                        >
                          {isDiffOpen ? (
                            <ChevronDown className="h-3 w-3" aria-hidden="true" />
                          ) : (
                            <ChevronRight className="h-3 w-3" aria-hidden="true" />
                          )}
                          {t('Diff')}
                        </button>
                        <button
                          type="button"
                          disabled={rollingBackId !== null || mutating}
                          onClick={() => setConfirmRollbackRev(rev)}
                          className="inline-flex items-center gap-1 rounded-md border border-amber-500/40 bg-amber-500/10 px-2.5 py-1 text-[11px] font-semibold text-amber-800 dark:text-amber-300 hover:bg-amber-500/20 disabled:opacity-50"
                        >
                          <RotateCcw className="h-3 w-3" aria-hidden="true" />
                          {rollingBackId === rev.id ? t('Rolling back…') : t('Rollback')}
                        </button>
                      </div>
                    </div>

                    {isDiffOpen && (
                      <div className="overflow-hidden rounded-lg border border-slate-700 bg-slate-950 font-mono text-[11px]">
                        {showVsCurrentToggle && (
                          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 bg-slate-900/90 px-3 py-1.5 font-sans text-[11px]">
                            <span className="text-slate-400">
                              {effectiveDiffMode === 'current'
                                ? t('Comparing revision #{id} against current live file', { id: rev.id })
                                : t('Comparing revision #{id} against its parent', { id: rev.id })}
                            </span>
                            <div className="inline-flex rounded-md border border-slate-700 p-0.5">
                              <button
                                type="button"
                                aria-pressed={effectiveDiffMode === 'previous'}
                                onClick={() => setDiffMode('previous')}
                                className={`rounded px-2 py-0.5 text-[11px] font-medium ${
                                  effectiveDiffMode === 'previous'
                                    ? 'bg-sky-700 text-white'
                                    : 'text-slate-300 hover:bg-slate-800'
                                }`}
                              >
                                {t('Diff vs parent')}
                              </button>
                              <button
                                type="button"
                                aria-pressed={effectiveDiffMode === 'current'}
                                onClick={() => setDiffMode('current')}
                                className={`rounded px-2 py-0.5 text-[11px] font-medium ${
                                  effectiveDiffMode === 'current'
                                    ? 'bg-sky-700 text-white'
                                    : 'text-slate-300 hover:bg-slate-800'
                                }`}
                              >
                                {t('Diff vs current')}
                              </button>
                            </div>
                          </div>
                        )}
                        <VirtualizedDiffViewer lines={diffLines} />
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </QueryStateGuard>
      )}

      <ModalDialog
        open={confirmRollbackRev !== null}
        onClose={() => setConfirmRollbackRev(null)}
        busy={rollingBackId !== null}
        maxWidthClass="max-w-md"
        icon={<AlertTriangle className="h-5 w-5 shrink-0 text-amber-500" aria-hidden="true" />}
        title={t('Confirm configuration rollback')}
        subtitle={
          confirmRollbackRev
            ? `#${confirmRollbackRev.id} · ${confirmRollbackRev.path}`
            : undefined
        }
      >
        {confirmRollbackRev && (
          <div className="space-y-4 text-xs text-slate-700 dark:text-slate-300">
            <p>
              {t(
                'Restore {path} to revision #{id} and hot-reload Arbiter immediately?',
                { path: confirmRollbackRev.path, id: confirmRollbackRev.id },
              )}
            </p>
            <div className="rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950 p-3 font-mono text-[11px] space-y-1">
              <div>{confirmRollbackRev.message || t('Config edit')}</div>
              <div className="text-slate-500 dark:text-slate-400">
                {t('by {name}', { name: confirmRollbackRev.author })} ·{' '}
                {confirmRollbackRev.sha256.slice(0, 12)}
              </div>
            </div>
            {editorDirty && (
              <p className="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-amber-900 dark:text-amber-200">
                {t('You have unsaved edits in the editor above; confirming will prompt before discarding them.')}
              </p>
            )}
            <div className="flex justify-end gap-2">
              <button
                type="button"
                disabled={rollingBackId !== null}
                onClick={() => setConfirmRollbackRev(null)}
                className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
              >
                {t('Cancel')}
              </button>
              <button
                type="button"
                disabled={rollingBackId !== null || mutating}
                onClick={() => {
                  const target = confirmRollbackRev;
                  setConfirmRollbackRev(null);
                  onRequestRollback(target);
                }}
                className="inline-flex items-center gap-1.5 rounded-lg bg-amber-700 px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-amber-800 disabled:opacity-50"
              >
                <RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Confirm Rollback')}
              </button>
            </div>
          </div>
        )}
      </ModalDialog>
    </div>
  );
};
