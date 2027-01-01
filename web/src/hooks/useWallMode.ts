// SPDX-License-Identifier: AGPL-3.0-or-later

import { useCallback, useEffect, useState } from 'react';
import { isTypingTarget } from '../utils/keyboard';
import { isModalOpen } from './useFocusTrap';

const WALL_MODE_CLASS = 'fushinban-wall-mode';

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

/**
 * Manages full-screen NOC Wall Mode by toggling a root class (hiding sidebar/header chrome)
 * and best-effort synchronizing with the browser Fullscreen API without side effects inside
 * React state updaters (StrictMode-safe).
 */
export function useWallMode(): {
  wallMode: boolean;
  toggleWallMode: () => void;
  exitWallMode: () => void;
} {
  const [wallMode, setWallMode] = useState<boolean>(() =>
    typeof document !== 'undefined' && document.documentElement.classList.contains(WALL_MODE_CLASS),
  );

  // Keep the root CSS class synchronized via effect rather than inside state updaters.
  useEffect(() => {
    if (typeof document === 'undefined') return;
    document.documentElement.classList.toggle(WALL_MODE_CLASS, wallMode);
    return () => {
      document.documentElement.classList.remove(WALL_MODE_CLASS);
    };
  }, [wallMode]);

  useEffect(() => {
    if (typeof document === 'undefined') return;
    const onFullscreenChange = () => {
      if (!document.fullscreenElement && document.documentElement.classList.contains(WALL_MODE_CLASS)) {
        setWallMode(false);
      }
    };
    document.addEventListener('fullscreenchange', onFullscreenChange);
    return () => {
      document.removeEventListener('fullscreenchange', onFullscreenChange);
    };
  }, []);

  const exitWallMode = useCallback(() => {
    setWallMode(false);
    syncBrowserFullscreen(false);
  }, []);

  // The browser leaves its own full screen on Escape; without it (refused, or not supported)
  // the page has to.
  useEffect(() => {
    if (!wallMode) return;
    const onKeyDown = (e: KeyboardEvent) => {
      // Escape first closes what has the focus: a menu, which says so, or a field being filled in.
      if (e.key !== 'Escape' || e.defaultPrevented || isModalOpen() || isTypingTarget(e.target)) return;
      exitWallMode();
    };
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [wallMode, exitWallMode]);

  const toggleWallMode = useCallback(() => {
    const next = !wallMode;
    setWallMode(next);
    syncBrowserFullscreen(next);
  }, [wallMode]);

  return { wallMode, toggleWallMode, exitWallMode };
}
