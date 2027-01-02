// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useId, useMemo, useState } from 'react';
import { Check, ChevronDown, ChevronRight, Copy, FileText, Search, WrapText, X } from 'lucide-react';
import { useClipboardCopy } from '../../hooks/useClipboardCopy';
import { phrase, t } from '../../i18n/i18n';
import { filterLongOutputLines } from './detailWorkbenchPure';

interface LongOutputPanelProps {
  longOutput?: string;
  resetKey: string;
}

export const LongOutputPanel: React.FC<LongOutputPanelProps> = ({ longOutput, resetKey }) => {
  const [open, setOpen] = useState(false);
  const [wrap, setWrap] = useState(true);
  const [lineFilter, setLineFilter] = useState('');
  const panelId = useId();
  const { copied, copyError, copy, reset: resetCopy } = useClipboardCopy(
    1500,
    phrase('Unable to copy extended output to clipboard.'),
  );

  useEffect(() => {
    setOpen(false);
    setLineFilter('');
    resetCopy();
  }, [resetKey, resetCopy]);

  const filtered = useMemo(
    () => (longOutput ? filterLongOutputLines(longOutput, lineFilter) : null),
    [longOutput, lineFilter],
  );

  if (!longOutput || longOutput.trim().length === 0 || !filtered) {
    return null;
  }

  const hasFilter = lineFilter.trim().length > 0;
  const lineCount = filtered.totalLines;

  return (
    <div
      data-testid="long-output-panel"
      className="rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/70"
    >
      <button
        type="button"
        aria-expanded={open}
        aria-controls={panelId}
        onClick={() => setOpen((prev) => !prev)}
        className="flex w-full items-center justify-between gap-2 px-3 py-2 text-left text-xs font-medium text-slate-700 dark:text-slate-300 transition-colors hover:bg-slate-100/80 dark:hover:bg-slate-900/70 rounded-lg"
      >
        <span className="inline-flex items-center gap-1.5">
          {open ? (
            <ChevronDown className="h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
          ) : (
            <ChevronRight className="h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
          )}
          <FileText className="h-3.5 w-3.5 text-sky-500" aria-hidden="true" />
          <span>{t('Extended Output')}</span>
        </span>
        <span className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
          {lineCount} {lineCount === 1 ? t('line') : t('lines')}
        </span>
      </button>
      {open && (
        <div className="border-t border-slate-200 dark:border-slate-800">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-200/80 dark:border-slate-800/80 px-3 py-1.5 text-[11px]">
            <div className="relative flex-1 min-w-[160px] max-w-xs">
              <Search
                className="pointer-events-none absolute left-2 top-1.5 h-3 w-3 text-slate-400"
                aria-hidden="true"
              />
              <input
                type="text"
                value={lineFilter}
                onChange={(e) => setLineFilter(e.target.value)}
                aria-label={t('Filter output lines')}
                placeholder={t('Filter lines…')}
                className="h-6 w-full rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 pl-6 pr-6 font-mono text-[11px] placeholder:font-sans focus:border-sky-500 focus:outline-none"
              />
              {lineFilter && (
                <button
                  type="button"
                  onClick={() => setLineFilter('')}
                  aria-label={t('Clear line filter')}
                  className="absolute right-1.5 top-1 rounded p-0.5 text-slate-400 hover:text-slate-700 dark:hover:text-slate-200"
                >
                  <X className="h-3 w-3" aria-hidden="true" />
                </button>
              )}
            </div>

            <div className="flex flex-wrap items-center gap-1.5">
              {hasFilter && (
                <span
                  data-testid="long-output-match-count"
                  className="font-mono text-[10px] text-slate-600 dark:text-slate-400 tabular-nums"
                >
                  {t('{matched} / {total} lines', {
                    matched: filtered.matchedLines,
                    total: filtered.totalLines,
                  })}
                </span>
              )}
              <button
                type="button"
                aria-pressed={wrap}
                title={t('Toggle line wrapping')}
                onClick={() => setWrap((prev) => !prev)}
                className={`inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] font-medium transition-colors ${
                  wrap
                    ? 'border-sky-500/40 bg-sky-500/10 text-sky-700 hover:bg-sky-500/20 dark:text-sky-300'
                    : 'border-slate-300 text-slate-600 hover:bg-slate-200/70 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800'
                }`}
              >
                <WrapText className="h-3 w-3" aria-hidden="true" />
                {wrap ? t('Wrap') : t('No wrap')}
              </button>
              <button
                type="button"
                disabled={filtered.matchedLines === 0}
                onClick={() => void copy(filtered.text)}
                className="inline-flex items-center gap-1 rounded border border-slate-300 dark:border-slate-700 px-2 py-0.5 text-[11px] font-medium text-slate-700 dark:text-slate-200 transition-colors hover:bg-slate-200/70 dark:hover:bg-slate-800 disabled:opacity-40"
              >
                {copied ? (
                  <Check className="h-3 w-3 text-emerald-500" aria-hidden="true" />
                ) : (
                  <Copy className="h-3 w-3" aria-hidden="true" />
                )}
                {copied ? t('Copied') : t('Copy')}
              </button>
            </div>
          </div>

          {copyError && (
            <div
              role="alert"
              className="border-b border-amber-500/30 bg-amber-500/10 px-3 py-1.5 text-[11px] text-amber-800 dark:text-amber-300"
            >
              {copyError}
            </div>
          )}

          {filtered.matchedLines === 0 ? (
            <div
              id={panelId}
              data-testid="long-output-empty"
              className="px-3 py-3 text-xs text-slate-600 dark:text-slate-400"
            >
              {t('No lines match "{query}".', { query: lineFilter.trim() })}
            </div>
          ) : (
            <pre
              id={panelId}
              data-testid="long-output-pre"
              data-wrap={wrap ? 'true' : 'false'}
              tabIndex={0}
              className={`max-h-80 overflow-auto px-3 py-2.5 font-mono text-xs leading-5 text-slate-800 dark:text-slate-200 ${
                wrap ? 'whitespace-pre-wrap break-words' : 'whitespace-pre'
              }`}
            >
              {filtered.text}
            </pre>
          )}
        </div>
      )}
    </div>
  );
};
