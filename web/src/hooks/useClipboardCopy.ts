// SPDX-License-Identifier: AGPL-3.0-or-later

import { useCallback, useEffect, useRef, useState } from 'react';
import { t } from '../i18n/i18n';

export interface ClipboardCopyState {
  readonly copied: boolean;
  readonly copyError: string;
  readonly copy: (text: string) => Promise<boolean>;
  readonly reset: () => void;
}

/**
 * Shared clipboard copy helper with safe API availability check, user-facing fallback
 * error state, and automatic timer cleanup on unmount or reset.
 */
export function useClipboardCopy(
  resetDelayMs = 1500,
  fallbackError = t('Unable to copy to clipboard. Please copy the generated .cfg manually.'),
): ClipboardCopyState {
  const [copied, setCopied] = useState(false);
  const [copyError, setCopyError] = useState('');
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const clearTimer = useCallback(() => {
    if (timerRef.current !== null) {
      clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  }, []);

  useEffect(() => clearTimer, [clearTimer]);

  const reset = useCallback(() => {
    clearTimer();
    setCopied(false);
    setCopyError('');
  }, [clearTimer]);

  const copy = useCallback(
    async (text: string): Promise<boolean> => {
      if (!text) return false;
      clearTimer();
      setCopyError('');
      try {
        const clipboard: unknown = Reflect.get(navigator, 'clipboard');
        if (
          typeof clipboard !== 'object' ||
          clipboard === null ||
          typeof Reflect.get(clipboard, 'writeText') !== 'function'
        ) {
          throw new Error(t('Clipboard API unavailable'));
        }
        await navigator.clipboard.writeText(text);
        setCopied(true);
        timerRef.current = setTimeout(() => {
          timerRef.current = null;
          setCopied(false);
        }, resetDelayMs);
        return true;
      } catch (err) {
        setCopied(false);
        setCopyError(
          err instanceof Error && err.message
            ? t('Unable to copy to clipboard: {error}', { error: err.message })
            : fallbackError,
        );
        return false;
      }
    },
    [clearTimer, fallbackError, resetDelayMs],
  );

  return { copied, copyError, copy, reset };
}
