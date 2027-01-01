// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useId, useState } from 'react';
import { ChevronDown, ChevronRight, FileText } from 'lucide-react';
import { t } from '../../i18n/i18n';

interface LongOutputPanelProps {
  longOutput?: string;
  resetKey: string;
}

export const LongOutputPanel: React.FC<LongOutputPanelProps> = ({ longOutput, resetKey }) => {
  const [open, setOpen] = useState(false);
  const panelId = useId();

  useEffect(() => {
    setOpen(false);
  }, [resetKey]);

  if (!longOutput || longOutput.trim().length === 0) {
    return null;
  }

  const lineCount = longOutput.split('\n').length;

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
        className="flex w-full items-center justify-between gap-2 px-3 py-2 text-left text-xs font-medium text-slate-700 dark:text-slate-300 hover:bg-slate-100/80 dark:hover:bg-slate-900/70 rounded-lg"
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
        <pre
          id={panelId}
          data-testid="long-output-pre"
          tabIndex={0}
          className="max-h-80 overflow-auto border-t border-slate-200 dark:border-slate-800 px-3 py-2.5 font-mono text-xs leading-5 whitespace-pre-wrap break-words text-slate-800 dark:text-slate-200"
        >
          {longOutput}
        </pre>
      )}
    </div>
  );
};
