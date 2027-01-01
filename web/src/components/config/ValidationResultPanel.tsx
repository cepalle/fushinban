// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { CheckCircle2, XCircle } from 'lucide-react';
import type { ValidationIssue } from '../../api/types';
import { t } from '../../i18n/i18n';

export interface ValidationFeedback {
  readonly valid: boolean;
  readonly hash?: string;
  readonly errors?: readonly ValidationIssue[];
  readonly warnings?: readonly ValidationIssue[];
}

interface Props {
  result: ValidationFeedback;
  validLabel?: string;
  invalidLabel?: string;
  compact?: boolean;
  showHeader?: boolean;
}

/**
 * Shared renderer for Arbiter / draft validation results (status badge + structured
 * errors and warnings) reused across ValidatorSandbox, DiscoveryCfgPreview,
 * LegacyConfigImporter, and DraftWorkbench.
 */
export const ValidationResultPanel: React.FC<Props> = ({
  result,
  validLabel = t('Valid configuration'),
  invalidLabel,
  compact = false,
  showHeader = true,
}) => {
  const errorCount = result.errors?.length ?? 0;
  const heading = result.valid
    ? result.hash
      ? `${validLabel} · SHA-256 ${result.hash}`
      : validLabel
    : invalidLabel
      ? `${invalidLabel} · ${t('{count} error(s)', { count: errorCount })}`
      : t('{count} error(s) found', { count: errorCount });

  return (
    <div className={compact ? 'space-y-2' : 'space-y-3'}>
      {showHeader && (
        <div
          className={`flex items-center gap-2 rounded-xl border font-semibold ${
            compact ? 'inline-flex px-3.5 py-2 text-xs' : 'px-4 py-3 text-sm'
          } ${
            result.valid
              ? 'border-emerald-500/35 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300'
              : 'border-rose-500/35 bg-rose-500/10 text-rose-800 dark:text-rose-300'
          }`}
        >
          {result.valid ? (
            <CheckCircle2 className={compact ? 'h-4 w-4' : 'h-5 w-5'} aria-hidden="true" />
          ) : (
            <XCircle className={compact ? 'h-4 w-4' : 'h-5 w-5'} aria-hidden="true" />
          )}
          <span>{heading}</span>
        </div>
      )}

      {result.errors?.map((e, i) => (
        <div
          key={`err-${i}`}
          className="rounded-lg border border-rose-500/30 bg-rose-500/10 px-3 py-1.5 font-mono text-xs text-rose-800 dark:text-rose-300"
        >
          {e.object ? `[${e.object}]` : ''}
          {e.line ? ` ${t('line {line}', { line: e.line })}` : ''}
          {e.object || e.line ? ': ' : ''}
          {e.message}
        </div>
      ))}

      {result.warnings?.map((w, i) => (
        <div
          key={`warn-${i}`}
          className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-1.5 font-mono text-xs text-amber-800 dark:text-amber-300"
        >
          WARNING {w.object ? `[${w.object}]` : ''}
          {w.object ? ': ' : ''}
          {w.message}
        </div>
      ))}
    </div>
  );
};
