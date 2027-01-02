// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useEffect, useId, useRef, useState } from 'react';
import {
  BookOpen,
  ChevronDown,
  ExternalLink,
  Info,
  Keyboard,
  Moon,
  Sun,
} from 'lucide-react';
import type { AuthUser } from '../api/types';
import { show, t, useLocale } from '../i18n/i18n';
import { NAGIOS_DATE_FORMATS, isValidDateFormat, useDateFormat } from '../utils/dateFormat';
import { docsUrl } from '../utils/docsUrl';
import { useDarkTheme } from '../utils/theme';
import { LanguageSelect } from './LanguageSelect';

interface Props {
  readonly user: AuthUser;
  readonly onOpenShortcuts: () => void;
  readonly onOpenAbout: () => void;
}

/**
 * Consolidated header preferences & help menu accessible on every viewport (including 390px mobile):
 * theme, language, Nagios date format, keyboard shortcuts, locale-aware documentation, and About.
 */
export const PreferencesPopover: React.FC<Props> = ({
  user,
  onOpenShortcuts,
  onOpenAbout,
}) => {
  const [open, setOpen] = useState(false);
  const [dark, setDark] = useDarkTheme();
  const [dateFormat, setDateFormat] = useDateFormat();
  const locale = useLocale();
  const popoverId = useId();
  const dateFormatId = useId();
  const wrapperRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);

  const close = useCallback((restoreFocus = false) => {
    setOpen(false);
    if (restoreFocus) {
      triggerRef.current?.focus();
    }
  }, []);

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (e: MouseEvent) => {
      if (e.target instanceof Node && !wrapperRef.current?.contains(e.target)) {
        close(false);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        close(true);
      }
    };
    document.addEventListener('mousedown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [open, close]);

  return (
    <div ref={wrapperRef} className="relative">
      <button
        ref={triggerRef}
        type="button"
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-controls={popoverId}
        aria-label={t('User preferences and menu ({username})', { username: user.username })}
        onClick={() => setOpen((v) => !v)}
        className="flex min-w-0 items-center gap-1.5 rounded-lg border border-slate-200 px-2.5 py-1 text-xs hover:bg-slate-100 dark:border-slate-800 dark:hover:bg-slate-800"
      >
        <span className="max-w-20 truncate font-semibold sm:max-w-40" title={user.username}>
          {user.username}
        </span>
        <span className="hidden rounded bg-sky-500/15 px-1.5 py-0.5 font-mono text-[10px] uppercase text-sky-700 dark:text-sky-400 sm:inline">
          {user.role}
        </span>
        <ChevronDown
          className={`h-3.5 w-3.5 shrink-0 text-slate-500 transition-transform ${open ? 'rotate-180' : ''}`}
          aria-hidden="true"
        />
      </button>

      {open && (
        <div
          id={popoverId}
          role="dialog"
          aria-label={t('Preferences')}
          data-testid="preferences-popover"
          className="fixed left-2 right-2 top-14 z-30 rounded-2xl border border-slate-200 bg-white p-3.5 text-xs shadow-2xl dark:border-slate-700 dark:bg-slate-900 sm:absolute sm:left-auto sm:right-0 sm:top-auto sm:mt-2 sm:w-72"
        >
          <div className="mb-3 flex items-center justify-between gap-2 border-b border-slate-200 pb-2.5 dark:border-slate-800">
            <div className="min-w-0">
              <div className="truncate font-semibold text-slate-900 dark:text-slate-100">
                {user.display_name || user.username}
              </div>
              <div className="truncate font-mono text-[11px] text-slate-600 dark:text-slate-400">
                {user.username} · {user.role}
              </div>
            </div>
          </div>

          <div className="space-y-3">
            <div className="flex items-center justify-between gap-2">
              <span className="font-medium text-slate-600 dark:text-slate-400">{t('Theme')}</span>
              <div
                role="group"
                aria-label={t('Theme')}
                className="inline-flex rounded-lg border border-slate-300 bg-slate-50 p-0.5 dark:border-slate-700 dark:bg-slate-950"
              >
                <button
                  type="button"
                  aria-pressed={!dark}
                  onClick={() => setDark(false)}
                  className={`inline-flex items-center gap-1 rounded-md px-2 py-1 text-[11px] font-medium ${
                    !dark
                      ? 'bg-sky-700 text-white'
                      : 'text-slate-600 hover:bg-slate-200/70 dark:text-slate-400 dark:hover:bg-slate-800'
                  }`}
                >
                  <Sun className="h-3 w-3" aria-hidden="true" />
                  {t('Light')}
                </button>
                <button
                  type="button"
                  aria-pressed={dark}
                  onClick={() => setDark(true)}
                  className={`inline-flex items-center gap-1 rounded-md px-2 py-1 text-[11px] font-medium ${
                    dark
                      ? 'bg-sky-700 text-white'
                      : 'text-slate-600 hover:bg-slate-200/70 dark:text-slate-400 dark:hover:bg-slate-800'
                  }`}
                >
                  <Moon className="h-3 w-3" aria-hidden="true" />
                  {t('Dark')}
                </button>
              </div>
            </div>

            <div className="flex items-center justify-between gap-2">
              <span className="font-medium text-slate-600 dark:text-slate-400">
                {t('Language')}
              </span>
              <LanguageSelect className="text-xs" />
            </div>

            <div className="space-y-1">
              <label
                htmlFor={dateFormatId}
                className="block font-medium text-slate-600 dark:text-slate-400"
              >
                {t('Date format')}
              </label>
              <select
                id={dateFormatId}
                aria-label={t('Date format')}
                title={t('Nagios date_format')}
                value={dateFormat}
                onChange={(e) => {
                  if (isValidDateFormat(e.target.value)) setDateFormat(e.target.value);
                }}
                className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-1.5 font-mono text-[11px] text-slate-700 focus:border-sky-500 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-slate-200"
              >
                {NAGIOS_DATE_FORMATS.map((fmt) => (
                  <option
                    key={fmt.value}
                    value={fmt.value}
                    className="bg-white text-slate-900 dark:bg-slate-900 dark:text-slate-100"
                  >
                    {show(fmt.label)}
                  </option>
                ))}
              </select>
            </div>
          </div>

          <div className="mt-3 space-y-1 border-t border-slate-200 pt-2.5 dark:border-slate-800">
            <button
              type="button"
              onClick={() => {
                close(false);
                onOpenShortcuts();
              }}
              className="flex w-full items-center justify-between gap-2 rounded-lg px-2 py-1.5 font-medium text-slate-700 hover:bg-slate-100 dark:text-slate-200 dark:hover:bg-slate-800"
            >
              <span className="inline-flex items-center gap-2">
                <Keyboard className="h-3.5 w-3.5 text-slate-500" aria-hidden="true" />
                {t('Keyboard Shortcuts')}
              </span>
              <kbd className="rounded border border-slate-300 px-1 py-0.5 font-mono text-[10px] leading-none text-slate-500 dark:border-slate-700 dark:text-slate-400">
                ?
              </kbd>
            </button>
            <a
              href={docsUrl(locale)}
              target="_blank"
              rel="noopener noreferrer"
              onClick={() => close(false)}
              className="flex w-full items-center justify-between gap-2 rounded-lg px-2 py-1.5 font-medium text-slate-700 hover:bg-slate-100 dark:text-slate-200 dark:hover:bg-slate-800"
            >
              <span className="inline-flex items-center gap-2">
                <BookOpen className="h-3.5 w-3.5 text-slate-500" aria-hidden="true" />
                {t('Documentation')}
              </span>
              <ExternalLink className="h-3 w-3 text-slate-400" aria-hidden="true" />
            </a>
            <button
              type="button"
              onClick={() => {
                close(false);
                onOpenAbout();
              }}
              className="flex w-full items-center gap-2 rounded-lg px-2 py-1.5 font-medium text-slate-700 hover:bg-slate-100 dark:text-slate-200 dark:hover:bg-slate-800"
            >
              <Info className="h-3.5 w-3.5 text-slate-500" aria-hidden="true" />
              {t('About Fushinban')}
            </button>
          </div>
        </div>
      )}
    </div>
  );
};
