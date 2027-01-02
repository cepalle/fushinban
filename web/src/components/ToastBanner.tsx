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
  const text = show(notice.message);
  return (
    <div
      role={isSuccess ? 'status' : 'alert'}
      className={`flex items-start justify-between gap-3 rounded-xl border px-4 py-2.5 text-xs ${
        isSuccess
          ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300'
          : 'border-rose-500/45 bg-rose-500/10 text-rose-800 dark:text-rose-300'
      }`}
    >
      <div className="flex min-w-0 items-start gap-2">
        {isSuccess ? (
          <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
        ) : (
          <XCircle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
        )}
        <span title={text} className="break-words line-clamp-2 font-medium leading-relaxed">
          {text}
        </span>
      </div>
      <button
        type="button"
        onClick={onDismiss}
        aria-label={t('Dismiss notification')}
        className="shrink-0 rounded p-0.5 hover:bg-black/10 dark:hover:bg-white/10"
      >
        <X className="h-3.5 w-3.5" aria-hidden="true" />
      </button>
    </div>
  );
};
