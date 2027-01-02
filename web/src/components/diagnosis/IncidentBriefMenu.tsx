// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { AlignLeft, Check, ChevronDown, ClipboardCopy, Download, FileText } from 'lucide-react';
import { useClipboardCopy } from '../../hooks/useClipboardCopy';
import { phrase, t } from '../../i18n/i18n';
import { downloadTextFile } from '../../utils/bulkActions';
import { PANEL_BUTTON } from '../inspector/InspectorHeader';
import { buildIncidentBrief, type IncidentBriefInput } from './incidentBrief';

interface IncidentBriefMenuProps {
  readonly input: IncidentBriefInput;
  readonly buttonClassName?: string;
  readonly disabled?: boolean;
}

const ESTIMATED_MENU_HEIGHT = 136;
const MENU_MIN_WIDTH = 228;
const VIEWPORT_MARGIN = 8;

interface MenuCoords {
  readonly top: number;
  readonly left: number;
}

function computeMenuCoords(rect: DOMRect): MenuCoords {
  const spaceBelow = window.innerHeight - rect.bottom;
  const openUp = spaceBelow < ESTIMATED_MENU_HEIGHT && rect.top > ESTIMATED_MENU_HEIGHT;
  const top = openUp
    ? Math.max(VIEWPORT_MARGIN, rect.top - ESTIMATED_MENU_HEIGHT - 4)
    : Math.min(window.innerHeight - VIEWPORT_MARGIN, rect.bottom + 4);
  const rightAlignedLeft = rect.right - MENU_MIN_WIDTH;
  const left = Math.max(
    VIEWPORT_MARGIN,
    Math.min(rightAlignedLeft, window.innerWidth - MENU_MIN_WIDTH - VIEWPORT_MARGIN),
  );
  return { top, left };
}

/**
 * Accessible dropdown for exporting an incident brief or postmortem as
 * Markdown (Slack/GitHub/Jira-ready), Plain Text, or a downloadable `.md` file.
 */
export const IncidentBriefMenu: React.FC<IncidentBriefMenuProps> = ({
  input,
  buttonClassName = PANEL_BUTTON,
  disabled = false,
}) => {
  const { copied, copyError, copy, reset } = useClipboardCopy(
    1800,
    phrase('Unable to copy the incident brief.'),
  );
  const [open, setOpen] = useState(false);
  const [downloaded, setDownloaded] = useState(false);
  const [coords, setCoords] = useState<MenuCoords | null>(null);
  const containerRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);
  const downloadTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const menuId = useId();

  useEffect(
    () => () => {
      if (downloadTimerRef.current !== null) {
        clearTimeout(downloadTimerRef.current);
        downloadTimerRef.current = null;
      }
    },
    [],
  );

  useLayoutEffect(() => {
    if (!open || !triggerRef.current) return;
    setCoords(computeMenuCoords(triggerRef.current.getBoundingClientRect()));
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const onMouseDown = (e: MouseEvent) => {
      if (!(e.target instanceof Node)) return;
      if (containerRef.current?.contains(e.target)) return;
      if (menuRef.current?.contains(e.target)) return;
      setOpen(false);
    };
    const onViewportChange = () => setOpen(false);
    document.addEventListener('mousedown', onMouseDown);
    window.addEventListener('scroll', onViewportChange, true);
    window.addEventListener('resize', onViewportChange);
    return () => {
      document.removeEventListener('mousedown', onMouseDown);
      window.removeEventListener('scroll', onViewportChange, true);
      window.removeEventListener('resize', onViewportChange);
    };
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const first = menuRef.current?.querySelector<HTMLButtonElement>('[role="menuitem"]');
    first?.focus();
  }, [open]);

  const handleMenuKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      setOpen(false);
      triggerRef.current?.focus();
      return;
    }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      const items = menuRef.current
        ? Array.from(menuRef.current.querySelectorAll<HTMLButtonElement>('[role="menuitem"]'))
        : [];
      if (items.length === 0) return;
      const current = items.findIndex((el) => el === document.activeElement);
      const next =
        e.key === 'ArrowDown'
          ? (current + 1) % items.length
          : (current - 1 + items.length) % items.length;
      items[next]?.focus();
    }
  };

  const clearDownloadTimer = () => {
    if (downloadTimerRef.current !== null) {
      clearTimeout(downloadTimerRef.current);
      downloadTimerRef.current = null;
    }
  };

  const handleCopyMarkdown = () => {
    setOpen(false);
    clearDownloadTimer();
    setDownloaded(false);
    const brief = buildIncidentBrief(input, Date.now());
    void copy(brief.markdown);
  };

  const handleCopyPlainText = () => {
    setOpen(false);
    clearDownloadTimer();
    setDownloaded(false);
    const brief = buildIncidentBrief(input, Date.now());
    void copy(brief.plainText);
  };

  const handleDownloadMarkdown = () => {
    setOpen(false);
    reset();
    clearDownloadTimer();
    const brief = buildIncidentBrief(input, Date.now());
    downloadTextFile(brief.filename, brief.markdown, 'text/markdown;charset=utf-8');
    setDownloaded(true);
    downloadTimerRef.current = setTimeout(() => {
      downloadTimerRef.current = null;
      setDownloaded(false);
    }, 1800);
  };

  const menuElement = open ? (
    <div
      ref={menuRef}
      id={menuId}
      role="menu"
      data-triage-menu-open="true"
      aria-label={t('Export incident brief')}
      onKeyDown={handleMenuKeyDown}
      style={
        coords
          ? { position: 'fixed', top: coords.top, left: coords.left, minWidth: MENU_MIN_WIDTH }
          : { position: 'fixed', top: 0, left: 0, minWidth: MENU_MIN_WIDTH }
      }
      className="z-50 rounded-xl border border-slate-200 bg-white p-1 shadow-xl dark:border-slate-700 dark:bg-slate-900"
    >
      <button
        type="button"
        role="menuitem"
        onClick={handleCopyMarkdown}
        className="flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-xs text-slate-700 hover:bg-sky-500/10 hover:text-sky-700 dark:text-slate-200 dark:hover:bg-sky-500/20 dark:hover:text-sky-300"
      >
        <span className="inline-flex items-center gap-1.5">
          <ClipboardCopy className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          {t('Copy Markdown')}
        </span>
        <span className="font-mono text-[10px] text-slate-500 dark:text-slate-400">.md</span>
      </button>
      <button
        type="button"
        role="menuitem"
        onClick={handleCopyPlainText}
        className="flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-xs text-slate-700 hover:bg-sky-500/10 hover:text-sky-700 dark:text-slate-200 dark:hover:bg-sky-500/20 dark:hover:text-sky-300"
      >
        <span className="inline-flex items-center gap-1.5">
          <AlignLeft className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          {t('Copy Plain Text')}
        </span>
        <span className="font-mono text-[10px] text-slate-500 dark:text-slate-400">txt</span>
      </button>
      <button
        type="button"
        role="menuitem"
        onClick={handleDownloadMarkdown}
        className="flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-xs text-slate-700 hover:bg-sky-500/10 hover:text-sky-700 dark:text-slate-200 dark:hover:bg-sky-500/20 dark:hover:text-sky-300"
      >
        <span className="inline-flex items-center gap-1.5">
          <Download className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          {t('Download Postmortem (.md)')}
        </span>
      </button>
    </div>
  ) : null;

  const buttonLabel = copied
    ? t('Copied!')
    : downloaded
      ? t('Downloaded!')
      : t('Export Brief');

  return (
    <>
      <div ref={containerRef} className="relative inline-flex">
        <button
          ref={triggerRef}
          type="button"
          disabled={disabled}
          aria-haspopup="menu"
          aria-expanded={open}
          aria-controls={open ? menuId : undefined}
          title={t('Copy Markdown, copy plain text, or download a .md postmortem brief')}
          onClick={() => setOpen((prev) => !prev)}
          className={buttonClassName}
        >
          {copied || downloaded ? (
            <Check
              className="h-3.5 w-3.5 shrink-0 text-emerald-600 dark:text-emerald-400"
              aria-hidden="true"
            />
          ) : (
            <FileText className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          )}
          <span>{buttonLabel}</span>
          <ChevronDown className="h-3 w-3 shrink-0" aria-hidden="true" />
        </button>

        {menuElement && typeof document !== 'undefined'
          ? createPortal(menuElement, document.body)
          : menuElement}
      </div>
      {copyError && (
        <p role="alert" className="basis-full text-xs text-rose-800 dark:text-rose-400">
          {copyError}
        </p>
      )}
    </>
  );
};
