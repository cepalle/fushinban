// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useId, useRef } from 'react';
import { createPortal } from 'react-dom';
import { X } from 'lucide-react';
import { useFocusTrap } from '../hooks/useFocusTrap';
import { t } from '../i18n/i18n';

interface ModalDialogProps {
  open: boolean;
  onClose: () => void;
  busy?: boolean;
  title?: React.ReactNode;
  subtitle?: React.ReactNode;
  icon?: React.ReactNode;
  titleClassName?: string;
  ariaLabel?: string;
  closeLabel?: string;
  maxWidthClass?: string;
  align?: 'center' | 'top';
  panelClassName?: string;
  children: React.ReactNode;
}

/**
 * Accessible modal dialog encapsulating focus trapping, Escape/backdrop dismissal
 * gated on `busy`, and semantic dialog ARIA attributes. A dialog taller than the
 * window scrolls with its backdrop.
 */
export const ModalDialog: React.FC<ModalDialogProps> = ({
  open,
  onClose,
  busy = false,
  title,
  subtitle,
  icon,
  titleClassName = '',
  ariaLabel,
  closeLabel = t('Close modal'),
  maxWidthClass = 'max-w-md',
  align = 'center',
  panelClassName,
  children,
}) => {
  const titleId = useId();
  const dialogRef = useRef<HTMLDivElement | null>(null);
  // A click counts for the backdrop only when it also started there: selecting the text of a
  // field and releasing the button outside the panel must not close the form.
  const pressedOnBackdropRef = useRef(false);

  const handleClose = useCallback(() => {
    if (!busy) {
      onClose();
    }
  }, [busy, onClose]);

  useFocusTrap(dialogRef, open, handleClose);

  if (!open) return null;

  const hasHeader = title !== undefined;
  const backdropAlign =
    align === 'top' ? 'items-start pt-16 sm:pt-24' : 'items-center';
  const isBackdrop = (target: EventTarget) =>
    target instanceof Node && !dialogRef.current?.contains(target);

  return createPortal(
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby={hasHeader ? titleId : undefined}
      aria-label={hasHeader ? undefined : ariaLabel}
      onMouseDown={(e) => {
        pressedOnBackdropRef.current = isBackdrop(e.target);
      }}
      onClick={(e) => {
        if (pressedOnBackdropRef.current && isBackdrop(e.target)) {
          handleClose();
        }
        pressedOnBackdropRef.current = false;
      }}
      className="fixed inset-0 z-50 overflow-y-auto bg-black/60 backdrop-blur-xs"
    >
      <div className={`flex min-h-full justify-center p-4 ${backdropAlign}`}>
        <div
          ref={dialogRef}
          className={`w-full ${maxWidthClass} rounded-2xl border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-900 dark:text-slate-100 shadow-2xl ${
            panelClassName ?? 'p-5'
          }`}
        >
          {hasHeader && (
            <div className="mb-4 flex items-start justify-between gap-3">
              <div className="flex items-center gap-2.5 min-w-0">
                {icon}
                <div className="min-w-0">
                  <h3 id={titleId} className={`text-base font-semibold ${titleClassName}`}>
                    {title}
                  </h3>
                  {subtitle !== undefined && (
                    <p className="break-words font-mono text-xs text-slate-600 dark:text-slate-400">
                      {subtitle}
                    </p>
                  )}
                </div>
              </div>
              <button
                type="button"
                disabled={busy}
                onClick={handleClose}
                aria-label={closeLabel}
                className="rounded-lg p-1 text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
              >
                <X className="h-4 w-4" aria-hidden="true" />
              </button>
            </div>
          )}
          {children}
        </div>
      </div>
    </div>,
    document.body,
  );
};
