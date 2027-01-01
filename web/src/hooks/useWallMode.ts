// SPDX-License-Identifier: AGPL-3.0-or-later

import { useCallback, useEffect, useState } from 'react';

const WALL_MODE_CLASS = 'fushinban-wall-mode';

/**
 * Manages full-screen NOC Wall Mode by toggling a root class (hiding sidebar/header chrome)
 * and best-effort synchronizing with the browser Fullscreen API.
 */
export function useWallMode(): {
  wallMode: boolean;
  toggleWallMode: () => void;
  exitWallMode: () => void;
} {
  const [wallMode, setWallMode] = useState<boolean>(() =>
    typeof document !== 'undefined' && document.documentElement.classList.contains(WALL_MODE_CLASS),
  );

  const exitWallMode = useCallback(() => {
    setWallMode(false);
    if (typeof document !== 'undefined') {
      document.documentElement.classList.remove(WALL_MODE_CLASS);
      if (document.fullscreenElement && typeof document.exitFullscreen === 'function') {
        void document.exitFullscreen().catch(() => {
          // ignore fullscreen exit errors
        });
      }
    }
  }, []);

  const toggleWallMode = useCallback(() => {
    setWallMode((prev) => {
      const next = !prev;
      if (typeof document !== 'undefined') {
        document.documentElement.classList.toggle(WALL_MODE_CLASS, next);
        if (next) {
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
      return next;
    });
  }, []);

  useEffect(() => {
    const onFullscreenChange = () => {
      if (!document.fullscreenElement && document.documentElement.classList.contains(WALL_MODE_CLASS)) {
        document.documentElement.classList.remove(WALL_MODE_CLASS);
        setWallMode(false);
      }
    };
    document.addEventListener('fullscreenchange', onFullscreenChange);
    return () => {
      document.removeEventListener('fullscreenchange', onFullscreenChange);
      document.documentElement.classList.remove(WALL_MODE_CLASS);
    };
  }, []);

  return { wallMode, toggleWallMode, exitWallMode };
}
