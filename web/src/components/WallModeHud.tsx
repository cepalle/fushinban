// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { Minimize2 } from 'lucide-react';
import { useStreamStatus, type StreamStatus } from '../api/sse';
import { useWallMode } from '../hooks/useWallMode';
import { t } from '../i18n/i18n';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';
import { StreamStatusPill } from './StreamStatusPill';

const IDLE_HIDE_MS = 4_000;

/**
 * Floating NOC TV HUD displayed bottom-right whenever Wall Mode hides the main chrome.
 * Auto-dims after pointer inactivity, but stays fully opaque whenever SSE disconnects.
 */
export const WallModeHud: React.FC<{ readonly streamStatus?: StreamStatus }> = ({
  streamStatus,
}) => {
  const { wallMode, exitWallMode } = useWallMode();
  const liveStatus = useStreamStatus();
  const effectiveStatus = streamStatus ?? liveStatus;
  const [dateFormat] = useDateFormat();
  const [now, setNow] = useState<Date>(() => new Date());
  const [visible, setVisible] = useState(true);
  const timerRef = useRef<number | null>(null);

  const armHideTimer = useCallback(() => {
    setVisible(true);
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current);
    }
    timerRef.current = window.setTimeout(() => {
      setVisible(false);
    }, IDLE_HIDE_MS);
  }, []);

  useEffect(() => {
    if (!wallMode) return;
    setNow(new Date());
    const tick = window.setInterval(() => setNow(new Date()), 1_000);
    armHideTimer();
    window.addEventListener('pointermove', armHideTimer, { passive: true });
    return () => {
      window.clearInterval(tick);
      window.removeEventListener('pointermove', armHideTimer);
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
        timerRef.current = null;
      }
    };
  }, [wallMode, armHideTimer]);

  if (!wallMode) return null;

  const stayBright = visible || effectiveStatus !== 'live';

  return (
    <aside
      aria-label={t('Wall Mode status bar')}
      data-testid="wall-mode-hud"
      onMouseEnter={armHideTimer}
      onFocus={armHideTimer}
      className={`fixed bottom-4 right-4 z-30 flex flex-wrap items-center gap-2.5 rounded-2xl border border-slate-200/90 bg-white/95 px-3.5 py-2 shadow-xl backdrop-blur-md transition-opacity duration-300 dark:border-slate-700/90 dark:bg-slate-900/95 ${
        stayBright ? 'opacity-100' : 'opacity-25 hover:opacity-100 focus-within:opacity-100'
      }`}
    >
      <StreamStatusPill override={streamStatus} testId="wall-mode-stream-pill" />
      <time
        dateTime={now.toISOString()}
        className="font-mono text-[11px] text-slate-600 tabular-nums dark:text-slate-300"
      >
        {formatNagiosDate(now, dateFormat)}
      </time>
      <button
        type="button"
        onClick={exitWallMode}
        className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/15 px-2.5 py-1 text-xs font-semibold text-sky-800 hover:bg-sky-500/25 dark:text-sky-300"
      >
        <Minimize2 className="h-3.5 w-3.5" aria-hidden="true" />
        {t('Exit Wall Mode')}
      </button>
    </aside>
  );
};
