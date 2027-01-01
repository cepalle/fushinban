// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useId, useRef } from 'react';
import { X } from 'lucide-react';
import { useFocusTrap } from '../hooks/useFocusTrap';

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
  variant?: 'default' | 'dark';
  align?: 'center' | 'top';
  panelClassName?: string;
  children: React.ReactNode;
}

/**
 * Accessible modal dialog encapsulating focus trapping, Escape/backdrop dismissal
 * gated on `busy`, semantic dialog ARIA attributes, and light/dark styling.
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
  closeLabel = 'Close modal',
  maxWidthClass = 'max-w-md',
  variant = 'default',
  align = 'center',
  panelClassName,
  children,
}) => {
  const titleId = useId();
  const dialogRef = useRef<HTMLDivElement | null>(null);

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
  const surfaceClass =
    variant === 'dark'
      ? 'border-slate-700 bg-slate-900 text-slate-100'
      : 'border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-900 dark:text-slate-100';
  const closeHoverClass =
    variant === 'dark'
      ? 'text-slate-400 hover:bg-slate-800 hover:text-white'
      : 'text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800';
  const subtitleClass =
    variant === 'dark'
      ? 'font-mono text-xs text-slate-400'
      : 'font-mono text-xs text-slate-500 dark:text-slate-400';

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby={hasHeader ? titleId : undefined}
      aria-label={hasHeader ? undefined : ariaLabel}
      onClick={(e) => {
        if (e.target === e.currentTarget && !busy) {
          onClose();
        }
      }}
      className={`fixed inset-0 z-50 flex justify-center bg-black/60 p-4 backdrop-blur-xs ${backdropAlign}`}
    >
      <div
        ref={dialogRef}
        className={`w-full ${maxWidthClass} rounded-2xl border shadow-2xl ${surfaceClass} ${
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
                {subtitle !== undefined && <p className={subtitleClass}>{subtitle}</p>}
              </div>
            </div>
            <button
              type="button"
              disabled={busy}
              onClick={handleClose}
              aria-label={closeLabel}
              className={`rounded-lg p-1 disabled:opacity-50 ${closeHoverClass}`}
            >
              <X className="h-4 w-4" aria-hidden="true" />
            </button>
          </div>
        )}
        {children}
      </div>
    </div>
  );
};
