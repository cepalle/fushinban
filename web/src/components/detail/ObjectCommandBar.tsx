// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { BellRing, Check, Clock, MessageSquare, RefreshCw, Send } from 'lucide-react';
import type { ModalKind } from '../CommandModals';
import { t } from '../../i18n/i18n';

interface Props {
  isForceCheckPending: boolean;
  /** Whether there is a problem: nothing else can be acknowledged. */
  hasProblem: boolean;
  onForceCheck: () => void;
  onOpenModal: (kind: NonNullable<ModalKind>) => void;
}

export const ObjectCommandBar: React.FC<Props> = ({
  isForceCheckPending,
  hasProblem,
  onForceCheck,
  onOpenModal,
}) => (
  <div className="flex flex-wrap gap-2">
    <button
      type="button"
      disabled={isForceCheckPending}
      onClick={onForceCheck}
      className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
    >
      <RefreshCw
        className={`h-3.5 w-3.5 ${isForceCheckPending ? 'animate-spin' : ''}`}
        aria-hidden="true"
      />
      {isForceCheckPending ? t('Checking…') : t('Force Check')}
    </button>
    <button
      type="button"
      disabled={!hasProblem}
      title={hasProblem ? undefined : t('Nothing to acknowledge: there is no problem')}
      onClick={() => onOpenModal('ack')}
      className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-1.5 text-xs text-sky-700 dark:text-sky-300 disabled:cursor-not-allowed disabled:opacity-50"
    >
      <Check className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Ack')}
    </button>
    <button
      type="button"
      onClick={() => onOpenModal('downtime')}
      className="inline-flex items-center gap-1.5 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-1.5 text-xs text-amber-800 dark:text-amber-300"
    >
      <Clock className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Downtime')}
    </button>
    <button
      type="button"
      onClick={() => onOpenModal('comment')}
      className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs hover:bg-slate-100 dark:hover:bg-slate-800"
    >
      <MessageSquare className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Comment')}
    </button>
    <button
      type="button"
      onClick={() => onOpenModal('custom_notification')}
      className="inline-flex items-center gap-1.5 rounded-lg border border-violet-500/40 bg-violet-500/10 px-3 py-1.5 text-xs text-violet-700 dark:text-violet-300"
    >
      <BellRing className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Custom Notify')}
    </button>
    <button
      type="button"
      onClick={() => onOpenModal('passive')}
      className="inline-flex items-center gap-1.5 rounded-lg border border-indigo-500/40 bg-indigo-500/10 px-3 py-1.5 text-xs text-indigo-700 dark:text-indigo-300"
    >
      <Send className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Passive')}
    </button>
  </div>
);
