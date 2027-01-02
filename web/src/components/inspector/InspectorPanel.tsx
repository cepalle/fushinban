// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useRef } from 'react';
import { X } from 'lucide-react';
import type { AuthUser } from '../../api/types';
import { isModalOpen } from '../../hooks/useFocusTrap';
import { t } from '../../i18n/i18n';
import { assertNever } from '../../utils/assertNever';
import { isTypingTarget } from '../../utils/keyboard';
import { GroupInspector } from './GroupInspector';
import { ObjectInspector } from './ObjectInspector';
import { SymptomInspector } from './SymptomInspector';
import { encodeTarget, type InspectTarget } from './inspectTarget';
import { useInspector } from './useInspector';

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

/** What the panel is about, whatever the measure it shows. */
function subjectOf(target: InspectTarget | null): string | null {
  if (target === null) return null;
  return encodeTarget(target.kind === 'object' ? { ...target, metric: undefined } : target);
}

/**
 * The side panel: details over the page, which stays as it is underneath. Going from a group to
 * an object, or to what caused its problem, happens inside it; Back goes back one step.
 */
export const InspectorPanel: React.FC<{ user: AuthUser }> = ({ user }) => {
  const { target, close } = useInspector();
  const panelRef = useRef<HTMLElement | null>(null);
  const openerRef = useRef<HTMLElement | null>(null);
  const subject = subjectOf(target);

  const closeRef = useRef(close);
  useEffect(() => {
    closeRef.current = close;
  }, [close]);

  useEffect(() => {
    if (subject === null) {
      // Back to where the reader was, when it is still there.
      if (openerRef.current?.isConnected) openerRef.current.focus({ preventScroll: true });
      openerRef.current = null;
      return;
    }
    const active = document.activeElement;
    if (active instanceof HTMLElement && !panelRef.current?.contains(active) && active !== document.body) {
      openerRef.current = active;
    }
    panelRef.current?.focus({ preventScroll: true });
  }, [subject]);

  const isOpen = subject !== null;
  useEffect(() => {
    if (!isOpen) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || isModalOpen() || isTypingTarget(e.target)) return;
      e.preventDefault();
      closeRef.current();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [isOpen]);

  if (target === null) return null;
  return (
    <aside
      ref={panelRef}
      tabIndex={-1}
      aria-label={t('Details')}
      data-testid="inspector"
      className="fixed inset-y-0 right-0 z-30 flex w-[min(36rem,100vw)] flex-col border-l border-slate-200 bg-white shadow-2xl focus:outline-none dark:border-slate-800 dark:bg-slate-900"
    >
      <div className="flex h-14 shrink-0 items-center justify-between border-b border-slate-200 px-4 dark:border-slate-800">
        <span className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">{t('Details')}</span>
        <button
          type="button"
          onClick={close}
          aria-label={t('Close the details')}
          title={t('Close (Esc)')}
          className="rounded-lg p-1.5 text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800"
        >
          <X className="h-4 w-4" aria-hidden="true" />
        </button>
      </div>
      <div key={subject} className="flex-1 space-y-5 overflow-y-auto overscroll-contain p-4">
        {renderTarget(target, user)}
      </div>
    </aside>
  );
};
