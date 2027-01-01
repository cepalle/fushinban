// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useRef } from 'react';
import { CheckCircle2, ChevronDown, ChevronRight, History, RotateCcw } from 'lucide-react';
import type { ConfigRevision } from '../../api/types';
import { useVirtualList } from '../../hooks/useVirtualList';
import { computeLineDiff, diffLinePresentation, type DiffLine } from '../../utils/lineDiff';
import { QueryStateGuard } from '../QueryStateGuard';
import { Timestamp } from '../Timestamp';
import { type DisplayText, show, t } from '../../i18n/i18n';

const VirtualizedDiffViewer: React.FC<{ lines: readonly DiffLine[] }> = ({ lines }) => {
  const { scrollRef, virtualizer, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: lines.length,
    estimateSize: 20,
    overscan: 16,
  });

  const firstChangedIndex = useMemo(() => lines.findIndex((line) => line.kind !== 'same'), [lines]);
  const didAutoScrollRef = useRef(false);

  useEffect(() => {
    if (didAutoScrollRef.current || firstChangedIndex <= 0) return;
    const el = scrollRef.current;
    if (!el || typeof el.scrollTo !== 'function') return;
    didAutoScrollRef.current = true;
    virtualizer.scrollToIndex(firstChangedIndex, { align: 'center' });
  }, [firstChangedIndex, scrollRef, virtualizer]);

  if (lines.length === 0) {
    return <div className="px-3 py-2 text-slate-600 dark:text-slate-400">{t('No line changes detected.')}</div>;
  }

  return (
    <div
      ref={scrollRef}
      data-testid="config-diff-virtual-scroll"
      className="max-h-72 overflow-auto"
    >
      {paddingTop > 0 && <div aria-hidden="true" style={{ height: `${paddingTop}px` }} />}
      {virtualItems.map((vItem) => {
        const line = lines[vItem.index];
        if (!line) return null;
        const { className, prefix } = diffLinePresentation(line.kind);
        return (
          <div
            key={vItem.index}
            data-diff-index={vItem.index}
            className={`whitespace-pre px-3 py-0.5 ${className}`}
          >
            {prefix}
            {line.text}
          </div>
        );
      })}
      {paddingBottom > 0 && <div aria-hidden="true" style={{ height: `${paddingBottom}px` }} />}
    </div>
  );
};

interface Props {
  isAdmin: boolean;
  revisions: readonly ConfigRevision[];
  isLoading: boolean;
  isError: boolean;
  error: unknown;
  selectedPath: string;
  creatingNew: boolean;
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

  const activeDiffLines = useMemo(() => {
    if (expandedDiffId === null) return [];
    const rev = revisions.find((r) => r.id === expandedDiffId);
    return rev ? computeLineDiff(rev.previous_content, rev.content) : [];
  }, [revisions, expandedDiffId]);

  return (
    <div className="border-t border-slate-200 dark:border-slate-800 p-5 space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <History className="h-4 w-4 text-indigo-500" aria-hidden="true" />
          <h3 className="text-sm font-semibold">{t('Revision History ({count})', { count: revisions.length })}</h3>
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
                          onClick={() => onRequestRollback(rev)}
                          className="inline-flex items-center gap-1 rounded-md border border-amber-500/40 bg-amber-500/10 px-2.5 py-1 text-[11px] font-semibold text-amber-800 dark:text-amber-300 hover:bg-amber-500/20 disabled:opacity-50"
                        >
                          <RotateCcw className="h-3 w-3" aria-hidden="true" />
                          {rollingBackId === rev.id ? t('Rolling back…') : t('Rollback')}
                        </button>
                      </div>
                    </div>

                    {isDiffOpen && (
                      <div className="overflow-hidden rounded-lg border border-slate-700 bg-slate-950 font-mono text-[11px]">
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
    </div>
  );
};
