// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { t } from '../../i18n/i18n';

interface AckOptionsFieldsProps {
  sticky: boolean;
  persistent: boolean;
  notify: boolean;
  onChangeSticky: (value: boolean) => void;
  onChangePersistent: (value: boolean) => void;
  onChangeNotify: (value: boolean) => void;
  expireAt?: string;
  onChangeExpireAt?: (value: string) => void;
  expireInputId?: string;
  disabled?: boolean;
}

/**
 * Shared acknowledgement flag checkboxes (+ optional expiration timestamp) reused
 * between single-object CommandModal and BulkActionModal.
 */
export const AckOptionsFields: React.FC<AckOptionsFieldsProps> = ({
  sticky,
  persistent,
  notify,
  onChangeSticky,
  onChangePersistent,
  onChangeNotify,
  expireAt,
  onChangeExpireAt,
  expireInputId = 'cmd-ack-expire',
  disabled = false,
}) => (
  <div className="space-y-3">
    <div className="flex flex-wrap gap-4 text-xs text-slate-700 dark:text-slate-300">
      <label className="flex items-center gap-1.5">
        <input
          type="checkbox"
          checked={sticky}
          disabled={disabled}
          onChange={(e) => onChangeSticky(e.target.checked)}
        />{' '}{t('Sticky')}
      </label>
      <label className="flex items-center gap-1.5">
        <input
          type="checkbox"
          checked={persistent}
          disabled={disabled}
          onChange={(e) => onChangePersistent(e.target.checked)}
        />{' '}{t('Persistent')}
      </label>
      <label className="flex items-center gap-1.5">
        <input
          type="checkbox"
          checked={notify}
          disabled={disabled}
          onChange={(e) => onChangeNotify(e.target.checked)}
        />{' '}{t('Notify contacts')}
      </label>
    </div>
    {onChangeExpireAt !== undefined && (
      <div>
        <label htmlFor={expireInputId} className="mb-1 block text-[11px] text-slate-600 dark:text-slate-400">
          {t('Expire at (optional, uses ACKNOWLEDGE_*_EXPIRE)')}
        </label>
        <input
          id={expireInputId}
          type="datetime-local"
          value={expireAt ?? ''}
          disabled={disabled}
          onChange={(e) => onChangeExpireAt(e.target.value)}
          className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-2.5 py-1.5 font-mono text-xs"
        />
      </div>
    )}
  </div>
);
