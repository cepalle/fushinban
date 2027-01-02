// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { BellRing, Check, Clock, MessageSquare, RefreshCw, Send, XCircle } from 'lucide-react';
import type { ObjectType } from '../../api/types';
import type { SnoozePreset } from '../../utils/triageShortcuts';
import type { ModalKind } from '../CommandModals';
import { SnoozeMenu } from '../SnoozeMenu';
import { t } from '../../i18n/i18n';

interface Props {
  objectType: ObjectType;
  hostName: string;
  serviceDesc?: string;
  isForceCheckPending: boolean;
  /** Whether there is a problem: nothing else can be acknowledged or snoozed. */
  hasProblem: boolean;
  acknowledged?: boolean;
  isRemoveAckPending?: boolean;
  onForceCheck: () => void;
  onRemoveAck?: () => void;
  onOpenModal: (kind: NonNullable<ModalKind>) => void;
  onSnoozeSuccess?: (preset: SnoozePreset) => void;
  onSnoozeError?: (err: unknown) => void;
}

export const ObjectCommandBar: React.FC<Props> = ({
  objectType,
  hostName,
  serviceDesc,
  isForceCheckPending,
  hasProblem,
  acknowledged = false,
  isRemoveAckPending = false,
  onForceCheck,
  onRemoveAck,
  onOpenModal,
  onSnoozeSuccess,
  onSnoozeError,
}) => (
  <div className="flex flex-wrap gap-2">
    <button
      type="button"
      disabled={isForceCheckPending}
      onClick={onForceCheck}
      className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs transition-colors hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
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
      className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-1.5 text-xs text-sky-700 dark:text-sky-300 transition-colors hover:bg-sky-500/20 disabled:cursor-not-allowed disabled:opacity-50"
    >
      <Check className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Ack')}
    </button>
    {acknowledged && onRemoveAck && (
      <button
        type="button"
        disabled={isRemoveAckPending}
        onClick={onRemoveAck}
        className="inline-flex items-center gap-1.5 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-1.5 text-xs font-medium text-rose-800 dark:text-rose-300 transition-colors hover:bg-rose-500/20 disabled:opacity-50"
      >
        <XCircle className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Remove Ack')}
      </button>
    )}
    <SnoozeMenu
      objectType={objectType}
      hostName={hostName}
      serviceDesc={serviceDesc}
      disabled={!hasProblem}
      buttonClassName="inline-flex items-center gap-1.5 rounded-lg border border-indigo-500/40 bg-indigo-500/10 px-3 py-1.5 text-xs text-indigo-800 dark:text-indigo-300 transition-colors hover:bg-indigo-500/20 disabled:cursor-not-allowed disabled:opacity-50"
      onSuccess={(preset) => onSnoozeSuccess?.(preset)}
      onError={(err) => onSnoozeError?.(err)}
    />
    <button
      type="button"
      onClick={() => onOpenModal('downtime')}
      className="inline-flex items-center gap-1.5 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-1.5 text-xs text-amber-800 dark:text-amber-300 transition-colors hover:bg-amber-500/20"
    >
      <Clock className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Downtime')}
    </button>
    <button
      type="button"
      onClick={() => onOpenModal('comment')}
      className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs transition-colors hover:bg-slate-100 dark:hover:bg-slate-800"
    >
      <MessageSquare className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Comment')}
    </button>
    <button
      type="button"
      onClick={() => onOpenModal('custom_notification')}
      className="inline-flex items-center gap-1.5 rounded-lg border border-violet-500/40 bg-violet-500/10 px-3 py-1.5 text-xs text-violet-700 dark:text-violet-300 transition-colors hover:bg-violet-500/20"
    >
      <BellRing className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Custom Notify')}
    </button>
    <button
      type="button"
      onClick={() => onOpenModal('passive')}
      className="inline-flex items-center gap-1.5 rounded-lg border border-indigo-500/40 bg-indigo-500/10 px-3 py-1.5 text-xs text-indigo-700 dark:text-indigo-300 transition-colors hover:bg-indigo-500/20"
    >
      <Send className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Passive')}
    </button>
  </div>
);
