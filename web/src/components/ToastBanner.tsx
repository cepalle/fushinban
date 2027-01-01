// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { CheckCircle2, X, XCircle } from 'lucide-react';
import { type DisplayText, show, t } from '../i18n/i18n';

export interface ToastNotice {
  kind: 'success' | 'error';
  message: DisplayText;
}

interface Props {
  notice: ToastNotice | null;
  onDismiss: () => void;
}

export const ToastBanner: React.FC<Props> = ({ notice, onDismiss }) => {
  if (!notice) return null;
  const isSuccess = notice.kind === 'success';
  return (
    <div
      role={isSuccess ? 'status' : 'alert'}
      className={`flex items-center justify-between gap-3 rounded-xl border px-4 py-2.5 text-xs ${
        isSuccess
          ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300'
          : 'border-rose-500/45 bg-rose-500/10 text-rose-800 dark:text-rose-300'
      }`}
    >
      <div className="flex items-center gap-2 min-w-0">
        {isSuccess ? (
          <CheckCircle2 className="h-4 w-4 shrink-0" />
        ) : (
          <XCircle className="h-4 w-4 shrink-0" />
        )}
        <span className="truncate font-medium">{show(notice.message)}</span>
      </div>
      <button
        type="button"
        onClick={onDismiss}
        aria-label={t('Dismiss notification')}
        className="rounded p-0.5 hover:bg-black/10 dark:hover:bg-white/10"
      >
        <X className="h-3.5 w-3.5" />
      </button>
    </div>
  );
};
