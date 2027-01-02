// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useEffect, useReducer, useRef, useState } from 'react';
import { ArrowLeft, Check, Link2, X } from 'lucide-react';
import { useLocation, useNavigationType } from 'react-router-dom';
import type { AuthUser } from '../../api/types';
import { useClipboardCopy } from '../../hooks/useClipboardCopy';
import { isModalOpen, useFocusTrap } from '../../hooks/useFocusTrap';
import { phrase, t } from '../../i18n/i18n';
import { assertNever } from '../../utils/assertNever';
import { isTypingTarget } from '../../utils/keyboard';
import { buildDeepLinkUrl } from '../diagnosis/incidentBrief';
import { GroupInspector } from './GroupInspector';
import { ObjectInspector } from './ObjectInspector';
import { SymptomInspector } from './SymptomInspector';
import {
  createInspectorHistory,
  inspectorPreviousTarget,
  inspectorSubjectKey,
  updateInspectorHistory,
} from './inspectorHistory';
import { encodeTarget, parseTarget, targetLabel, type InspectTarget } from './inspectTarget';
import {
  DEFAULT_INSPECTOR_WIDTH,
  INSPECTOR_KEYBOARD_STEP,
  INSPECTOR_WIDTH_STORAGE_KEY,
  MAX_INSPECTOR_WIDTH,
  MIN_INSPECTOR_WIDTH,
  clampInspectorWidth,
  parseInspectorWidth,
  resizeInspectorWidth,
} from './inspectorWidth';
import { useInspector } from './useInspector';

/** Tailwind `xl` breakpoint (`80rem` = 1280px). */
const DOCKED_MEDIA_QUERY = '(min-width: 80rem)';

function readStoredWidth(): number {
  try {
    return parseInspectorWidth(localStorage.getItem(INSPECTOR_WIDTH_STORAGE_KEY));
  } catch {
    return DEFAULT_INSPECTOR_WIDTH;
  }
}

function saveStoredWidth(widthPx: number): void {
  try {
    localStorage.setItem(INSPECTOR_WIDTH_STORAGE_KEY, String(clampInspectorWidth(widthPx)));
  } catch {
    // ignore storage failures
  }
}

function useIsDockedViewport(): boolean {
  const [docked, setDocked] = useState<boolean>(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') {
      return true;
    }
    return window.matchMedia(DOCKED_MEDIA_QUERY).matches;
  });

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return;
    const mq = window.matchMedia(DOCKED_MEDIA_QUERY);
    setDocked(mq.matches);
    const onChange = (e: MediaQueryListEvent) => setDocked(e.matches);
    mq.addEventListener('change', onChange);
    return () => mq.removeEventListener('change', onChange);
  }, []);

  return docked;
}

function renderTarget(target: InspectTarget, user: AuthUser): React.ReactNode {
  switch (target.kind) {
    case 'group':
      return <GroupInspector selection={target.selection} user={user} />;
    case 'symptom':
      return (
        <SymptomInspector
          symptom={target.symptom}
          selection={target.selection}
          canOperate={user.role === 'admin' || user.role === 'operator'}
        />
      );
    case 'object':
      return <ObjectInspector host={target.host} service={target.service} metric={target.metric} user={user} />;
    default:
      return assertNever(target);
  }
}

/**
 * The details side panel:
 * - On `>= xl`, docks as a resizable split-pane sibling beside `<main>` below `<header>` so
 *   content reflows cleanly without obscuring toolbars or row actions.
 * - Below `xl`, opens as an accessible modal drawer with focus trapping and a dismissible scrim.
 */
export const InspectorPanel: React.FC<{ user: AuthUser }> = ({ user }) => {
  const { target, inspect, close } = useInspector();
  const location = useLocation();
  const navType = useNavigationType();
  const isDocked = useIsDockedViewport();
  const [widthPx, setWidthPx] = useState<number>(readStoredWidth);
  const [resizing, setResizing] = useState(false);
  const [history, dispatchHistory] = useReducer(
    updateInspectorHistory,
    target,
    createInspectorHistory,
  );
  const {
    copied: copiedLink,
    copyError: copyLinkError,
    copy: copyLink,
    reset: resetCopyLink,
  } = useClipboardCopy(1800, phrase('Unable to copy the link.'));
  const dragCleanupRef = useRef<(() => void) | null>(null);
  const panelRef = useRef<HTMLElement | null>(null);
  const openerRef = useRef<HTMLElement | null>(null);
  const targetEncoded = target ? encodeTarget(target) : null;
  const subject = inspectorSubjectKey(target);
  const isOpen = subject !== null;
  const isModalDrawer = isOpen && !isDocked;
  const previousTarget = inspectorPreviousTarget(history);
  const deepLinkUrl = buildDeepLinkUrl(
    window.location.origin,
    location,
    window.location.href,
  );

  useEffect(() => {
    dispatchHistory({ type: 'sync', target: parseTarget(targetEncoded), navType });
  }, [targetEncoded, navType]);

  useEffect(() => {
    resetCopyLink();
  }, [subject, resetCopyLink]);

  const handleBack = useCallback(() => {
    if (!previousTarget) return;
    dispatchHistory({ type: 'pop' });
    inspect(previousTarget);
  }, [inspect, previousTarget]);

  const closeRef = useRef(close);
  useEffect(() => {
    closeRef.current = close;
  }, [close]);

  // Modal drawer below `xl`: focus trap + Escape + focus restoration.
  useFocusTrap(panelRef, isModalDrawer, close);

  // Docked pane on `>= xl`: move focus to panel on subject change, restore to opener on close.
  useEffect(() => {
    if (!isDocked) return;
    if (subject === null) {
      if (openerRef.current?.isConnected) openerRef.current.focus({ preventScroll: true });
      openerRef.current = null;
      return;
    }
    const active = document.activeElement;
    if (active instanceof HTMLElement && !panelRef.current?.contains(active) && active !== document.body) {
      openerRef.current = active;
    }
    panelRef.current?.focus({ preventScroll: true });
  }, [subject, isDocked]);

  // Docked pane Escape handler (modal drawer Escape is handled by useFocusTrap on document).
  useEffect(() => {
    if (!isOpen || !isDocked) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || isModalOpen() || isTypingTarget(e.target)) return;
      e.preventDefault();
      closeRef.current();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [isOpen, isDocked]);

  const commitWidth = useCallback((nextWidth: number) => {
    const clamped = clampInspectorWidth(nextWidth);
    setWidthPx(clamped);
    saveStoredWidth(clamped);
  }, []);

  useEffect(
    () => () => {
      dragCleanupRef.current?.();
      dragCleanupRef.current = null;
    },
    [],
  );

  const handleResizePointerDown = useCallback(
    (e: React.PointerEvent<HTMLDivElement>) => {
      e.preventDefault();
      dragCleanupRef.current?.();
      const startX = e.clientX;
      const startWidth = widthPx;
      let latestWidth = startWidth;
      setResizing(true);

      const onPointerMove = (moveEvent: PointerEvent) => {
        latestWidth = resizeInspectorWidth(startWidth, moveEvent.clientX - startX);
        setWidthPx(latestWidth);
      };

      const cleanup = () => {
        window.removeEventListener('pointermove', onPointerMove);
        window.removeEventListener('pointerup', onPointerUp);
        window.removeEventListener('pointercancel', onPointerUp);
        dragCleanupRef.current = null;
      };

      const onPointerUp = () => {
        setResizing(false);
        saveStoredWidth(latestWidth);
        cleanup();
      };

      dragCleanupRef.current = cleanup;
      window.addEventListener('pointermove', onPointerMove);
      window.addEventListener('pointerup', onPointerUp);
      window.addEventListener('pointercancel', onPointerUp);
    },
    [widthPx],
  );

  const handleResizeKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLDivElement>) => {
      if (e.key === 'ArrowLeft') {
        e.preventDefault();
        commitWidth(widthPx + INSPECTOR_KEYBOARD_STEP);
      } else if (e.key === 'ArrowRight') {
        e.preventDefault();
        commitWidth(widthPx - INSPECTOR_KEYBOARD_STEP);
      } else if (e.key === 'Home') {
        e.preventDefault();
        commitWidth(DEFAULT_INSPECTOR_WIDTH);
      }
    },
    [commitWidth, widthPx],
  );

  if (target === null) return null;

  const panelBody = (
    <>
      <div className="flex h-14 shrink-0 items-center justify-between gap-2 border-b border-slate-200 px-4 dark:border-slate-800">
        <div className="flex min-w-0 items-center gap-2">
          {previousTarget && (
            <button
              type="button"
              onClick={handleBack}
              aria-label={t('Back to {target}', { target: targetLabel(previousTarget) })}
              title={t('Back to {target}', { target: targetLabel(previousTarget) })}
              className="inline-flex shrink-0 items-center gap-1 rounded-lg border border-slate-300 px-2 py-1 text-xs font-medium text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:text-slate-200 dark:hover:bg-slate-800"
            >
              <ArrowLeft className="h-3.5 w-3.5" aria-hidden="true" />
              <span>{t('Back')}</span>
            </button>
          )}
          <span className="truncate text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
            {t('Details')}
          </span>
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          <button
            type="button"
            onClick={() => void copyLink(deepLinkUrl)}
            title={t('Copy direct link to this details panel')}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-300 px-2 py-1 text-xs font-medium text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:text-slate-200 dark:hover:bg-slate-800"
          >
            {copiedLink ? (
              <Check
                className="h-3.5 w-3.5 text-emerald-600 dark:text-emerald-400"
                aria-hidden="true"
              />
            ) : (
              <Link2 className="h-3.5 w-3.5" aria-hidden="true" />
            )}
            <span>{copiedLink ? t('Copied') : t('Copy link')}</span>
          </button>
          <button
            type="button"
            onClick={close}
            aria-label={t('Close the details')}
            title={t('Close (Esc)')}
            className="inline-flex min-h-9 min-w-9 items-center justify-center rounded-lg p-1.5 text-slate-600 hover:bg-slate-100 sm:min-h-0 sm:min-w-0 dark:text-slate-400 dark:hover:bg-slate-800"
          >
            <X className="h-4 w-4" aria-hidden="true" />
          </button>
        </div>
      </div>
      {copyLinkError && (
        <p
          role="alert"
          className="border-b border-rose-500/30 bg-rose-500/10 px-4 py-1.5 text-xs text-rose-800 dark:text-rose-300"
        >
          {copyLinkError}
        </p>
      )}
      <div key={subject} className="flex-1 space-y-5 overflow-y-auto overscroll-contain p-4">
        {renderTarget(target, user)}
      </div>
    </>
  );

  if (isDocked) {
    return (
      <aside
        ref={panelRef}
        tabIndex={-1}
        aria-label={t('Details')}
        data-testid="inspector"
        data-docked="true"
        style={{ width: `${widthPx}px` }}
        className="sticky top-14 relative flex h-[calc(100vh-3.5rem)] shrink-0 flex-col border-l border-slate-200 bg-white focus:outline-none dark:border-slate-800 dark:bg-slate-900"
      >
        <div
          role="separator"
          aria-orientation="vertical"
          aria-label={t('Resize details panel')}
          aria-valuemin={MIN_INSPECTOR_WIDTH}
          aria-valuemax={MAX_INSPECTOR_WIDTH}
          aria-valuenow={widthPx}
          tabIndex={0}
          data-testid="inspector-resize-handle"
          title={t('Drag to resize (double-click to reset)')}
          onPointerDown={handleResizePointerDown}
          onKeyDown={handleResizeKeyDown}
          onDoubleClick={() => commitWidth(DEFAULT_INSPECTOR_WIDTH)}
          className={`absolute inset-y-0 -left-1 z-10 w-2 cursor-col-resize transition-colors focus-visible:bg-sky-500/50 ${
            resizing ? 'bg-sky-500/50' : 'hover:bg-sky-500/30'
          }`}
        />
        {panelBody}
      </aside>
    );
  }

  return (
    <>
      <div
        aria-hidden="true"
        data-testid="inspector-backdrop"
        onClick={close}
        className="fixed inset-0 z-40 bg-black/45 backdrop-blur-[1px]"
      />
      <aside
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-label={t('Details')}
        tabIndex={-1}
        data-testid="inspector"
        data-docked="false"
        className="fixed inset-y-0 right-0 z-40 flex w-[min(34rem,100vw)] flex-col border-l border-slate-200 bg-white shadow-2xl focus:outline-none dark:border-slate-800 dark:bg-slate-900"
      >
        {panelBody}
      </aside>
    </>
  );
};
