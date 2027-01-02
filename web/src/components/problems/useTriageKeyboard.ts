// SPDX-License-Identifier: AGPL-3.0-or-later

import { useCallback, useEffect, useRef, useState } from 'react';
import { isModalOpen } from '../../hooks/useFocusTrap';
import { assertNever } from '../../utils/assertNever';
import { isTypingTarget } from '../../utils/keyboard';
import {
  clampActiveIndex,
  resolveActiveIndexByKey,
  resolveTriageKey,
} from '../../utils/triageShortcuts';

function isInteractiveTarget(target: EventTarget | null): boolean {
  return (
    target instanceof HTMLElement &&
    Boolean(
      target.closest(
        'button, a[href], summary, input, select, textarea, [role="button"], [role="tab"], [role="menuitem"]',
      ),
    )
  );
}

function isFloatingMenuOpen(): boolean {
  return typeof document !== 'undefined' && document.querySelector('[data-triage-menu-open="true"]') !== null;
}

interface UseTriageKeyboardOptions {
  readonly itemCount: number;
  /** Stable per-row keys so live list insertions never shift shortcuts onto a different object. */
  readonly itemKeys?: readonly string[];
  readonly resetKey: string;
  readonly canOperate: boolean;
  readonly onInspect: (index: number) => void;
  readonly onAck?: (index: number) => void;
  readonly onSnooze?: (index: number) => void;
  readonly onDowntime?: (index: number) => void;
  readonly onRecheck?: (index: number) => void;
  readonly onToggleSelect?: (index: number) => void;
  readonly onMove?: (index: number) => void;
}

/**
 * Wires keyboard-first incident triage (`j`/`k`/`Enter`/`a`/`s`/`d`/`r`/`Space`) to a list view,
 * delegating all key resolution to pure `resolveTriageKey`.
 */
export function useTriageKeyboard({
  itemCount,
  itemKeys,
  resetKey,
  canOperate,
  onInspect,
  onAck,
  onSnooze,
  onDowntime,
  onRecheck,
  onToggleSelect,
  onMove,
}: UseTriageKeyboardOptions): {
  readonly activeIndex: number;
  readonly setActiveIndex: (index: number) => void;
} {
  const [rawIndex, setRawIndex] = useState(-1);
  const [activeKey, setActiveKey] = useState<string | null>(null);

  const activeIndex = itemKeys
    ? resolveActiveIndexByKey(activeKey, itemKeys)
    : clampActiveIndex(rawIndex, itemCount);

  useEffect(() => {
    setRawIndex(-1);
    setActiveKey(null);
  }, [resetKey]);

  const latestRef = useRef({
    itemCount,
    itemKeys,
    activeIndex,
    canOperate,
    onInspect,
    onAck,
    onSnooze,
    onDowntime,
    onRecheck,
    onToggleSelect,
    onMove,
  });
  latestRef.current = {
    itemCount,
    itemKeys,
    activeIndex,
    canOperate,
    onInspect,
    onAck,
    onSnooze,
    onDowntime,
    onRecheck,
    onToggleSelect,
    onMove,
  };

  const setActiveIndex = useCallback((idx: number) => {
    const keys = latestRef.current.itemKeys;
    if (keys) {
      setActiveKey(idx >= 0 && idx < keys.length ? (keys[idx] ?? null) : null);
    } else {
      setRawIndex(idx);
    }
  }, []);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      const state = latestRef.current;
      const command = resolveTriageKey({
        key: e.key,
        ctrlKey: e.ctrlKey,
        metaKey: e.metaKey,
        altKey: e.altKey,
        shiftKey: e.shiftKey,
        repeat: e.repeat,
        typingTarget: isTypingTarget(e.target),
        interactiveTarget: isInteractiveTarget(e.target),
        modalOpen: isModalOpen() || isFloatingMenuOpen(),
        itemCount: state.itemCount,
        activeIndex: state.activeIndex,
        canOperate: state.canOperate,
      });
      if (command === null) return;
      if (command.type === 'toggle_select' && state.onToggleSelect === undefined) {
        return;
      }
      if (command.type === 'snooze' && state.onSnooze === undefined) {
        return;
      }
      e.preventDefault();
      switch (command.type) {
        case 'move':
          if (state.itemKeys) {
            setActiveKey(state.itemKeys[command.nextIndex] ?? null);
          } else {
            setRawIndex(command.nextIndex);
          }
          state.onMove?.(command.nextIndex);
          break;
        case 'inspect':
          state.onInspect(command.index);
          break;
        case 'ack':
          state.onAck?.(command.index);
          break;
        case 'snooze':
          state.onSnooze?.(command.index);
          break;
        case 'downtime':
          state.onDowntime?.(command.index);
          break;
        case 'recheck':
          state.onRecheck?.(command.index);
          break;
        case 'toggle_select':
          state.onToggleSelect?.(command.index);
          break;
        default:
          assertNever(command, 'TriageCommand');
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, []);

  return { activeIndex, setActiveIndex };
}
