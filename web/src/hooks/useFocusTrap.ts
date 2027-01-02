// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useRef, type RefObject } from 'react';

const FOCUSABLE_SELECTOR = [
  'a[href]',
  'button:not([disabled])',
  'input:not([disabled]):not([type="hidden"])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  '[tabindex]:not([tabindex="-1"])',
].join(', ');

const FIELD_SELECTOR = 'input, select, textarea';

/** Stack of active focus traps so nested dialogs (e.g. a modal over a mobile drawer) delegate Escape and Tab only to the top trap. */
const activeTrapStack: symbol[] = [];

/** Whether a modal dialog covers the page: shortcuts of the page are off meanwhile. */
export function isModalOpen(): boolean {
  return document.querySelector('[role="dialog"][aria-modal="true"]') !== null;
}

/**
 * Accessible dialog hook:
 * - Restores focus to the triggering element on close
 * - Focuses the first form field inside the container on open, or else its first focusable element
 * - Traps Tab / Shift+Tab focus within the dialog
 * - Dismisses on Escape key
 */
export function useFocusTrap(
  containerRef: RefObject<HTMLElement | null>,
  active: boolean,
  onEscape?: () => void,
): void {
  const onEscapeRef = useRef(onEscape);
  useEffect(() => {
    onEscapeRef.current = onEscape;
  }, [onEscape]);

  useEffect(() => {
    if (!active) return;

    const trapToken = Symbol('focusTrap');
    activeTrapStack.push(trapToken);
    const isTopTrap = () => activeTrapStack[activeTrapStack.length - 1] === trapToken;

    const previouslyFocused =
      document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const container = containerRef.current;

    const getFocusable = (): HTMLElement[] => {
      if (!container) return [];
      return Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
        (el) => el.offsetParent !== null && el.getAttribute('aria-hidden') !== 'true',
      );
    };

    const focusables = getFocusable();
    const firstEl = focusables.find((el) => el.matches(FIELD_SELECTOR)) ?? focusables[0];
    if (firstEl) {
      firstEl.focus();
    } else if (container) {
      container.setAttribute('tabindex', '-1');
      container.focus();
    }

    const handleKeyDown = (e: KeyboardEvent) => {
      if (!isTopTrap()) return;
      if (e.key === 'Escape') {
        if (e.defaultPrevented) return;
        e.preventDefault();
        onEscapeRef.current?.();
        return;
      }
      if (e.key !== 'Tab' || !container) return;

      const items = getFocusable();
      if (items.length === 0) {
        e.preventDefault();
        return;
      }
      const first = items[0];
      const last = items[items.length - 1];
      if (!first || !last) return;

      if (e.shiftKey) {
        if (document.activeElement === first || !container.contains(document.activeElement)) {
          e.preventDefault();
          last.focus();
        }
      } else if (document.activeElement === last || !container.contains(document.activeElement)) {
        e.preventDefault();
        first.focus();
      }
    };

    document.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('keydown', handleKeyDown);
      const idx = activeTrapStack.lastIndexOf(trapToken);
      if (idx !== -1) activeTrapStack.splice(idx, 1);
      if (previouslyFocused && typeof previouslyFocused.focus === 'function') {
        previouslyFocused.focus();
      }
    };
  }, [containerRef, active]);
}
