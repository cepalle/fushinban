// SPDX-License-Identifier: AGPL-3.0-or-later

import { useCallback, useEffect, useSyncExternalStore } from 'react';
import { isTypingTarget } from '../utils/keyboard';
import { isModalOpen } from './useFocusTrap';

const WALL_MODE_CLASS = 'fushinban-wall-mode';

let wallModeActive = false;
const listeners = new Set<() => void>();

function notify(): void {
  for (const listener of listeners) listener();
}

function applyWallModeClass(active: boolean): void {
  if (typeof document === 'undefined') return;
  document.documentElement.classList.toggle(WALL_MODE_CLASS, active);
}

function setWallModeState(active: boolean): void {
  if (wallModeActive === active) {
    applyWallModeClass(active);
    return;
  }
  wallModeActive = active;
  applyWallModeClass(active);
  notify();
}

function syncBrowserFullscreen(enter: boolean): void {
  if (typeof document === 'undefined') return;
  if (enter) {
    const el = document.documentElement;
    if (!document.fullscreenElement && typeof el.requestFullscreen === 'function') {
      void el.requestFullscreen().catch(() => {
        // CSS wall mode still works even if Fullscreen API is blocked (e.g. headless/tests)
      });
    }
  } else if (document.fullscreenElement && typeof document.exitFullscreen === 'function') {
    void document.exitFullscreen().catch(() => {
      // ignore fullscreen exit errors
    });
  }
}

let globalListenersAttached = false;

function handleFullscreenChange(): void {
  if (!document.fullscreenElement && wallModeActive) {
    setWallModeState(false);
  }
}

function handleDocumentKeyDown(e: KeyboardEvent): void {
  if (!wallModeActive) return;
  // Escape first closes what has the focus: a menu, which says so, or a field being filled in.
  if (e.key !== 'Escape' || e.defaultPrevented || isModalOpen() || isTypingTarget(e.target)) return;
  setWallModeState(false);
  syncBrowserFullscreen(false);
}

function ensureGlobalListeners(): void {
  if (globalListenersAttached || typeof document === 'undefined') return;
  globalListenersAttached = true;
  document.addEventListener('fullscreenchange', handleFullscreenChange);
  document.addEventListener('keydown', handleDocumentKeyDown);
}

function releaseGlobalListeners(): void {
  if (!globalListenersAttached || typeof document === 'undefined') return;
  globalListenersAttached = false;
  document.removeEventListener('fullscreenchange', handleFullscreenChange);
  document.removeEventListener('keydown', handleDocumentKeyDown);
}

function subscribe(listener: () => void): () => void {
  if (listeners.size === 0 && typeof document !== 'undefined') {
    wallModeActive = document.documentElement.classList.contains(WALL_MODE_CLASS);
    ensureGlobalListeners();
  }
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0) {
      releaseGlobalListeners();
      wallModeActive = false;
      applyWallModeClass(false);
    }
  };
}

function getSnapshot(): boolean {
  return wallModeActive;
}

/**
 * Manages full-screen NOC Wall Mode across the shell (buttons + WallModeHud) via a shared store
 * synchronized with the root CSS class and best-effort Fullscreen API.
 */
export function useWallMode(): {
  wallMode: boolean;
  toggleWallMode: () => void;
  exitWallMode: () => void;
} {
  const wallMode = useSyncExternalStore(subscribe, getSnapshot);

  useEffect(() => {
    applyWallModeClass(wallMode);
  }, [wallMode]);

  const exitWallMode = useCallback(() => {
    setWallModeState(false);
    syncBrowserFullscreen(false);
  }, []);

  const toggleWallMode = useCallback(() => {
    const next = !wallModeActive;
    setWallModeState(next);
    syncBrowserFullscreen(next);
  }, []);

  return { wallMode, toggleWallMode, exitWallMode };
}
